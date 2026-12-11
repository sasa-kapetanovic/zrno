// Package box knows about the Pi itself: its name and its Wi-Fi state,
// read from NetworkManager directly over the system D-Bus. The zrno core
// (header), PocketOps (Network view) and PocketNet (which network am I on)
// all use it.
//
// Spawning nmcli/systemctl costs ~0.5 s CPU each on a Pi Zero; a D-Bus
// property read costs a few milliseconds.
package box

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"

	"github.com/godbus/dbus/v5"
)

const (
	nmDest     = "org.freedesktop.NetworkManager"
	nmPath     = "/org/freedesktop/NetworkManager"
	propsIface = "org.freedesktop.DBus.Properties"
)

var (
	busMu sync.Mutex
	bus   *dbus.Conn
)

// Bus returns a shared connection, reconnecting if it was closed.
func Bus() (*dbus.Conn, error) {
	busMu.Lock()
	defer busMu.Unlock()
	if bus != nil && bus.Connected() {
		return bus, nil
	}
	c, err := dbus.ConnectSystemBus()
	if err != nil {
		return nil, err
	}
	bus = c
	return c, nil
}

// props reads all properties of one interface on one object.
func props(c *dbus.Conn, dest string, path dbus.ObjectPath, iface string) (map[string]dbus.Variant, error) {
	var m map[string]dbus.Variant
	err := c.Object(dest, path).Call(propsIface+".GetAll", 0, iface).Store(&m)
	return m, err
}

func vStr(m map[string]dbus.Variant, k string) string {
	s, _ := m[k].Value().(string)
	return s
}

func vPath(m map[string]dbus.Variant, k string) dbus.ObjectPath {
	p, _ := m[k].Value().(dbus.ObjectPath)
	return p
}

func vU32(m map[string]dbus.Variant, k string) uint32 {
	v, _ := m[k].Value().(uint32)
	return v
}

// --- network ------------------------------------------------------------------

type nmSettings map[string]map[string]dbus.Variant

func connSettings(c *dbus.Conn, path dbus.ObjectPath) (nmSettings, error) {
	var s nmSettings
	err := c.Object(nmDest, path).Call(nmDest+".Settings.Connection.GetSettings", 0).Store(&s)
	return s, err
}

func (s nmSettings) str(section, key string) string {
	v, _ := s[section][key].Value().(string)
	return v
}

func (s nmSettings) ssid() string {
	b, _ := s["802-11-wireless"]["ssid"].Value().([]byte)
	return string(b)
}

