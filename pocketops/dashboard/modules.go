package main

// zrno modules: each Pocket* module brings its own API routes and UI tab and
// can be switched off with -modules / POCKETOPS_MODULES. This is the first
// step towards the zrno core split (see README roadmap).

import (
	"io/fs"
	"log"
	"net/http"
	"strings"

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

// availableModules lists every module compiled into the binary.
func availableModules(iface string) []module {
	return []module{
		pocketnet.New(iface),
	}
}

// mountModules registers the enabled modules ("net,foo", "all" or "none").
func mountModules(mux *http.ServeMux, iface, enabled string) []moduleInfo {
	want := map[string]bool{}
	for _, id := range strings.Split(enabled, ",") {
		want[strings.TrimSpace(id)] = true
	}
	infos := []moduleInfo{}
	for _, m := range availableModules(iface) {
		if !want["all"] && !want[m.ID()] {
			continue
		}
		assets := m.Assets()
		_, err := fs.Stat(assets, "tab.css")
		m.Register(mux)
		mux.Handle("GET /m/"+m.ID()+"/", http.StripPrefix("/m/"+m.ID()+"/", http.FileServer(http.FS(assets))))
		infos = append(infos, moduleInfo{ID: m.ID(), Title: m.Title(), CSS: err == nil})
		log.Printf("module %s (%s) enabled", m.ID(), m.Title())
	}
	return infos
}
