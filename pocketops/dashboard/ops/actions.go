package ops

// Actions: restart a watched service, add or forget a saved Wi-Fi network.
// The service runs as an unprivileged user; a polkit rule
// (pocketops/polkit/50-zrno.rules) allows exactly these and nothing else.
// Every action is logged with who did it and from where.

import (
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"slices"

	"pocketops/dashboard/auth"
	"pocketops/dashboard/box"
)

// restartable: the watched units; the polkit rule lists the same ones.
func restartable(unit string) bool { return slices.Contains(watchedUnits, unit) }

func restartUnit(unit string) error {
	if !restartable(unit) {
		return errors.New("not a service the dashboard may restart")
	}
	c, err := box.Bus()
	if err != nil {
		return err
	}
	var job string
	err = c.Object(sdDest, sdPath).Call(sdDest+".Manager.RestartUnit", 0, unit, "replace").Store(&job)
	return box.DBusErr(err)
}

// who: "kapa from 192.0.2.10", for the journal.
func who(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	user := "?"
	if s, ok := auth.Current(r); ok {
		user = s.User
	}
	return user + " from " + host
}

func actionError(w http.ResponseWriter, err error) {
	code := http.StatusBadRequest
	if errors.Is(err, box.ErrNotAllowed) {
		code = http.StatusForbidden
	}
	http.Error(w, err.Error(), code)
}

func (m *Module) handleRestart(w http.ResponseWriter, r *http.Request) {
	unit := r.PathValue("unit")
	if err := restartUnit(unit); err != nil {
		log.Printf("action: restart %s by %s failed: %v", unit, who(r), err)
		actionError(w, err)
		return
	}
	log.Printf("action: %s restarted %s", who(r), unit)
	w.WriteHeader(http.StatusNoContent)
}

func (m *Module) handleAddWiFi(w http.ResponseWriter, r *http.Request) {
	var n box.NewWiFi
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&n); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := box.AddWiFi(m.iface, n); err != nil {
		log.Printf("action: add Wi-Fi %q by %s failed: %v", n.SSID, who(r), err)
		actionError(w, err)
		return
	}
	log.Printf("action: %s added Wi-Fi %q (priority %d)", who(r), n.SSID, n.Priority)
	w.WriteHeader(http.StatusCreated)
}

func (m *Module) handleForgetWiFi(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := box.ForgetWiFi(m.iface, name); err != nil {
		log.Printf("action: forget Wi-Fi %q by %s failed: %v", name, who(r), err)
		actionError(w, err)
		return
	}
	log.Printf("action: %s forgot Wi-Fi %q", who(r), name)
	w.WriteHeader(http.StatusNoContent)
}