// Network reads the Wi-Fi state of iface: mode, addresses, saved networks.
func Network(iface string) NetInfo {
	n := NetInfo{Iface: iface, Mode: "offline", Fallback: json.RawMessage("null")}
	n.MAC = strings.ToUpper(readFile("/sys/class/net/" + iface + "/address"))
	n.SignalDBm = wirelessLevel(iface)
	if b, err := os.ReadFile("/run/pocketops/wifi.json"); err == nil && json.Valid(b) {
		n.Fallback = b
	}

	c, err := Bus()
	if err != nil {
		n.State = "D-Bus error: " + err.Error()
		return n
	}
	nm := c.Object(nmDest, nmPath)

	var dev dbus.ObjectPath
	if err := nm.Call(nmDest+".GetDeviceByIpIface", 0, iface).Store(&dev); err != nil {
		n.State = "device not found"
		return n
	}
	d, err := props(c, nmDest, dev, nmDest+".Device")
	if err != nil {
		return n
	}
	state := vU32(d, "State")
	n.State = nmDeviceState(state)

	var activeSettings dbus.ObjectPath
	if ac := vPath(d, "ActiveConnection"); ac != "/" && ac != "" {
		if a, err := props(c, nmDest, ac, nmDest+".Connection.Active"); err == nil {
			n.Connection = vStr(a, "Id")
			activeSettings = vPath(a, "Connection")
		}
	}

	if ip4 := vPath(d, "Ip4Config"); ip4 != "/" && ip4 != "" {
		if p, err := props(c, nmDest, ip4, nmDest+".IP4Config"); err == nil {
			if addrs, ok := p["AddressData"].Value().([]map[string]dbus.Variant); ok && len(addrs) > 0 {
				n.IP = fmt.Sprintf("%v/%v", addrs[0]["address"].Value(), addrs[0]["prefix"].Value())
			}
			n.Gateway = vStr(p, "Gateway")
			if dns, ok := p["NameserverData"].Value().([]map[string]dbus.Variant); ok && len(dns) > 0 {
				n.DNS = fmt.Sprint(dns[0]["address"].Value())
			}
		}
	}

	switch {
	case n.Connection == APConnection:
		n.Mode = "ap"
	case state == 100 && n.Connection != "":
		n.Mode = "client"
	}

	// saved Wi-Fi connections
	var paths []dbus.ObjectPath
	if err := c.Object(nmDest, nmPath+"/Settings").Call(nmDest+".Settings.ListConnections", 0).Store(&paths); err == nil {
		for _, p := range paths {
			s, err := connSettings(c, p)
			if err != nil || s.str("connection", "type") != "802-11-wireless" {
				continue
			}
			prio, _ := s["connection"]["autoconnect-priority"].Value().(int32)
			auto := true // NetworkManager omits the key when it is the default (true)
			if v, ok := s["connection"]["autoconnect"].Value().(bool); ok {
				auto = v
			}
			if p == activeSettings {
				n.SSID = s.ssid()
			}
			n.Saved = append(n.Saved, SavedNet{
				Name:        strings.TrimPrefix(s.str("connection", "id"), "netplan-"+iface+"-"),
				Priority:    int(prio),
				Autoconnect: auto,
				Active:      p == activeSettings,
			})
		}
	}
	return n
}

func nmDeviceState(s uint32) string {
	names := map[uint32]string{
		10: "unmanaged", 20: "unavailable", 30: "disconnected", 40: "preparing",
		50: "configuring", 60: "need auth", 70: "getting IP", 80: "checking IP",
		90: "secondaries", 100: "connected", 110: "deactivating", 120: "failed",
	}
	if n, ok := names[s]; ok {
		return fmt.Sprintf("%d (%s)", s, n)
	}
	return fmt.Sprint(s)
}

// --- Wi-Fi state ------------------------------------------------------------------

type SavedNet struct {
	Name        string `json:"name"`
	Priority    int    `json:"priority"`
	Autoconnect bool   `json:"autoconnect"`
	Active      bool   `json:"active"`
}

type NetInfo struct {
	Iface      string          `json:"iface"`
	Mode       string          `json:"mode"` // client | ap | offline
	Connection string          `json:"connection"`
	SSID       string          `json:"ssid"`
	State      string          `json:"state"`
	IP         string          `json:"ip"`
	Gateway    string          `json:"gateway"`
	DNS        string          `json:"dns"`
	MAC        string          `json:"mac"`
	SignalDBm  *int            `json:"signalDbm"`
	Fallback   json.RawMessage `json:"fallback"`
	Saved      []SavedNet      `json:"saved"`
}

// APConnection is the NetworkManager profile of the Pi's own access point.
const APConnection = "pocketops-ap"

// wirelessLevel reads the signal level (dBm) from /proc/net/wireless.
func wirelessLevel(iface string) *int {
	f, err := os.Open("/proc/net/wireless")
	if err != nil {
		return nil
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 4 && fields[0] == iface+":" {
			v, err := strconv.ParseFloat(strings.TrimSuffix(fields[3], "."), 64)
			if err != nil || v == 0 {
				return nil
			}
			i := int(v)
			return &i
		}
	}
	return nil
}

// Hostname is the Pi's name, "" if unknown.
func Hostname() string {
	h, _ := os.Hostname()
	return h
}

func readFile(p string) string {
	b, _ := os.ReadFile(p)
	return strings.TrimSpace(string(b))
}
