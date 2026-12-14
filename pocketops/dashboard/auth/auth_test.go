package auth

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"pocketops/dashboard/store"
)

type clock struct{ t time.Time }

func (c *clock) now() time.Time { return c.t }

func setup(t *testing.T) (*Auth, http.Handler, *clock) {
	t.Helper()
	db, err := store.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	a, err := New(db, "kapa", "s3cret-pass")
	if err != nil {
		t.Fatal(err)
	}
	c := &clock{t: time.Unix(1_800_000_000, 0)}
	a.now, a.lim.now = c.now, c.now
	mux := http.NewServeMux()
	a.Register(mux)
	mux.HandleFunc("GET /api/box", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("box")) })
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) { w.Write([]byte("page")) })
	return a, a.Require(mux), c
}

func req(h http.Handler, method, path, body string, mod func(*http.Request)) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "10.0.0.7:5555"
	if mod != nil {
		mod(r)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func loginFrom(h http.Handler, user, pass, addr string) *httptest.ResponseRecorder {
	body, _ := json.Marshal(map[string]string{"user": user, "password": pass})
	return req(h, "POST", "/api/login", string(body), func(r *http.Request) {
		if addr != "" {
			r.RemoteAddr = addr
		}
	})
}

func login(h http.Handler, user, pass string) *httptest.ResponseRecorder {
	return loginFrom(h, user, pass, "")
}

func withCookie(c *http.Cookie) func(*http.Request) { return func(r *http.Request) { r.AddCookie(c) } }

func TestLoginFlow(t *testing.T) {
	a, h, _ := setup(t)

	// not logged in: pages go to the login page, the API says 401, and
	// nothing ever asks the browser for Basic auth (no popup)
	if w := req(h, "GET", "/", "", nil); w.Code != 303 || w.Header().Get("Location") != "/login" {
		t.Fatalf("page: %d %v", w.Code, w.Header())
	}
	if w := req(h, "GET", "/api/box", "", nil); w.Code != 401 || w.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("api: %d %v", w.Code, w.Header())
	}

	if w := login(h, "kapa", "wrong"); w.Code != 401 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	w := login(h, "kapa", "s3cret-pass")
	if w.Code != 200 {
		t.Fatalf("login: %d %s", w.Code, w.Body)
	}
	c := w.Result().Cookies()[0]
	if c.Name != CookieName || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || len(c.Value) < 40 {
		t.Fatalf("cookie: %+v", c)
	}
	if w := req(h, "GET", "/api/box", "", withCookie(c)); w.Code != 200 {
		t.Fatalf("with cookie: %d", w.Code)
	}

	// the database has only the token's hash: a copy of it can't log in
	var stored string
	a.db.QueryRow(`SELECT token_hash FROM core_sessions`).Scan(&stored)
	if stored == c.Value || stored != hashToken(c.Value) {
		t.Fatalf("stored %q for token %q", stored, c.Value)
	}

	// log out: the cookie stops working
	if w := req(h, "POST", "/api/logout", "", withCookie(c)); w.Code != 204 {
		t.Fatalf("logout: %d", w.Code)
	}
	if w := req(h, "GET", "/api/box", "", withCookie(c)); w.Code != 401 {
		t.Fatalf("after logout: %d", w.Code)
	}
}

func TestLogoutOthers(t *testing.T) {
	_, h, _ := setup(t)
	phone := login(h, "kapa", "s3cret-pass").Result().Cookies()[0]
	laptop := login(h, "kapa", "s3cret-pass").Result().Cookies()[0]
	if w := req(h, "POST", "/api/logout?others=1", "", withCookie(laptop)); w.Code != 200 || !strings.Contains(w.Body.String(), `"ended":1`) {
		t.Fatalf("others: %d %s", w.Code, w.Body)
	}
	if req(h, "GET", "/api/box", "", withCookie(phone)).Code != 401 || req(h, "GET", "/api/box", "", withCookie(laptop)).Code != 200 {
		t.Fatal("phone must be out, laptop still in")
	}
}

func TestExpiry(t *testing.T) {
	_, h, c := setup(t)
	ck := login(h, "kapa", "s3cret-pass").Result().Cookies()[0]
	use := func() int { return req(h, "GET", "/api/box", "", withCookie(ck)).Code }

	c.t = c.t.Add(29 * 24 * time.Hour) // used within 30 days: still in, and renewed
	if use() != 200 {
		t.Fatal("day 29")
	}
	c.t = c.t.Add(29 * 24 * time.Hour) // day 58, 29 days after last use
	if use() != 200 {
		t.Fatal("day 58: use renews the session")
	}
	c.t = c.t.Add(31 * 24 * time.Hour) // 31 days unused
	if use() != 401 {
		t.Fatal("unused for 31 days must end")
	}

	ck = login(h, "kapa", "s3cret-pass").Result().Cookies()[0]
	for i := range 7 { // used every 25 days: fine up to day 175 …
		c.t = c.t.Add(25 * 24 * time.Hour)
		if use() != 200 {
			t.Fatalf("day %d", 25*(i+1))
		}
	}
	c.t = c.t.Add(25 * 24 * time.Hour) // … but day 200 is past the 180-day limit
	if use() != 401 {
		t.Fatal("must end 180 days after login")
	}
}

