// Package ops is the PocketOps module: what the Pi itself is doing.
//
// Overview: live CPU, memory, temperature and Wi-Fi traffic (sampled every
// 2 s, 30 min kept in memory, streamed over SSE), system facts and power
// health. Network: Wi-Fi connection, fallback state and saved networks.
// Services and Logs: a fixed list of units. Actions (actions.go): restart
// one of those units, add or forget a saved Wi-Fi network.
package ops

import (
	"embed"
	"encoding/json"
	"io/fs"
	"net/http"
	"time"

	"pocketops/dashboard/box"
)

//go:embed web
var webFS embed.FS

type Module struct {
	iface string
	col   *Collector
}

// New starts the metrics collector; it only runs while the module is on.
func New(iface string) *Module {
	col := NewCollector(iface, 900) // 900 samples x 2 s = 30 min of history
	go col.Run(2 * time.Second)
	return &Module{iface: iface, col: col}
}

func (m *Module) ID() string    { return "ops" }
func (m *Module) Title() string { return "PocketOps" }
func (m *Module) Assets() fs.FS { w, _ := fs.Sub(webFS, "web"); return w }

func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/ops/history", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, m.col.History())
	})
	mux.HandleFunc("GET /api/ops/stream", m.col.ServeSSE)
	mux.HandleFunc("GET /api/ops/system", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, systemInfo(r.Context()))
	})
	mux.HandleFunc("GET /api/ops/network", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, box.Network(m.iface))
	})
	mux.HandleFunc("GET /api/ops/services", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, services())
	})
	mux.HandleFunc("POST /api/ops/services/{unit}/restart", m.handleRestart)
	mux.HandleFunc("POST /api/ops/wifi", m.handleAddWiFi)
	mux.HandleFunc("DELETE /api/ops/wifi/{name}", m.handleForgetWiFi)
	mux.HandleFunc("GET /api/ops/logs", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		lines, err := logs(r.Context(), q.Get("unit"), q.Get("prio"), q.Get("n"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"units": watchedUnits, "lines": lines})
	})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
