// Package auth is the zrno login: a login page and sessions in place of
// the browser's Basic auth popup.
//
// A session is a random 32-byte token in an HttpOnly cookie; the database
// keeps only its SHA-256, so a copy of the database can't be used to log
// in. Sessions survive restarts and expire after 30 days without use (at
// most 180 days in all); use is written back at most once an hour, to
// spare the SD card.
//
// Basic auth still works for scripts (curl -u), but the server never asks
// for it and ignores it from browsers (see fromBrowser), so they always get
// the login page. Wrong passwords, by form
// or Basic, lock that address out for a while (see limiter.go).
package auth

import (
	"context"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"log"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"pocketops/dashboard/store"
)

const (
	CookieName = "zrno_session"
	idle       = 30 * 24 * time.Hour  // expires after this long unused
	maxAge     = 180 * 24 * time.Hour // and this long after login, whatever
	touchEvery = time.Hour            // write "last used" at most this often

	fingerprintRounds = 100_000 // PBKDF2 rounds: ~2 s on a Pi Zero, once per start
)

// Append-only: never edit a step that has shipped.
var migrations = []store.Migration{{
	SQLite: `CREATE TABLE core_sessions (
		token_hash TEXT PRIMARY KEY,
		id         TEXT NOT NULL UNIQUE,
		username   TEXT NOT NULL,
		created    INTEGER NOT NULL,
		last_seen  INTEGER NOT NULL,
		expires    INTEGER NOT NULL,
		ip         TEXT NOT NULL DEFAULT '',
		agent      TEXT NOT NULL DEFAULT ''
	) STRICT`,
	Postgres: `CREATE TABLE core_sessions (
		token_hash TEXT PRIMARY KEY,
		id         TEXT NOT NULL UNIQUE,
		username   TEXT NOT NULL,
		created    BIGINT NOT NULL,
		last_seen  BIGINT NOT NULL,
		expires    BIGINT NOT NULL,
		ip         TEXT NOT NULL DEFAULT '',
		agent      TEXT NOT NULL DEFAULT ''
	)`,
}}

type Auth struct {
	db   *store.DB
	user string
	pass [32]byte // SHA-256 of the password: compared in constant time
	lim  *limiter
	now  func() time.Time
}

// Session is what a request is logged in as.
type Session struct {
	ID       string `json:"id"` // public id (not the token)
	User     string `json:"user"`
	Created  int64  `json:"created"`
	LastSeen int64  `json:"lastSeen"`
	IP       string `json:"ip"`
	Agent    string `json:"agent"`
	Basic    bool   `json:"basic,omitempty"` // logged in by Basic auth, no session
	hash     string
}

func New(db *store.DB, user, pass string) (*Auth, error) {
	if db == nil {
		return nil, errors.New("auth needs a database")
	}
	if err := db.Migrate("core", migrations); err != nil {
		return nil, err
	}
	a := &Auth{db: db, user: user, pass: sha256.Sum256([]byte(pass)), lim: newLimiter(), now: time.Now}
	if err := a.endSessionsIfPasswordChanged(pass); err != nil {
		return nil, err
	}
	a.cleanup()
	go func() {
		for range time.Tick(time.Hour) {
			a.cleanup()
		}
	}()
	return a, nil
}

// endSessionsIfPasswordChanged: a new password (or username) in the config
// logs every device out. Only a slow, salted fingerprint (PBKDF2, once per
// start) is stored, never the password: a copy of the database doesn't
// make guessing it fast.
func (a *Auth) endSessionsIfPasswordChanged(pass string) error {
	fp, err := pbkdf2.Key(sha256.New, pass, []byte("zrno-login:"+a.db.BoxID+":"+a.user), fingerprintRounds, 32)
	if err != nil {
		return err
	}
	now := hex.EncodeToString(fp)
	var was string
	err = a.db.QueryRow(`SELECT value FROM zrno_meta WHERE key = ?`, "login_fingerprint").Scan(&was)
	if err == nil && was == now {
		return nil
	}
	if err == nil { // changed: everyone logs in again
		res, err := a.db.Exec(`DELETE FROM core_sessions`)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		log.Printf("auth: login changed in config: ended %d session(s)", n)
		_, err = a.db.Exec(`UPDATE zrno_meta SET value = ? WHERE key = ?`, now, "login_fingerprint")
		return err
	}
	_, err = a.db.Exec(`INSERT INTO zrno_meta (key, value) VALUES (?, ?)`, "login_fingerprint", now)
	return err
}

