package main

// Talks to NetworkManager and systemd directly over the system D-Bus.
// Spawning nmcli/systemctl costs ~0.5 s CPU each on a Pi Zero; a D-Bus
// property read costs a few milliseconds.

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/godbus/dbus/v5"
)

const (
	nmDest     = "org.freedesktop.NetworkManager"
	nmPath     = "/org/freedesktop/NetworkManager"
	sdDest     = "org.freedesktop.systemd1"
	sdPath     = "/org/freedesktop/systemd1"
	propsIface = "org.freedesktop.DBus.Properties"
)

var (
	busMu sync.Mutex
	bus   *dbus.Conn
)

// systemBus returns a shared connection, reconnecting if it was closed.
func systemBus() (*dbus.Conn, error) {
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

func vU64(m map[string]dbus.Variant, k string) uint64 {
	v, _ := m[k].Value().(uint64)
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

func networkInfo(iface string) NetInfo {
	n := NetInfo{Iface: iface, Mode: "offline", Fallback: json.RawMessage("null")}
	n.MAC = strings.ToUpper(readStr("/sys/class/net/" + iface + "/address"))
	n.SignalDBm = wirelessLevel(iface)
	if b, err := os.ReadFile("/run/pocketops/wifi.json"); err == nil && json.Valid(b) {
		n.Fallback = b
	}

	c, err := systemBus()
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
	case n.Connection == apConnection:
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

// --- services -----------------------------------------------------------------

func services() []Service {
	c, err := systemBus()
	if err != nil {
		return nil
	}
	// One call for name/description/state of all units. (GetAll on a unit is
	// expensive: ~200 properties, some computed on every read.)
	var units []struct {
		Name, Description, Load, Active, Sub, Following string
		Path                                            dbus.ObjectPath
		JobID                                           uint32
		JobType                                         string
		JobPath                                         dbus.ObjectPath
	}
	if err := c.Object(sdDest, sdPath).Call(sdDest+".Manager.ListUnitsByNames", 0, watchedUnits).Store(&units); err != nil {
		return nil
	}
	var list []Service
	for _, u := range units {
		if u.Load == "not-found" {
			continue
		}
		s := Service{Unit: u.Name, Description: u.Description, Active: u.Active, Sub: u.Sub}
		obj := c.Object(sdDest, u.Path)
		if s.Active == "active" {
			if v, err := obj.GetProperty(sdDest + ".Unit.ActiveEnterTimestamp"); err == nil {
				if ts, _ := v.Value().(uint64); ts > 0 {
					s.Since = time.UnixMicro(int64(ts)).Format("Mon 2006-01-02 15:04:05 MST")
				}
			}
		}
		if v, err := obj.GetProperty(sdDest + ".Service.MemoryCurrent"); err == nil {
			if m, _ := v.Value().(uint64); m != math.MaxUint64 {
				s.MemoryBytes = m
			}
		}
		if v, err := obj.GetProperty(sdDest + ".Service.MainPID"); err == nil {
			pid, _ := v.Value().(uint32)
			s.PID = int(pid)
		}
		list = append(list, s)
	}
	return list
}
