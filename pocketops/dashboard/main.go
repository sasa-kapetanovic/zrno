// PocketOps dashboard: read-only system monitor for a Raspberry Pi Zero W.
// Single static binary; the web UI is embedded. No runtime dependencies.
package main

import (
	"context"
	"crypto/subtle"
	"embed"
	"encoding/json"
	"flag"
	"io/fs"
	"log"
	"net/http"
	"os"
	"time"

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
	mods := flag.String("modules", envOr("POCKETOPS_MODULES", "all"), `modules to enable: "all", "none" or a list like "net"`)
	flag.Parse()

	user := envOr("POCKETOPS_USER", "kapa")
	pass := os.Getenv("POCKETOPS_PASSWORD")
	if pass == "" && !*noAuth {
		log.Fatal("POCKETOPS_PASSWORD not set (use -no-auth only for local testing)")
	}

	col := NewCollector(*iface, 900) // 900 samples x 2 s = 30 min of history
	go col.Run(2 * time.Second)

	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/history", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, col.History())
	})
	mux.HandleFunc("GET /api/stream", col.ServeSSE)
	mux.HandleFunc("GET /api/system", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, systemInfo(r.Context()))
	})
	mux.HandleFunc("GET /api/network", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, networkInfo(*iface))
	})
	mux.HandleFunc("GET /api/services", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, services())
	})
	mux.HandleFunc("GET /api/logs", func(w http.ResponseWriter, r *http.Request) {
		lines, err := logs(r.Context(), r.URL.Query().Get("unit"), r.URL.Query().Get("prio"), r.URL.Query().Get("n"))
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		writeJSON(w, map[string]any{"units": logUnits(), "lines": lines})
	})
	db, err := store.OpenSQLite(*dbPath)
	if err != nil {
		log.Printf("database %s: %v (modules that need it stay off)", *dbPath, err)
		db = nil
	} else {
		log.Printf("database %s (box %s)", *dbPath, db.BoxID)
	}
	modules := mountModules(mux, *iface, db, *mods)
	mux.HandleFunc("GET /api/modules", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, modules)
	})
	web, _ := fs.Sub(webFS, "web")
	mux.Handle("GET /", noCache(http.FileServer(http.FS(web))))

	var h http.Handler = mux
	if !*noAuth {
		h = basicAuth(user, pass, h)
	}
	h = securityHeaders(h)

	srv := &http.Server{
		Addr:              *addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		// no WriteTimeout: /api/stream is a long-lived SSE connection
	}
	log.Printf("PocketOps dashboard listening on %s (iface %s, auth %v)", *addr, *iface, !*noAuth)
	log.Fatal(srv.ListenAndServe())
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

func basicAuth(user, pass string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u, p, ok := r.BasicAuth()
		if !ok ||
			subtle.ConstantTimeCompare([]byte(u), []byte(user)) != 1 ||
			subtle.ConstantTimeCompare([]byte(p), []byte(pass)) != 1 {
			w.Header().Set("WWW-Authenticate", `Basic realm="PocketOps", charset="UTF-8"`)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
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

// run executes a command with a timeout and returns trimmed stdout.
func run(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := commandOutput(ctx, name, args...)
	return out, err
}
