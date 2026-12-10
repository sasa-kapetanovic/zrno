// Package pocketnet is the PocketNet module: discovers devices on the network
// the Pi is attached to (its own /24 at most) and checks a few common ports.
//
// Guardrails: the target is always the Pi's own on-link subnet (no user-given
// targets), a scan only runs when asked for, one at a time, with a cooldown.
package pocketnet

import (
	"context"
	"embed"
	"encoding/json"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed web
var webFS embed.FS

const (
	cooldown    = 10 * time.Second
	scanTimeout = 3 * time.Minute
)

type Port struct {
	Port    int    `json:"port"`
	Service string `json:"service"`
}

type Device struct {
	IP        string `json:"ip"`
	MAC       string `json:"mac"`
	Vendor    string `json:"vendor"`
	RandomMAC bool   `json:"randomMac"`
	Name      string `json:"name"`
	Self      bool   `json:"self"`
	Gateway   bool   `json:"gateway"`
	Online    bool   `json:"online"`
	FirstSeen int64  `json:"firstSeen"` // unix seconds
	LastSeen  int64  `json:"lastSeen"`
	Ports     []Port `json:"ports"` // nil = not checked
}

type State struct {
	Running  bool     `json:"running"`
	Phase    string   `json:"phase"` // sweep | wait | names | ports | done | error
	Done     int      `json:"done"`
	Total    int      `json:"total"`
	Subnet   string   `json:"subnet"`
	Started  int64    `json:"started"`
	Finished int64    `json:"finished"`
	Ports    bool     `json:"ports"` // last scan included the port check
	Error    string   `json:"error,omitempty"`
	Devices  []Device `json:"devices"`
	PortList []Port   `json:"portList"`
}

type Module struct {
	iface string

	mu      sync.Mutex
	state   State
	known   map[string]*Device // by MAC, kept across scans (RAM only)
	lastRun time.Time
	done    atomic.Int64
}

func New(iface string) *Module {
	return &Module{iface: iface, known: map[string]*Device{}, state: State{PortList: commonPorts}}
}

func (m *Module) ID() string    { return "net" }
func (m *Module) Title() string { return "Devices" }
func (m *Module) Assets() fs.FS { w, _ := fs.Sub(webFS, "web"); return w }

func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/net/devices", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, m.snapshot())
	})
	mux.HandleFunc("POST /api/net/scan", m.handleScan)
}

func (m *Module) handleScan(w http.ResponseWriter, r *http.Request) {
	// CSRF guard: HTML forms can't set custom headers, and a cross-site
	// fetch with one needs a CORS preflight we never answer.
	if r.Header.Get("X-Zrno") != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	ports := r.URL.Query().Get("ports") == "1"
	if err := m.start(ports); err != nil {
		code := http.StatusConflict
		if err != errBusy {
			code = http.StatusTooManyRequests
		}
		http.Error(w, err.Error(), code)
		return
	}
	writeJSON(w, m.snapshot())
}

type cooldownErr time.Duration

func (c cooldownErr) Error() string {
	return "please wait " + time.Duration(c).Round(time.Second).String() + " before the next scan"
}

func (m *Module) start(ports bool) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.state.Running {
		return errBusy
	}
	if wait := cooldown - time.Since(m.lastRun); wait > 0 {
		return cooldownErr(wait)
	}
	m.lastRun = time.Now()
	m.state.Running, m.state.Phase, m.state.Error = true, "sweep", ""
	m.state.Done, m.state.Total, m.state.Ports = 0, 0, ports
	m.state.Started, m.state.Finished = time.Now().Unix(), 0
	go m.scan(ports)
	return nil
}

func (m *Module) setPhase(phase string, total int) {
	m.mu.Lock()
	m.state.Phase, m.state.Total = phase, total
	m.mu.Unlock()
	m.done.Store(0)
}

func (m *Module) snapshot() State {
	m.mu.Lock()
	defer m.mu.Unlock()
	s := m.state
	s.Done = int(m.done.Load())
	s.Devices = slices.Clone(s.Devices)
	return s
}

func (m *Module) scan(withPorts bool) {
	t0 := time.Now()
	ctx, cancel := context.WithTimeout(context.Background(), scanTimeout)
	defer cancel()

	err := m.discover(ctx, withPorts)

	m.mu.Lock()
	defer m.mu.Unlock()
	m.state.Running, m.state.Finished, m.state.Phase = false, time.Now().Unix(), "done"
	if err != nil {
		m.state.Phase, m.state.Error = "error", err.Error()
	}
	m.state.Devices = m.devicesLocked()
	log.Printf("pocketnet: scan of %s: %d online, ports=%v, %s (err=%v)",
		m.state.Subnet, countOnline(m.state.Devices), withPorts, time.Since(t0).Round(time.Millisecond), err)
}

func (m *Module) discover(ctx context.Context, withPorts bool) error {
	ifc, self, n, err := subnet(m.iface)
	if err != nil {
		return err
	}
	targets := hosts(n, self)
	m.mu.Lock()
	m.state.Subnet = n.String()
	m.mu.Unlock()

	// 1. sweep + 2. wait for ARP answers
	m.setPhase("sweep", len(targets))
	sweep(ctx, targets, func(i int) { m.done.Store(int64(i)) })
	m.setPhase("wait", 0)
	neigh, err := waitNeighbours(ctx, ifc.Index, n, 10*time.Second)
	if err != nil {
		return err
	}

	var up []neighbour
	for _, x := range neigh {
		if x.online() && x.MAC != nil {
			up = append(up, x)
		}
	}
	gw := defaultGateway(m.iface)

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

	// merge into the device list
	now := time.Now().Unix()
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, d := range m.known {
		d.Online, d.Self, d.Gateway = false, false, false
	}
	upsert := func(mac net.HardwareAddr, ip string) *Device {
		k := mac.String()
		d := m.known[k]
		if d == nil {
			d = &Device{MAC: k, FirstSeen: now}
			m.known[k] = d
		}
		d.IP, d.Online, d.LastSeen = ip, true, now
		d.RandomMAC = randomMAC(mac)
		d.Vendor = vend[ouiKey(mac)]
		return d
	}
	me := upsert(ifc.HardwareAddr, self.String())
	me.Self = true
	if h, err := os.Hostname(); err == nil {
		me.Name = h
	}
	for _, x := range up {
		d := upsert(x.MAC, x.IP.String())
		d.Gateway = gw != nil && x.IP.Equal(gw)
		if n := hostNames[d.IP]; n != "" {
			d.Name = n
		}
		d.Ports = nil
		if withPorts {
			p := open[d.IP]
			sort.Slice(p, func(i, j int) bool { return p[i].Port < p[j].Port })
			d.Ports = append([]Port{}, p...) // empty, not nil: checked, nothing open
		}
	}
	return ctx.Err()
}

// devicesLocked: online first, then by IP. Forgets devices not seen for a day.
func (m *Module) devicesLocked() []Device {
	cutoff := time.Now().Add(-24 * time.Hour).Unix()
	out := make([]Device, 0, len(m.known))
	for k, d := range m.known {
		if d.LastSeen < cutoff {
			delete(m.known, k)
			continue
		}
		out = append(out, *d)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Online != out[j].Online {
			return out[i].Online
		}
		a, b := net.ParseIP(out[i].IP).To4(), net.ParseIP(out[j].IP).To4()
		return string(a) < string(b)
	})
	return out
}

func countOnline(ds []Device) (n int) {
	for _, d := range ds {
		if d.Online {
			n++
		}
	}
	return n
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
