// Package pocketnet is the PocketNet module.
//
// Devices: discovers devices on the network the Pi is attached to (its own
// /24 at most) and checks a few common ports. Every network gets its own
// device list and change history in the zrno database (see db.go).
// Guardrails: the target is always the Pi's own on-link subnet (no
// user-given targets), a scan only runs when asked for, one at a time,
// with a cooldown.
//
// Tools (tools.go): ping, traceroute, DNS lookup and HTTP check against one
// host or URL per run, one run at a time.
package pocketnet

import (
	"context"
	"database/sql"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"pocketops/dashboard/store"
)

//go:embed web
var webFS embed.FS

const (
	cooldown    = 10 * time.Second
	scanTimeout = 3 * time.Minute
)

type Port struct {
	Port    int    `json:"port"`
	Service string `json:"service"`           // what the port usually is
	Banner  string `json:"banner,omitempty"`  // what it said it is: "AirTunes/1005.13.5"
	Product string `json:"product,omitempty"` // banner as a name: "AirPlay"
}

type Device struct {
	ID        string `json:"id"`
	IP        string `json:"ip"`
	MAC       string `json:"mac"`
	Vendor    string `json:"vendor"`
	RandomMAC bool   `json:"randomMac"`
	Name      string `json:"name"`
	Label     string `json:"label"`
	Self      bool   `json:"self"`
	Gateway   bool   `json:"gateway"`
	Online    bool   `json:"online"`
	FirstSeen int64  `json:"firstSeen"` // unix seconds
	LastSeen  int64  `json:"lastSeen"`
	Ports     []Port `json:"ports"` // nil = never checked
}

// Progress is the state of the running (or last) scan; results live in the DB.
type Progress struct {
	Running  bool   `json:"running"`
	Phase    string `json:"phase"` // sweep | wait | names | ports | save | done | error
	Done     int    `json:"done"`
	Total    int    `json:"total"`
	Subnet   string `json:"subnet"`
	Network  string `json:"network"` // id of the scanned network
	Started  int64  `json:"started"`
	Finished int64  `json:"finished"`
	Error    string `json:"error,omitempty"`
}

type Module struct {
	iface    string
	ssid     func() string // current Wi-Fi name (from the core, via NetworkManager)
	db       *netDB
	keepDays int

	tools tools // ping / trace / DNS / HTTP

	mu      sync.Mutex
	prog    Progress
	lastRun time.Time
	done    atomic.Int64
}

// New creates the module; it needs the zrno database.
func New(iface string, db *store.DB, ssid func() string) (*Module, error) {
	if db == nil {
		return nil, errors.New("pocketnet needs the database")
	}
	if err := db.Migrate("pocketnet", migrations); err != nil {
		return nil, err
	}
	keep := 30
	if v, err := strconv.Atoi(os.Getenv("POCKETNET_KEEP_DAYS")); err == nil && v > 0 {
		keep = v
	}
	return &Module{iface: iface, ssid: ssid, db: &netDB{db}, keepDays: keep}, nil
}

func (m *Module) ID() string    { return "net" }
func (m *Module) Title() string { return "PocketNet" }
func (m *Module) Assets() fs.FS { w, _ := fs.Sub(webFS, "web"); return w }

func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/net/networks", m.handleNetworks)
	mux.HandleFunc("GET /api/net/devices", m.handleDevices)
	mux.HandleFunc("GET /api/net/events", m.handleEvents)
	mux.HandleFunc("POST /api/net/scan", m.handleScan)
	mux.HandleFunc("POST /api/net/label", m.handleLabel)
	mux.HandleFunc("GET /api/net/tool", m.handleToolGet)
	mux.HandleFunc("POST /api/net/tool", m.handleToolStart)
	mux.HandleFunc("POST /api/net/tool/stop", m.handleToolStop)
}

// --- HTTP ---------------------------------------------------------------------

func (m *Module) handleNetworks(w http.ResponseWriter, r *http.Request) {
	nets, err := m.db.networks()
	if err != nil {
		httpErr(w, err)
		return
	}
	cur := ""
	if f, err := m.currentFingerprint(); err == nil {
		cur = f.id()
	}
	writeJSON(w, map[string]any{"current": cur, "networks": nets, "keepDays": m.keepDays})
}

