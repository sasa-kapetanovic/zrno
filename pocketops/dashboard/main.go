// zrno core: the web server of the box. It does login, security headers,
// the database and the UI shell (header, privacy mode, tabs), and mounts
// the Pocket* modules (modules.go), which bring everything else.
// Single static binary; the web UI is embedded. No runtime dependencies.
package main

import (
	"embed"
	"encoding/json"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"time"

	"pocketops/dashboard/auth"
	"pocketops/dashboard/box"
	"pocketops/dashboard/store"
)

//go:embed web
var webFS embed.FS

func envOr(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func main() {
	addr := flag.String("addr", envOr("POCKETOPS_ADDR", ":8080"), "listen address")
	iface := flag.String("iface", envOr("POCKETOPS_IFACE", "wlan0"), "Wi-Fi interface")
	noAuth := flag.Bool("no-auth", false, "disable login (local testing only)")
	dbPath := flag.String("db", envOr("POCKETOPS_DB", "/var/lib/zrno/zrno.db"), "zrno database (SQLite file)")
	mods := flag.String("modules", envOr("POCKETOPS_MODULES", "all"), `modules that may run: "all", "none" or a list like "ops,net" (each can still be switched off in the dashboard)`)
	flag.Parse()

	user := envOr("POCKETOPS_USER", "kapa")
	pass := os.Getenv("POCKETOPS_PASSWORD")
	if pass == "" && !*noAuth {
		log.Fatal("POCKETOPS_PASSWORD not set (use -no-auth only for local testing)")
	}

	db, err := store.OpenSQLite(*dbPath)
	if err != nil {
		log.Printf("database %s: %v (modules that need it stay off)", *dbPath, err)
		db = nil
	} else {
		log.Printf("database %s (box %s)", *dbPath, db.BoxID)
	}
	useAuth := !*noAuth
	h, err := newHandler(config{iface: *iface, db: db, dataDir: filepath.Dir(*dbPath), modules: *mods,
		restart: func() error { return box.RestartUnit(box.DashboardUnit) },
		auth:    useAuth, user: user, pass: pass})
	if err != nil {
		log.Fatal(err)
	}

	srv := &http.Server{
		Addr:              *addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		// no WriteTimeout: modules may keep live (SSE) connections open
	}
	log.Printf("zrno listening on %s (iface %s, login %v)", *addr, *iface, useAuth)
	log.Fatal(srv.ListenAndServe())
}

type config struct {
	iface      string
	db         *store.DB    // nil: modules that need it stay off
	dataDir    string       // where modules keep files (next to the database)
	modules    string       // which may run: "all", "none" or a list like "ops,net"
	restart    func() error // restarts the dashboard (nil: can't, e.g. tests)
	auth       bool
	user, pass string
}

// newHandler builds the whole web app: core routes, login, modules, UI shell.
func newHandler(c config) (http.Handler, error) {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/box", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, boxInfo(c.iface))
	})
	modules, states := mountModules(mux, c)
	mux.HandleFunc("GET /api/modules", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, modules)
	})
	registerModuleSwitch(mux, c, states)
	web, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", noCache(http.FileServer(http.FS(web))))
	mux.Handle("GET /login", noCache(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.ServeFileFS(w, r, web, "login.html")
	})))

	h := sameOrigin(mux)
	if c.auth {
		db := c.db
		if db == nil { // no database file: log in still works, sessions end on restart
			var err error
			if db, err = store.OpenSQLite(":memory:"); err != nil {
				return nil, err
			}
		}
		a, err := auth.New(db, c.user, c.pass)
		if err != nil {
			return nil, err
		}
		a.Register(mux)
		h = a.Require(h)
	}
	return securityHeaders(h), nil
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// noCache makes browsers re-check the UI files on every load: embedded
// files carry no date, so without it a stale script can outlive a deploy.
// They are a few KiB on the local network, so refetching costs nothing.
func noCache(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		h.ServeHTTP(w, r)
	})
}

// sameOrigin guards every request that changes something, for all
// modules: it must carry X-Zrno: 1 and not come from another site. HTML
// forms can't set custom headers, and a cross-site fetch with one needs a
// CORS preflight we never answer.
func sameOrigin(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead &&
			(r.Header.Get("X-Zrno") != "1" || r.Header.Get("Sec-Fetch-Site") == "cross-site") {
			http.Error(w, "forbidden", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func securityHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; style-src 'self'; script-src 'self'; img-src 'self' data:")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("X-Frame-Options", "DENY")
		h.Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}

// BoxInfo is what the header shows on every page: which Pi, and how it is
// connected. Saved names come in a stable order so privacy aliases
// ("Wi-Fi A", "Wi-Fi B") stay the same across modules.
type BoxInfo struct {
	Hostname string   `json:"hostname"`
	Mode     string   `json:"mode"` // client | ap | offline
	SSID     string   `json:"ssid"`
	Saved    []string `json:"saved"`
}

func boxInfo(iface string) BoxInfo {
	n := box.Network(iface)
	b := BoxInfo{Hostname: box.Hostname(), Mode: n.Mode, SSID: n.SSID, Saved: []string{}}
	for _, s := range n.Saved {
		b.Saved = append(b.Saved, s.Name)
	}
	return b
}
