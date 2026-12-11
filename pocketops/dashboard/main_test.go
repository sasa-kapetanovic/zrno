package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"pocketops/dashboard/store"
)

func get(t *testing.T, h http.Handler, path string, auth bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("GET", path, nil)
	if auth {
		r.SetBasicAuth("u", "p")
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func moduleIDs(t *testing.T, h http.Handler) []string {
	t.Helper()
	var mods []moduleInfo
	if err := json.Unmarshal(get(t, h, "/api/modules", true).Body.Bytes(), &mods); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, m := range mods {
		ids = append(ids, m.ID)
	}
	return ids
}

func TestCore(t *testing.T) {
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "zrno.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	h := newHandler(config{iface: "lo", db: db, modules: "all", auth: true, user: "u", pass: "p"})

	if w := get(t, h, "/api/box", false); w.Code != 401 || w.Header().Get("Content-Security-Policy") == "" {
		t.Fatalf("no login: %d, headers %v", w.Code, w.Header())
	}
	for _, p := range []string{"/", "/app.js", "/api/box"} {
		if w := get(t, h, p, true); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if ids := moduleIDs(t, h); len(ids) != 2 || ids[0] != "ops" || ids[1] != "net" {
		t.Fatalf("modules %v, want [ops net] in tab order", ids)
	}
	// each module brings its routes and its UI files
	for _, p := range []string{"/api/ops/history", "/api/ops/system", "/m/ops/tab.js", "/m/ops/tab.css",
		"/api/net/networks", "/m/net/tab.js"} {
		if w := get(t, h, p, true); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := get(t, h, "/api/ops/logs?prio=nope", true); w.Code != 400 {
		t.Errorf("bad log priority: %d", w.Code)
	}
	// the old PocketOps API is gone from the core
	if w := get(t, h, "/api/system", true); w.Code != 404 {
		t.Errorf("/api/system: %d, want 404", w.Code)
	}
}

func TestModulesSwitch(t *testing.T) {
	for _, c := range []struct {
		mods string
		db   bool
		want int
	}{
		{"none", true, 0},
		{"ops", true, 1},
		{"all", false, 1}, // no database: PocketNet stays off, PocketOps doesn't need it
	} {
		var db *store.DB
		if c.db {
			var err error
			if db, err = store.OpenSQLite(filepath.Join(t.TempDir(), "zrno.db")); err != nil {
				t.Fatal(err)
			}
		}
		h := newHandler(config{iface: "lo", db: db, modules: c.mods})
		if ids := moduleIDs(t, h); len(ids) != c.want {
			t.Errorf("modules=%s db=%v: %v", c.mods, c.db, ids)
		}
		if w := get(t, h, "/api/box", false); w.Code != 200 {
			t.Errorf("modules=%s: core /api/box %d", c.mods, w.Code)
		}
		if db != nil {
			db.Close()
		}
	}
}
