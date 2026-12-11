package drop

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTest(t *testing.T, quota int64) (*Module, http.Handler) {
	t.Helper()
	m, err := New(t.TempDir(), quota, 0)
	if err != nil {
		t.Fatal(err)
	}
	mux := http.NewServeMux()
	m.Register(mux)
	return m, mux
}

func do(h http.Handler, method, name, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, "/api/drop/files/"+url.PathEscape(name), strings.NewReader(body))
	if method == "GET" || method == "DELETE" {
		r.ContentLength = 0
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}

func list(t *testing.T, h http.Handler) Listing {
	t.Helper()
	w := httptest.NewRecorder()
	h.ServeHTTP(w, httptest.NewRequest("GET", "/api/drop/files", nil))
	var l Listing
	if err := json.Unmarshal(w.Body.Bytes(), &l); err != nil {
		t.Fatal(err)
	}
	return l
}

func TestCleanName(t *testing.T) {
	for in, want := range map[string]string{
		"IMG 0001.HEIC":       "IMG 0001.HEIC",
		"../../etc/hosts":     "hosts",
		`C:\Users\me\a b.pdf`: "a b.pdf",
		".bashrc":             "bashrc",
		"..":                  "",
		"a\x00b\nc.txt":       "abc.txt",
		"  spaced.txt  ":      "spaced.txt",
		"čćžšđ.txt":           "čćžšđ.txt",
	} {
		got, err := cleanName(in)
		if got != want || (want == "") != (err != nil) {
			t.Errorf("cleanName(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	long, _ := cleanName(strings.Repeat("ž", 200) + ".jpg")
	if len(long) > maxName || !strings.HasSuffix(long, ".jpg") || !strings.HasPrefix(long, "ž") {
		t.Errorf("long name: %d bytes %q", len(long), long[len(long)-8:])
	}
}

func TestUploadListDownloadDelete(t *testing.T) {
	m, h := newTest(t, 1<<20)
	if w := do(h, "PUT", "notes.txt", "hello"); w.Code != 201 || w.Header().Get("Content-Type") != "application/json" {
		t.Fatalf("put: %d %s", w.Code, w.Body)
	}
	// same name again: kept apart, not overwritten
	w := do(h, "PUT", "notes.txt", "second")
	var f File
	json.Unmarshal(w.Body.Bytes(), &f)
	if w.Code != 201 || f.Name != "notes (2).txt" || f.MTime == 0 {
		t.Fatalf("second put: %d %+v", w.Code, f)
	}
	l := list(t, h)
	if len(l.Files) != 2 || l.Used != 11 || l.MaxUpload != 1<<20-11 {
		t.Fatalf("list: %+v", l)
	}

	w = do(h, "GET", "notes.txt", "")
	if w.Code != 200 || w.Body.String() != "hello" ||
		!strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") ||
		w.Header().Get("Content-Type") != "application/octet-stream" ||
		!strings.Contains(w.Header().Get("Content-Security-Policy"), "sandbox") {
		t.Fatalf("get: %d %v", w.Code, w.Header())
	}
	if w := do(h, "DELETE", "notes.txt", ""); w.Code != 204 {
		t.Fatalf("delete: %d", w.Code)
	}
	if w := do(h, "GET", "notes.txt", ""); w.Code != 404 {
		t.Fatalf("deleted file still there: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(m.dir, "notes (2).txt")); err != nil {
		t.Fatal(err)
	}
}

// Uploaded HTML must never render in the dashboard's origin; only raster
// images may be shown inline.
func TestInlineOnlyForImages(t *testing.T) {
	_, h := newTest(t, 1<<20)
	do(h, "PUT", "x.html", "<script>alert(1)</script>")
	do(h, "PUT", "p.png", "\x89PNG")
	r := httptest.NewRequest("GET", "/api/drop/files/x.html?inline=1", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("html inline: %v", w.Header())
	}
	r = httptest.NewRequest("GET", "/api/drop/files/p.png?inline=1", nil)
	w = httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Header().Get("Content-Disposition") != "inline" || w.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("png inline: %v", w.Header())
	}
}

func TestLimits(t *testing.T) {
	m, h := newTest(t, 10)
	if w := do(h, "PUT", "big.bin", "12345678901"); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("over quota: %d", w.Code)
	}
	if w := do(h, "PUT", "fits.bin", "1234567890"); w.Code != 201 {
		t.Fatalf("exactly quota: %d %s", w.Code, w.Body)
	}
	if w := do(h, "PUT", "one.bin", "1"); w.Code != http.StatusInsufficientStorage {
		t.Fatalf("full: %d", w.Code)
	}
	m.reserve = 1 << 62 // the card must keep more free than it has
	m.quota = 1 << 40
	if w := do(h, "PUT", "one.bin", "1"); w.Code != http.StatusInsufficientStorage || !strings.Contains(w.Body.String(), "card") {
		t.Fatalf("reserve: %d %s", w.Code, w.Body)
	}
	if m.inflight != 0 {
		t.Fatalf("inflight leaked: %d", m.inflight)
	}
}

// An upload cut off halfway leaves nothing behind: no file, no temp file.
func TestCutOffUpload(t *testing.T) {
	m, h := newTest(t, 1<<20)
	r := httptest.NewRequest("PUT", "/api/drop/files/half.bin", io.LimitReader(strings.NewReader("0123456789"), 4))
	r.ContentLength = 10
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 400 {
		t.Fatalf("cut off: %d", w.Code)
	}
	ents, _ := os.ReadDir(m.dir)
	if len(ents) != 0 || m.inflight != 0 {
		t.Fatalf("left behind: %v inflight %d", ents, m.inflight)
	}
}

func TestBadNames(t *testing.T) {
	m, h := newTest(t, 1<<20)
	os.WriteFile(filepath.Join(filepath.Dir(m.dir), "secret"), []byte("x"), 0o600)
	// 404, or for a bare ".." the router's own redirect to a cleaned path
	refused := func(code int) bool { return code == 404 || code == 400 || code == http.StatusTemporaryRedirect }
	for _, n := range []string{"../secret", ".hidden", "..", "a/b"} {
		if w := do(h, "GET", n, ""); !refused(w.Code) {
			t.Errorf("GET %q: %d", n, w.Code)
		}
		if w := do(h, "DELETE", n, ""); !refused(w.Code) {
			t.Errorf("DELETE %q: %d", n, w.Code)
		}
	}
	if w := do(h, "PUT", "..", "x"); !refused(w.Code) {
		t.Errorf("PUT ..: %d", w.Code)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(m.dir), "secret")); err != nil {
		t.Fatal("file outside the folder was touched")
	}
	if l := list(t, h); len(l.Files) != 0 {
		t.Fatalf("%+v", l.Files)
	}
}

func TestTempFilesClearedOnStart(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, tempPrefix+"abc"), []byte("half"), 0o600)
	os.WriteFile(filepath.Join(dir, "kept.txt"), []byte("x"), 0o600)
	if _, err := New(dir, 1<<20, 0); err != nil {
		t.Fatal(err)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 || ents[0].Name() != "kept.txt" {
		t.Fatalf("%v", ents)
	}
}
