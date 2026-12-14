package main

// zrno modules: each Pocket* module brings its own API routes and UI tab.
// The core only mounts them; a module never depends on another one.
//
// Which modules run: the config (-modules / POCKETOPS_MODULES, default
// "all") says which may run at all; of those, the ones switched off in the
// dashboard (Modules, in the top-right menu) are skipped. That choice is in
// the database (zrno_meta "modules_off") and applies after a restart, which
// the dashboard does by itself: a module that is off costs nothing (no
// tables, no goroutines, no routes). Its data stays for when it comes back.

import (
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"pocketops/dashboard/auth"
	"pocketops/dashboard/box"
	"pocketops/dashboard/drop"
	"pocketops/dashboard/ops"
	"pocketops/dashboard/pocketnet"
	"pocketops/dashboard/store"
)

// module is what a Pocket* package provides.
type module interface {
	ID() string    // short id: API under /api/<id>/, UI files under /m/<id>/
	Title() string // tab label
	Assets() fs.FS // must contain tab.js; tab.css is optional
	Register(mux *http.ServeMux)
}

type moduleInfo struct {
	ID    string `json:"id"`
	Title string `json:"title"`
	CSS   bool   `json:"css"`
}

// catalog: every module compiled in, in tab order (the first one opens by
// default), with what the Modules panel says about it.
var catalog = []struct{ ID, Title, About string }{
	{"ops", "PocketOps", "The Pi itself: CPU, memory, Wi-Fi, services and logs."},
	{"net", "PocketNet", "Devices on the network the Pi is on, and tools: ping, traceroute, DNS, HTTP, speed test."},
	{"drop", "PocketDrop", "Files and text between your phone and laptop, through the Pi."},
}

func inCatalog(id string) bool {
	return slices.ContainsFunc(catalog, func(m struct{ ID, Title, About string }) bool { return m.ID == id })
}

// availableModules: constructors, so a module that is off costs nothing.
func availableModules(c config) map[string]func() (module, error) {
	return map[string]func() (module, error){
		"ops": func() (module, error) { return ops.New(c.iface), nil },
		"net": func() (module, error) {
			return pocketnet.New(c.iface, c.db, func() string { return box.Network(c.iface).SSID })
		},
		"drop": func() (module, error) {
			if c.dataDir == "" {
				return nil, errors.New("no data folder")
			}
			return drop.New(filepath.Join(c.dataDir, "drop"),
				drop.Bytes(os.Getenv("POCKETDROP_QUOTA_MB"), 5<<30),
				drop.Bytes(os.Getenv("POCKETDROP_RESERVE_MB"), 1<<30))
		},
	}
}

// ModuleState is one row of the Modules panel.
type ModuleState struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	About    string `json:"about"`
	On       bool   `json:"on"`              // switched on in the dashboard
	Allowed  bool   `json:"allowed"`         // the config lets it run
	Running  bool   `json:"running"`         // running right now
	Error    string `json:"error,omitempty"` // why it didn't start
	Settable bool   `json:"settable"`        // false: no database to keep the choice
}

// configAllows parses "all", "none" or "ops,net".
func configAllows(list string) map[string]bool {
	want := map[string]bool{}
	for _, id := range strings.Split(list, ",") {
		want[strings.TrimSpace(id)] = true
	}
	return want
}

// mountModules registers the modules that the config allows and the
// dashboard hasn't switched off. A module that fails to start is logged
// and skipped; the rest keep working.
func mountModules(mux *http.ServeMux, c config) ([]moduleInfo, []ModuleState) {
	allow := configAllows(c.modules)
	off := modulesOff(c.db)
	avail := availableModules(c)
	infos := []moduleInfo{}
	var states []ModuleState
	for _, e := range catalog {
		st := ModuleState{ID: e.ID, Title: e.Title, About: e.About, On: !off[e.ID],
			Allowed: allow["all"] || allow[e.ID], Settable: c.db != nil}
		if st.Allowed && st.On {
			if m, err := avail[e.ID](); err != nil {
				log.Printf("module %s disabled: %v", e.ID, err)
				st.Error = err.Error()
			} else {
				assets := m.Assets()
				_, err = fs.Stat(assets, "tab.css")
				m.Register(mux)
				mux.Handle("GET /m/"+m.ID()+"/", noCache(http.StripPrefix("/m/"+m.ID()+"/", http.FileServer(http.FS(assets)))))
				infos = append(infos, moduleInfo{ID: m.ID(), Title: m.Title(), CSS: err == nil})
				st.Running = true
				log.Printf("module %s (%s) enabled", m.ID(), m.Title())
			}
		} else if st.Allowed {
			log.Printf("module %s switched off in the dashboard", e.ID)
		}
		states = append(states, st)
	}
	return infos, states
}

const modulesOffKey = "modules_off"

// modulesOff: the modules switched off in the dashboard.
func modulesOff(db *store.DB) map[string]bool {
	off := map[string]bool{}
	if db == nil {
		return off
	}
	var v string
	if err := db.QueryRow(`SELECT value FROM zrno_meta WHERE key = ?`, modulesOffKey).Scan(&v); err != nil {
		return off
	}
	for _, id := range strings.Split(v, ",") {
		if id != "" {
			off[id] = true
		}
	}
	return off
}

func saveModulesOff(db *store.DB, off []string) error {
	_, err := db.Exec(`INSERT INTO zrno_meta (key, value) VALUES (?, ?)
		ON CONFLICT (key) DO UPDATE SET value = excluded.value`, modulesOffKey, strings.Join(off, ","))
	return err
}

// registerModuleSwitch: GET /api/core/modules lists every module with its
// state; PUT {"off": ["drop"]} saves which are off and restarts the
// dashboard so it applies. Writes go through the core's sameOrigin guard.
func registerModuleSwitch(mux *http.ServeMux, c config, states []ModuleState) {
	mux.HandleFunc("GET /api/core/modules", func(w http.ResponseWriter, r *http.Request) {
		cur := slices.Clone(states)
		off := modulesOff(c.db) // saved but not applied yet, if a restart failed
		for i := range cur {
			cur[i].On = !off[cur[i].ID]
		}
		writeJSON(w, cur)
	})
	mux.HandleFunc("PUT /api/core/modules", func(w http.ResponseWriter, r *http.Request) {
		if c.db == nil {
			http.Error(w, "no database: the choice can't be kept (switch modules with POCKETOPS_MODULES)", http.StatusServiceUnavailable)
			return
		}
		var req struct {
			Off []string `json:"off"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1024)).Decode(&req); err != nil {
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		off := []string{}
		for _, id := range req.Off {
			if !inCatalog(id) {
				http.Error(w, "unknown module "+id, http.StatusBadRequest)
				return
			}
			if !slices.Contains(off, id) {
				off = append(off, id)
			}
		}
		slices.Sort(off)
		if err := saveModulesOff(c.db, off); err != nil {
			httpErr(w, err)
			return
		}
		log.Printf("action: %s set modules off: [%s]", who(r), strings.Join(off, ","))
		if c.restart == nil {
			writeJSON(w, map[string]any{"restarting": false, "note": "saved; restart the dashboard to apply"})
			return
		}
		writeJSON(w, map[string]any{"restarting": true})
		go func() {
			time.Sleep(500 * time.Millisecond) // let the answer reach the browser first
			if err := c.restart(); err != nil {
				log.Printf("modules: restart failed: %v (the change applies at the next restart)", err)
			}
		}()
	})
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

func httpErr(w http.ResponseWriter, err error) {
	log.Printf("error: %v", err)
	http.Error(w, "internal error", http.StatusInternalServerError)
}
