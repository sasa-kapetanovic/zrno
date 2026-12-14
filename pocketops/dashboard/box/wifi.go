package box

// Changing saved Wi-Fi networks: add one, forget one. NetworkManager does
// the work over D-Bus; the dashboard's unprivileged user may do exactly
// this through a polkit rule (pocketops/polkit/50-zrno.rules) and nothing
// more. The fallback script (wifi-fallback.sh) picks up new networks by
// itself: it connects to the highest-priority saved network in range.

import (
	"crypto/rand"
	"errors"
	"fmt"
	"strings"
	"unicode"

	"github.com/godbus/dbus/v5"
)

// ErrNotAllowed: polkit refused (the rule isn't installed: run make deploy).
var ErrNotAllowed = errors.New("the Pi refused: permission rule missing (run make deploy)")

// NewWiFi is a network to add.
type NewWiFi struct {
	SSID     string `json:"ssid"`
	Password string `json:"password"` // "" = open network
	Priority int    `json:"priority"`
	Hidden   bool   `json:"hidden"`
}

// Validate checks what NetworkManager would refuse, with plain messages.
func (n *NewWiFi) Validate() error {
	n.SSID = strings.TrimSpace(n.SSID)
	switch {
	case n.SSID == "" || len(n.SSID) > 32:
		return errors.New("network name must be 1 to 32 bytes")
	case strings.IndexFunc(n.SSID, unicode.IsControl) >= 0:
		return errors.New("network name has control characters")
	case strings.EqualFold(n.SSID, APConnection):
		return errors.New("that name is the Pi's own access point")
	case n.Priority < 0 || n.Priority > 100:
		return errors.New("priority must be 0 to 100")
	}
	if p := n.Password; p != "" {
		if len(p) == 64 && isHex(p) {
			return nil // a raw WPA key
		}
		if len(p) < 8 || len(p) > 63 {
			return errors.New("Wi-Fi password must be 8 to 63 characters")
		}
		for _, r := range p {
			if r < 0x20 || r > 0x7e {
				return errors.New("Wi-Fi password: only plain ASCII letters, digits and symbols")
			}
		}
	}
	return nil
}

func isHex(s string) bool {
	for _, r := range s {
		if !strings.ContainsRune("0123456789abcdefABCDEF", r) {
			return false
		}
	}
	return true
}

// AddWiFi saves a new network for iface, connected automatically when it
// is the best one in range.
func AddWiFi(iface string, n NewWiFi) error {
	if err := n.Validate(); err != nil {
		return err
	}
	c, err := Bus()
	if err != nil {
		return err
	}
	for _, s := range savedWiFi(c, iface) {
		if s.ssid == n.SSID || s.name == n.SSID {
			return fmt.Errorf("%q is already saved", n.SSID)
		}
	}
	conn := map[string]map[string]dbus.Variant{
		"connection": {
			"id":                   dbus.MakeVariant(n.SSID),
			"uuid":                 dbus.MakeVariant(newUUID()),
			"type":                 dbus.MakeVariant("802-11-wireless"),
			"interface-name":       dbus.MakeVariant(iface),
			"autoconnect":          dbus.MakeVariant(true),
			"autoconnect-priority": dbus.MakeVariant(int32(n.Priority)),
		},
		"802-11-wireless": {
			"ssid":   dbus.MakeVariant([]byte(n.SSID)),
			"mode":   dbus.MakeVariant("infrastructure"),
			"hidden": dbus.MakeVariant(n.Hidden),
		},
		"ipv4": {"method": dbus.MakeVariant("auto")},
		"ipv6": {"method": dbus.MakeVariant("auto")},
	}
	if n.Password != "" {
		conn["802-11-wireless-security"] = map[string]dbus.Variant{
			"key-mgmt": dbus.MakeVariant("wpa-psk"),
			"psk":      dbus.MakeVariant(n.Password),
		}
	}
	var path dbus.ObjectPath
	err = c.Object(nmDest, nmPath+"/Settings").Call(nmDest+".Settings.AddConnection", 0, conn).Store(&path)
	return dbusErr(err)
}

// ForgetWiFi deletes a saved network by the name the dashboard shows. The
// Pi's own access point and the network it is on right now can't be
// forgotten: either would cut the dashboard off.
func ForgetWiFi(iface, name string) error {
	if name == APConnection {
		return errors.New("the Pi's own access point can't be forgotten")
	}
	c, err := Bus()
	if err != nil {
		return err
	}
	for _, s := range savedWiFi(c, iface) {
		if s.name != name {
			continue
		}
		if s.active {
			return errors.New("the Pi is connected to it right now: it can't be forgotten from here")
		}
		return dbusErr(c.Object(nmDest, s.path).Call(nmDest+".Settings.Connection.Delete", 0).Err)
	}
	return fmt.Errorf("no saved network %q", name)
}

type savedNet struct {
	name, ssid string
	path       dbus.ObjectPath
	active     bool
}

// savedWiFi lists saved Wi-Fi connections with the names Network shows.
func savedWiFi(c *dbus.Conn, iface string) []savedNet {
	active := map[dbus.ObjectPath]bool{}
	var acs []dbus.ObjectPath
	if v, err := c.Object(nmDest, nmPath).GetProperty(nmDest + ".ActiveConnections"); err == nil {
		acs, _ = v.Value().([]dbus.ObjectPath)
	}
	for _, ac := range acs {
		if a, err := props(c, nmDest, ac, nmDest+".Connection.Active"); err == nil {
			active[vPath(a, "Connection")] = true
		}
	}
	var paths []dbus.ObjectPath
	if err := c.Object(nmDest, nmPath+"/Settings").Call(nmDest+".Settings.ListConnections", 0).Store(&paths); err != nil {
		return nil
	}
	var list []savedNet
	for _, p := range paths {
		s, err := connSettings(c, p)
		if err != nil || s.str("connection", "type") != "802-11-wireless" {
			continue
		}
		list = append(list, savedNet{
			name:   strings.TrimPrefix(s.str("connection", "id"), "netplan-"+iface+"-"),
			ssid:   s.ssid(),
			path:   p,
			active: active[p],
		})
	}
	return list
}

// dbusErr turns polkit refusals into ErrNotAllowed, other errors into
// their message without the D-Bus error name.
func dbusErr(err error) error {
	var de dbus.Error
	if !errors.As(err, &de) {
		return err
	}
	if strings.Contains(de.Name, "PermissionDenied") || strings.Contains(de.Name, "AccessDenied") ||
		strings.Contains(de.Name, "InteractiveAuthorizationRequired") {
		return ErrNotAllowed
	}
	if len(de.Body) > 0 {
		if s, ok := de.Body[0].(string); ok {
			return errors.New(s)
		}
	}
	return errors.New(de.Name)
}

// DBusErr is dbusErr for other packages (systemd calls in ops).
func DBusErr(err error) error { return dbusErr(err) }

func newUUID() string {
	var b [16]byte
	rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}
