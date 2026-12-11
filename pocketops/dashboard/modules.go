package main

// zrno modules: each Pocket* module brings its own API routes and UI tab and
// can be switched off with -modules / POCKETOPS_MODULES. The core only
// mounts them; a module never depends on another one.

import (
	"errors"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"pocketops/dashboard/box"
	"pocketops/dashboard/drop"
	"pocketops/dashboard/ops"
	"pocketops/dashboard/pocketnet"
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

// availableModules lists every module compiled into the binary, as
// constructors so a disabled module costs nothing (no tables, no goroutines).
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

// moduleOrder is the order of the tabs; the first one opens by default.
var moduleOrder = []string{"ops", "net", "drop"}

// mountModules registers the enabled modules ("net,foo", "all" or "none").
// A module that fails to start is logged and skipped; the rest keep working.
func mountModules(mux *http.ServeMux, c config) []moduleInfo {
	want := map[string]bool{}
	for _, id := range strings.Split(c.modules, ",") {
		want[strings.TrimSpace(id)] = true
	}
	avail := availableModules(c)
	infos := []moduleInfo{}
	for _, id := range moduleOrder {
		if !want["all"] && !want[id] {
			continue
		}
		m, err := avail[id]()
		if err != nil {
			log.Printf("module %s disabled: %v", id, err)
			continue
		}
		assets := m.Assets()
		_, err = fs.Stat(assets, "tab.css")
		m.Register(mux)
		mux.Handle("GET /m/"+m.ID()+"/", noCache(http.StripPrefix("/m/"+m.ID()+"/", http.FileServer(http.FS(assets)))))
		infos = append(infos, moduleInfo{ID: m.ID(), Title: m.Title(), CSS: err == nil})
		log.Printf("module %s (%s) enabled", m.ID(), m.Title())
	}
	return infos
}