func TestBasicAuthForScripts(t *testing.T) {
	_, h, _ := setup(t)
	ok := func(r *http.Request) { r.SetBasicAuth("kapa", "s3cret-pass") }
	if w := req(h, "GET", "/api/box", "", ok); w.Code != 200 {
		t.Fatalf("curl -u: %d", w.Code)
	}
	// a browser that still remembers the old popup's password: login page anyway
	browser := func(r *http.Request) {
		r.SetBasicAuth("kapa", "s3cret-pass")
		r.Header.Set("Sec-Fetch-Mode", "navigate")
	}
	if w := req(h, "GET", "/", "", browser); w.Code != 303 {
		t.Fatalf("browser with remembered Basic: %d", w.Code)
	}
	browserAPI := func(r *http.Request) {
		r.SetBasicAuth("kapa", "s3cret-pass")
		r.Header.Set("Sec-Fetch-Site", "same-origin")
	}
	if w := req(h, "GET", "/api/box", "", browserAPI); w.Code != 401 {
		t.Fatalf("browser fetch with remembered Basic: %d", w.Code)
	}
	bad := func(r *http.Request) { r.SetBasicAuth("kapa", "nope") }
	if w := req(h, "GET", "/api/box", "", bad); w.Code != 401 || w.Header().Get("WWW-Authenticate") != "" {
		t.Fatalf("bad basic: %d %v", w.Code, w.Header())
	}
}

func TestLockout(t *testing.T) {
	_, h, c := setup(t)
	for i := range 5 {
		if w := login(h, "kapa", "guess"); w.Code != 401 {
			t.Fatalf("miss %d: %d", i+1, w.Code)
		}
	}
	// locked: even the right password waits, by form and by Basic
	w := login(h, "kapa", "s3cret-pass")
	if w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("locked: %d %v", w.Code, w.Header())
	}
	if w := req(h, "GET", "/api/box", "", func(r *http.Request) { r.SetBasicAuth("kapa", "s3cret-pass") }); w.Code != 429 {
		t.Fatalf("locked basic: %d", w.Code)
	}
	// another address is not locked
	w = loginFrom(h, "kapa", "s3cret-pass", "10.0.0.8:1")
	if w.Code != 200 {
		t.Fatalf("other address: %d", w.Code)
	}
	c.t = c.t.Add(61 * time.Second)
	if w := login(h, "kapa", "s3cret-pass"); w.Code != 200 {
		t.Fatalf("after the lock: %d", w.Code)
	}
}

func TestLimiterLocksLonger(t *testing.T) {
	l := newLimiter()
	now := time.Unix(0, 0)
	l.now = func() time.Time { return now }
	for range 4 {
		l.failure("a")
	}
	if l.blocked("a") != 0 {
		t.Fatal("4 misses are free")
	}
	want := []time.Duration{time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 15 * time.Minute, 15 * time.Minute}
	for i, d := range want {
		l.failure("a")
		if got := l.blocked("a"); got != d {
			t.Fatalf("miss %d: locked %v, want %v", 5+i, got, d)
		}
	}
	for range 100 { // no overflow into a negative lock
		l.failure("a")
	}
	if l.blocked("a") != 15*time.Minute {
		t.Fatal(l.blocked("a"))
	}
	// many addresses: a global pause
	g := newLimiter()
	g.now = l.now
	for i := range 31 {
		g.failure(string(rune('a' + i)))
	}
	if g.blocked("fresh") != time.Minute {
		t.Fatal("global pause expected")
	}
}

func TestPublicPaths(t *testing.T) {
	_, h, _ := setup(t)
	for _, p := range []string{"/login", "/login.js", "/style.css"} {
		if w := req(h, "GET", p, "", nil); w.Code != 200 {
			t.Errorf("%s: %d", p, w.Code)
		}
	}
	if w := req(h, "GET", "/login.html", "", nil); w.Code != 303 {
		t.Errorf("/login.html is not public: %d", w.Code)
	}
}

// A new password in the config logs every device out; a restart with the
// same password doesn't.
func TestPasswordChangeEndsSessions(t *testing.T) {
	db, err := store.OpenSQLite(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	start := func(pass string) http.Handler {
		a, err := New(db, "kapa", pass)
		if err != nil {
			t.Fatal(err)
		}
		mux := http.NewServeMux()
		a.Register(mux)
		mux.HandleFunc("GET /api/box", func(w http.ResponseWriter, r *http.Request) {})
		return a.Require(mux)
	}
	h := start("old-pass")
	ck := login(h, "kapa", "old-pass").Result().Cookies()[0]
	if req(start("old-pass"), "GET", "/api/box", "", withCookie(ck)).Code != 200 {
		t.Fatal("restart with the same password must keep sessions")
	}
	if req(start("new-pass"), "GET", "/api/box", "", withCookie(ck)).Code != 401 {
		t.Fatal("new password must end old sessions")
	}
	var fp string
	db.QueryRow(`SELECT value FROM zrno_meta WHERE key = 'login_fingerprint'`).Scan(&fp)
	if strings.Contains(fp, "new-pass") || len(fp) != 64 {
		t.Fatalf("fingerprint %q", fp)
	}
}