func (a *Auth) check(user, pass string) bool {
	p := sha256.Sum256([]byte(pass))
	u := subtle.ConstantTimeCompare([]byte(user), []byte(a.user))
	return u&subtle.ConstantTimeCompare(p[:], a.pass[:]) == 1
}

func hashToken(t string) string {
	h := sha256.Sum256([]byte(t))
	return hex.EncodeToString(h[:])
}

// --- sessions -------------------------------------------------------------------

func (a *Auth) create(r *http.Request) (token string, s Session, err error) {
	b := make([]byte, 32)
	if _, err = rand.Read(b); err != nil {
		return
	}
	token = base64.RawURLEncoding.EncodeToString(b)
	now := a.now().Unix()
	s = Session{ID: store.NewID(), User: a.user, Created: now, LastSeen: now, IP: clientIP(r), Agent: agent(r), hash: hashToken(token)}
	_, err = a.db.Exec(`INSERT INTO core_sessions (token_hash, id, username, created, last_seen, expires, ip, agent)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, s.hash, s.ID, s.User, now, now, a.expiry(now, now), s.IP, s.Agent)
	return
}

func (a *Auth) expiry(created, lastSeen int64) int64 {
	return min(lastSeen+int64(idle.Seconds()), created+int64(maxAge.Seconds()))
}

// lookup finds the live session for a cookie token, refreshing its last use.
func (a *Auth) lookup(token string, r *http.Request) (Session, bool) {
	s := Session{hash: hashToken(token)}
	var expires int64
	err := a.db.QueryRow(`SELECT id, username, created, last_seen, expires, ip, agent FROM core_sessions WHERE token_hash = ?`, s.hash).
		Scan(&s.ID, &s.User, &s.Created, &s.LastSeen, &expires, &s.IP, &s.Agent)
	now := a.now().Unix()
	if err != nil || expires <= now || s.User != a.user { // user renamed in config: old sessions end
		return Session{}, false
	}
	if now-s.LastSeen >= int64(touchEvery.Seconds()) {
		s.LastSeen, s.IP = now, clientIP(r)
		_, _ = a.db.Exec(`UPDATE core_sessions SET last_seen = ?, expires = ?, ip = ? WHERE token_hash = ?`,
			now, a.expiry(s.Created, now), s.IP, s.hash)
	}
	return s, true
}

func (a *Auth) cleanup() {
	if _, err := a.db.Exec(`DELETE FROM core_sessions WHERE expires <= ?`, a.now().Unix()); err != nil {
		log.Printf("auth: cleanup: %v", err)
	}
}

func (a *Auth) sessions() ([]Session, error) {
	rows, err := a.db.Query(`SELECT id, username, created, last_seen, ip, agent FROM core_sessions
		WHERE expires > ? ORDER BY last_seen DESC`, a.now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	list := []Session{}
	for rows.Next() {
		var s Session
		if err := rows.Scan(&s.ID, &s.User, &s.Created, &s.LastSeen, &s.IP, &s.Agent); err != nil {
			return nil, err
		}
		list = append(list, s)
	}
	return list, rows.Err()
}

// --- middleware -------------------------------------------------------------------

type ctxKey struct{}

// Current is the session of a request that passed the middleware.
func Current(r *http.Request) (Session, bool) {
	s, ok := r.Context().Value(ctxKey{}).(Session)
	return s, ok
}

// public: what the login page needs before anyone is logged in.
func public(r *http.Request) bool {
	switch r.URL.Path {
	case "/login", "/login.js", "/style.css":
		return r.Method == http.MethodGet || r.Method == http.MethodHead
	case "/api/login":
		return r.Method == http.MethodPost
	}
	return false
}

// Require lets a request through when it has a live session cookie or
// correct Basic auth. Otherwise pages go to the login page and everything
// else gets 401, without WWW-Authenticate: no browser popup.
func (a *Auth) Require(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if public(r) {
			next.ServeHTTP(w, r)
			return
		}
		if c, err := r.Cookie(CookieName); err == nil {
			if s, ok := a.lookup(c.Value, r); ok {
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, s)))
				return
			}
		}
		if u, p, ok := r.BasicAuth(); ok && !fromBrowser(r) {
			ip := clientIP(r)
			if wait := a.lim.blocked(ip); wait > 0 {
				tooMany(w, wait)
				return
			}
			if a.check(u, p) {
				a.lim.success(ip)
				s := Session{User: u, IP: ip, Basic: true}
				next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), ctxKey{}, s)))
				return
			}
			a.lim.failure(ip)
			log.Printf("auth: wrong password (Basic) from %s", ip)
		}
		if r.Method == http.MethodGet && !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/m/") {
			http.Redirect(w, r, "/login", http.StatusSeeOther) // the #view stays in the browser
			return
		}
		http.Error(w, "login needed", http.StatusUnauthorized)
	})
}

// fromBrowser: browsers mark every request with Sec-Fetch-* headers; curl
// and scripts don't. Browsers that once used the old Basic auth popup keep
// sending those credentials on their own, which must not skip the login
// page, so Basic auth is for scripts only.
func fromBrowser(r *http.Request) bool {
	return r.Header.Get("Sec-Fetch-Mode") != "" || r.Header.Get("Sec-Fetch-Site") != ""
}

// --- API --------------------------------------------------------------------------

func (a *Auth) Register(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/login", a.handleLogin)
	mux.HandleFunc("POST /api/logout", a.handleLogout)
	mux.HandleFunc("GET /api/session", a.handleSession)
}

func (a *Auth) handleLogin(w http.ResponseWriter, r *http.Request) {
	var in struct{ User, Password string }
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&in); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	ip := clientIP(r)
	if wait := a.lim.blocked(ip); wait > 0 {
		tooMany(w, wait)
		return
	}
	if !a.check(strings.TrimSpace(in.User), in.Password) {
		a.lim.failure(ip)
		log.Printf("auth: wrong password for %q from %s", strings.TrimSpace(in.User), ip)
		time.Sleep(300 * time.Millisecond) // a little friction for guessing
		http.Error(w, "wrong username or password", http.StatusUnauthorized)
		return
	}
	a.lim.success(ip)
	token, s, err := a.create(r)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("auth: %s logged in from %s", s.User, ip)
	http.SetCookie(w, &http.Cookie{
		Name: CookieName, Value: token, Path: "/", MaxAge: int(idle.Seconds()),
		HttpOnly: true, SameSite: http.SameSiteLaxMode, Secure: r.TLS != nil,
	})
	writeJSON(w, s)
}

// handleLogout ends this session, or with ?others=1 every other one.
func (a *Auth) handleLogout(w http.ResponseWriter, r *http.Request) {
	s, _ := Current(r)
	if r.URL.Query().Get("others") == "1" {
		res, err := a.db.Exec(`DELETE FROM core_sessions WHERE token_hash <> ?`, s.hash)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)
			return
		}
		n, _ := res.RowsAffected()
		log.Printf("auth: %s logged out %d other session(s) from %s", s.User, n, clientIP(r))
		writeJSON(w, map[string]int64{"ended": n})
		return
	}
	if s.hash != "" {
		_, _ = a.db.Exec(`DELETE FROM core_sessions WHERE token_hash = ?`, s.hash)
		log.Printf("auth: %s logged out from %s", s.User, clientIP(r))
	}
	http.SetCookie(w, &http.Cookie{Name: CookieName, Value: "", Path: "/", MaxAge: -1, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}

// handleSession: who am I, and which other devices are logged in.
func (a *Auth) handleSession(w http.ResponseWriter, r *http.Request) {
	s, _ := Current(r)
	list, err := a.sessions()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, map[string]any{"current": s, "sessions": list})
}

// --- helpers ----------------------------------------------------------------------

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

func agent(r *http.Request) string {
	a := r.UserAgent()
	if len(a) > 200 {
		a = a[:200]
	}
	return a
}

func tooMany(w http.ResponseWriter, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(int(wait.Seconds())+1))
	http.Error(w, "too many wrong passwords: try again in "+wait.Round(time.Second).String(), http.StatusTooManyRequests)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}