func (m *Module) handleDevices(w http.ResponseWriter, r *http.Request) {
	netID := r.URL.Query().Get("network")
	ds, err := m.db.devices(netID)
	if err != nil {
		httpErr(w, err)
		return
	}
	var gwMAC string
	_ = m.db.db.QueryRow(`SELECT gateway_mac FROM net_networks WHERE id = ?`, netID).Scan(&gwMAC)
	var selfMAC string
	if ifc, err := net.InterfaceByName(m.iface); err == nil {
		selfMAC = ifc.HardwareAddr.String()
	}
	for i := range ds {
		ds[i].Self = ds[i].MAC == selfMAC
		ds[i].Gateway = ds[i].MAC == gwMAC && !ds[i].Self
	}
	sort.Slice(ds, func(i, j int) bool {
		if ds[i].Online != ds[j].Online {
			return ds[i].Online
		}
		a, b := net.ParseIP(ds[i].IP).To4(), net.ParseIP(ds[j].IP).To4()
		return string(a) < string(b)
	})
	writeJSON(w, map[string]any{
		"progress": m.snapshot(), "devices": ds, "lastScan": m.db.lastScan(netID), "portList": commonPorts,
	})
}

func (m *Module) handleEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	limit, err := strconv.Atoi(q.Get("limit"))
	if err != nil || limit <= 0 || limit > 500 {
		limit = 20
	}
	offset, err := strconv.Atoi(q.Get("offset"))
	if err != nil || offset < 0 {
		offset = 0
	}
	p, err := m.db.eventPage(q.Get("network"), offset, limit)
	if err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, p)
}

// writeAllowed: CSRF guard for state-changing requests. HTML forms can't set
// custom headers, and a cross-site fetch with one needs a CORS preflight we
// never answer.
func writeAllowed(w http.ResponseWriter, r *http.Request) bool {
	if r.Header.Get("X-Zrno") != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return false
	}
	return true
}

func (m *Module) handleScan(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r) {
		return
	}
	if err := m.start(r.URL.Query().Get("ports") == "1"); err != nil {
		code := http.StatusConflict
		if err != errBusy {
			code = http.StatusTooManyRequests
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, m.snapshot())
}

func (m *Module) handleLabel(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r) {
		return
	}
	var req struct{ Kind, ID, Label string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	label := strings.TrimSpace(req.Label)
	if len([]rune(label)) > 64 {
		http.Error(w, "label too long (max 64)", http.StatusBadRequest)
		return
	}
	if err := m.db.setLabel(req.Kind, req.ID, label); err != nil {
		httpErr(w, err)
		return
	}
	writeJSON(w, map[string]string{"label": label})
}

func httpErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	if errors.Is(err, sql.ErrNoRows) {
		code = http.StatusNotFound
	} else {
		log.Printf("pocketnet: %v", err)
	}
	http.Error(w, err.Error(), code)
}

// --- scan -----------------------------------------------------------------------

type cooldownErr time.Duration

func (c cooldownErr) Error() string {
	return "please wait " + time.Duration(c).Round(time.Second).String() + " before the next scan"
}

func (m *Module) start(ports bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.prog.Running {
		return errBusy
	}
	if wait := cooldown - time.Since(m.lastRun); wait > 0 {
		return cooldownErr(wait)
	}
	m.lastRun = time.Now()
	m.prog = Progress{Running: true, Phase: "sweep", Started: time.Now().Unix()}
	m.done.Store(0)
	go m.scan(ports)
	return nil
}

func (m *Module) setPhase(phase string, total int) {
	m.mu.Lock()
	m.prog.Phase, m.prog.Total = phase, total
	m.mu.Unlock()
	m.done.Store(0)
}

func (m *Module) snapshot() Progress {
	m.mu.Lock()
	defer m.mu.Unlock()
	p := m.prog
	p.Done = int(m.done.Load())
	return p
}

