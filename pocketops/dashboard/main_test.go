package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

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
	h, err := newHandler(config{iface: "lo", db: db, dataDir: t.TempDir(), modules: "all", auth: true, user: "u", pass: "p"})
	if err != nil {
		t.Fatal(err)
	}

	if w := get(t, h, "/api/box", false); w.Code != 401 || w.Header().Get("Content-Security-Policy") == "" ||
		w.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("no login: %d, headers %v", w.Code, w.Header())
	}
	// the login page and what it needs load without logging in; the app doesn't
	for p, want := range map[string]int{"/login": 200, "/login.js": 200, "/style.css": 200, "/": 303, "/app.js": 303} {
		if w := get(t, h, p, false); w.Code != want {
			t.Errorf("%s without login: %d, want %d", p, w.Code, want)
		}
	}
	if w := get(t, h, "/login", false); !strings.Contains(w.Body.String(), `<form class="card login"`) {
		t.Error("/login is not the login page")
	}
	for _, p := range []string{"/", "/app.js", "/api/box"} {
		if w := get(t, h, p, true); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if ids := moduleIDs(t, h); len(ids) != 3 || ids[0] != "ops" || ids[1] != "net" || ids[2] != "drop" {
		t.Fatalf("modules %v, want [ops net drop] in tab order", ids)
	}
	// each module brings its routes and its UI files
	for _, p := range []string{"/api/ops/history", "/api/ops/system", "/m/ops/tab.js", "/m/ops/tab.css",
		"/api/net/networks", "/m/net/tab.js", "/api/drop/files", "/m/drop/tab.js"} {
		if w := get(t, h, p, true); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := get(t, h, "/api/ops/logs?prio=nope", true); w.Code != 400 {
		t.Errorf("bad log priority: %d", w.Code)
	}
	// writes need the dashboard's own header, for every module (logged in
	// the way a browser is: with a session cookie)
	lr := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"user":"u","password":"p"}`))
	lr.Header.Set("X-Zrno", "1")
	lw := httptest.NewRecorder()
	h.ServeHTTP(lw, lr)
	if lw.Code != 200 {
		t.Fatalf("login: %d", lw.Code)
	}
	session := lw.Result().Cookies()[0]
	for _, c := range []struct {
		hdr  map[string]string
		want int
	}{
		{nil, 403},
		{map[string]string{"X-Zrno": "1", "Sec-Fetch-Site": "cross-site"}, 403},
		{map[string]string{"X-Zrno": "1", "Sec-Fetch-Site": "same-origin"}, 204},
	} {
		r := httptest.NewRequest("PUT", "/api/drop/files/a.txt", strings.NewReader("hi"))
		r.AddCookie(session)
		for k, v := range c.hdr {
			r.Header.Set(k, v)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if c.want == 403 && w.Code != 403 || c.want != 403 && w.Code != 201 {
			t.Errorf("PUT with %v: %d", c.hdr, w.Code)
		}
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
		{"all", false, 2}, // no database: PocketNet stays off; PocketOps and PocketDrop don't need it
	} {
		var db *store.DB
		if c.db {
			var err error
			if db, err = store.OpenSQLite(filepath.Join(t.TempDir(), "zrno.db")); err != nil {
				t.Fatal(err)
			}
		}
		h, err := newHandler(config{iface: "lo", db: db, dataDir: t.TempDir(), modules: c.mods})
		if err != nil {
			t.Fatal(err)
		}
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

// Without a database file, login still works (sessions in memory).
func TestLoginWithoutDatabase(t *testing.T) {
	h, err := newHandler(config{iface: "lo", modules: "none", auth: true, user: "u", pass: "p"})
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"user":"u","password":"p"}`))
	r.Header.Set("X-Zrno", "1")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || len(w.Result().Cookies()) != 1 {
		t.Fatalf("login: %d", w.Code)
	}
	r = httptest.NewRequest("GET", "/api/box", nil)
	r.AddCookie(w.Result().Cookies()[0])
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("with session: %d", w.Code)
	}
	// login itself needs the dashboard's header: no logging in from another site
	r = httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"user":"u","password":"p"}`))
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 403 {
		t.Fatalf("login without X-Zrno: %d", w.Code)
	}
}

// Switching modules off in the dashboard: saved in the database, applied
// at the next start (the restart the dashboard asks systemd for).
func TestModuleSwitch(t *testing.T) {
	db, err := store.OpenSQLite(filepath.Join(t.TempDir(), "zrno.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	restarted := make(chan bool, 1)
	c := config{iface: "lo", db: db, dataDir: t.TempDir(), modules: "ops,drop",
		restart: func() error { restarted <- true; return nil }}
	h, err := newHandler(c)
	if err != nil {
		t.Fatal(err)
	}
	states := func(h http.Handler) map[string]ModuleState {
		var list []ModuleState
		if err := json.Unmarshal(get(t, h, "/api/core/modules", false).Body.Bytes(), &list); err != nil {
			t.Fatal(err)
		}
		m := map[string]ModuleState{}
		for _, s := range list {
			m[s.ID] = s
		}
		return m
	}
	s := states(h)
	if len(s) != 3 || !s["ops"].Running || !s["drop"].Running || s["net"].Allowed || s["net"].Running || !s["net"].On || !s["ops"].Settable {
		t.Fatalf("start: %+v", s)
	}
	put := func(body string, hdr bool) int {
		r := httptest.NewRequest("PUT", "/api/core/modules", strings.NewReader(body))
		if hdr {
			r.Header.Set("X-Zrno", "1")
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	if code := put(`{"off":["drop"]}`, false); code != http.StatusForbidden {
		t.Fatalf("without X-Zrno: %d", code)
	}
	if code := put(`{"off":["nope"]}`, true); code != http.StatusBadRequest {
		t.Fatalf("unknown module: %d", code)
	}
	if code := put(`{"off":["drop","drop"]}`, true); code != 200 {
		t.Fatalf("switch off: %d", code)
	}
	select {
	case <-restarted:
	case <-time.After(3 * time.Second):
		t.Fatal("no restart asked")
	}
	if s = states(h); s["drop"].On || !s["drop"].Running { // saved, not applied yet
		t.Fatalf("before restart: %+v", s["drop"])
	}

	h2, err := newHandler(c) // "after the restart"
	if err != nil {
		t.Fatal(err)
	}
	if ids := moduleIDs(t, h2); strings.Join(ids, ",") != "ops" {
		t.Fatalf("after restart: %v", ids)
	}
	if w := get(t, h2, "/api/drop/files", false); w.Code != 404 && w.Code != 405 {
		t.Fatalf("drop API must be gone: %d", w.Code)
	}
	if s = states(h2); s["drop"].On || s["drop"].Running {
		t.Fatalf("after restart: %+v", s["drop"])
	}

	// without a database the choice can't be kept
	h3, _ := newHandler(config{iface: "lo", modules: "ops"})
	r := httptest.NewRequest("PUT", "/api/core/modules", strings.NewReader(`{"off":[]}`))
	r.Header.Set("X-Zrno", "1")
	w := httptest.NewRecorder()
	h3.ServeHTTP(w, r)
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("no db: %d", w.Code)
	}
}