func (m *Module) scan(withPorts bool) {
	t0 := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), scanTimeout)
	defer cancel()

	res, err := m.discover(ctx, withPorts)
	if err == nil {
		m.setPhase("save", 0)
		res.Started, res.Finished = t0.Unix(), time.Now().Unix()
		var netID string
		netID, err = m.db.saveScan(ctx, res, m.keepDays)
		m.mu.Lock()
		m.prog.Network = netID
		m.mu.Unlock()
	}

	m.mu.Lock()
	defer m.mu.Unlock()
	m.prog.Running, m.prog.Finished, m.prog.Phase = false, time.Now().Unix(), "done"
	if err != nil {
		m.prog.Phase, m.prog.Error = "error", err.Error()
	}
	log.Printf("pocketnet: scan of %s: %d online, ports=%v, %s (err=%v)",
		m.prog.Subnet, len(res.Devices), withPorts, time.Since(t0).Round(time.Millisecond), err)
}

// currentFingerprint identifies the network the Pi is on right now without
// scanning: subnet + the router's MAC from the neighbour table. On its own
// access point the Pi is the router, so its own MAC is used.
func (m *Module) currentFingerprint() (fingerprint, error) {
	ifc, self, n, err := subnet(m.iface)
	if err != nil {
		return fingerprint{}, err
	}
	gw := defaultGateway(m.iface)
	if gw == nil || gw.Equal(self) {
		return fingerprint{GatewayMAC: ifc.HardwareAddr.String(), Subnet: n.String()}, nil
	}
	all, err := neighbours(ifc.Index)
	if err != nil {
		return fingerprint{}, err
	}
	for _, x := range all {
		if x.IP.Equal(gw) && x.MAC != nil {
			return fingerprint{GatewayMAC: x.MAC.String(), Subnet: n.String()}, nil
		}
	}
	return fingerprint{}, fmt.Errorf("router %s not in neighbour table yet", gw)
}

func (m *Module) discover(ctx context.Context, withPorts bool) (scanResult, error) {
	var res scanResult
	ifc, self, n, err := subnet(m.iface)
	if err != nil {
		return res, err
	}
	targets := hosts(n, self)
	m.mu.Lock()
	m.prog.Subnet = n.String()
	m.mu.Unlock()

	// 1. sweep + 2. wait for ARP answers
	m.setPhase("sweep", len(targets))
	sweep(ctx, targets, func(i int) { m.done.Store(int64(i)) })
	m.setPhase("wait", 0)
	neigh, err := waitNeighbours(ctx, ifc.Index, n, 10*time.Second)
	if err != nil {
		return res, err
	}

	var up []neighbour
	for _, x := range neigh {
		if x.online() && x.MAC != nil {
			up = append(up, x)
		}
	}
	if res.Net, err = m.currentFingerprint(); err != nil {
		return res, fmt.Errorf("can't identify the network: %w", err)
	}
	if m.ssid != nil {
		res.Net.SSID = m.ssid()
	}

	// 3. vendors + names
	m.setPhase("names", len(up))
	macs := []net.HardwareAddr{ifc.HardwareAddr}
	ips := make([]net.IP, 0, len(up))
	macOf := map[string]string{}
	for _, x := range up {
		macs = append(macs, x.MAC)
		ips = append(ips, x.IP)
		macOf[x.IP.String()] = x.MAC.String()
	}
	vend := vendors(macs)
	hostNames := names(ctx, ips, leases(m.iface), macOf)

	// 4. ports (optional)
	var open map[string][]Port
	if withPorts {
		m.setPhase("ports", len(ips)*len(commonPorts))
		open = checkPorts(ctx, ips, 32, func() { m.done.Add(1) })
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}

	me := seenDevice{MAC: ifc.HardwareAddr.String(), IP: self.String(), Vendor: vend[ouiKey(ifc.HardwareAddr)],
		RandomMAC: randomMAC(ifc.HardwareAddr)}
	me.Name, _ = os.Hostname()
	res.Devices = append(res.Devices, me)
	for _, x := range up {
		d := seenDevice{MAC: x.MAC.String(), IP: x.IP.String(), Vendor: vend[ouiKey(x.MAC)],
			RandomMAC: randomMAC(x.MAC), Name: hostNames[x.IP.String()]}
		if withPorts {
			p := open[d.IP]
			sort.Slice(p, func(i, j int) bool { return p[i].Port < p[j].Port })
			d.Ports = append([]Port{}, p...) // empty, not nil: checked, nothing open
		}
		res.Devices = append(res.Devices, d)
	}
	res.WithPorts = withPorts
	return res, nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
