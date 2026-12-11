// Package drop is the PocketDrop module: files between a phone and the Pi,
// over the Pi's Wi-Fi, with no internet needed (it works on the Pi's own
// access point too).
//
// Files live in one flat folder (dir) and the folder is the truth: no
// database. Uploads stream to a hidden temp file and are renamed into place
// when complete, so a broken upload never shows up as a half file. Limits:
// the folder stays under quota and the disk keeps reserve bytes free.
//
// Downloads are always attachments, sandboxed: an uploaded HTML file must
// never run inside the dashboard's origin. Only common raster images may be
// shown inline (thumbnails); those can't carry script.
package drop

import (
	"crypto/rand"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"
)

//go:embed web
var webFS embed.FS

const (
	tempPrefix = ".upload-"
	maxName    = 180 // bytes, well under the 255 most filesystems allow
	maxFiles   = 2000
)

type Module struct {
	dir     string
	quota   int64 // bytes the folder may hold
	reserve int64 // bytes the disk must keep free

	// space: claims (check + reserve) and finishing an upload (rename +
	// release) never interleave, so two uploads can't both take the last
	// free bytes; mu guards inflight for readers
	space    sync.Mutex
	mu       sync.Mutex
	inflight int64 // bytes promised to uploads still running
}

type File struct {
	Name  string `json:"name"`
	Size  int64  `json:"size"`
	MTime int64  `json:"mtime"` // unix seconds
	Image bool   `json:"image"` // can be shown inline (thumbnail)
}

type Listing struct {
	Files     []File `json:"files"`
	Used      int64  `json:"used"`
	Quota     int64  `json:"quota"`
	DiskFree  int64  `json:"diskFree"`
	Reserve   int64  `json:"reserve"`
	MaxUpload int64  `json:"maxUpload"` // largest file that fits right now
}

// New prepares dir (created if missing) and clears temp files left by
// uploads that were cut off by a restart.
func New(dir string, quota, reserve int64) (*Module, error) {
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, err
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), tempPrefix) {
			os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	return &Module{dir: dir, quota: quota, reserve: reserve}, nil
}

func (m *Module) ID() string    { return "drop" }
func (m *Module) Title() string { return "PocketDrop" }
func (m *Module) Assets() fs.FS { w, _ := fs.Sub(webFS, "web"); return w }

func (m *Module) Register(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/drop/files", m.handleList)
	mux.HandleFunc("GET /api/drop/files/{name}", m.handleGet)
	mux.HandleFunc("PUT /api/drop/files/{name}", m.handlePut)
	mux.HandleFunc("DELETE /api/drop/files/{name}", m.handleDelete)
}

// --- names --------------------------------------------------------------------

var errName = errors.New("bad file name")

// cleanName turns what a phone sends ("IMG 0001.HEIC", "../x", "a/b.txt")
// into a safe flat name: no path, no control characters, not hidden.
func cleanName(s string) (string, error) {
	s = strings.ReplaceAll(s, "\\", "/")
	s = s[strings.LastIndex(s, "/")+1:]
	s = strings.Map(func(r rune) rune {
		if r == utf8.RuneError || unicode.IsControl(r) {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(strings.TrimLeft(s, ". "))
	for len(s) > maxName { // cut on a rune boundary, keep the extension
		ext := filepath.Ext(s)
		if len(ext) > 20 {
			ext = ""
		}
		base := strings.TrimSuffix(s, ext)
		_, size := utf8.DecodeLastRuneInString(base)
		s = base[:len(base)-size] + ext
	}
	if s == "" {
		return "", errName
	}
	return s, nil
}

// free picks name, or "name (2).ext", "name (3).ext", … if taken.
func (m *Module) free(name string) string {
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		n := name
		if i > 1 {
			n = fmt.Sprintf("%s (%d)%s", base, i, ext)
		}
		if _, err := os.Lstat(filepath.Join(m.dir, n)); errors.Is(err, os.ErrNotExist) {
			return n
		}
	}
}

// path resolves a name from a URL to a file in the folder, or errName.
func (m *Module) path(raw string) (string, error) {
	name, err := cleanName(raw)
	if err != nil || name != raw {
		return "", errName // only names we gave out are valid
	}
	return filepath.Join(m.dir, name), nil
}

// --- listing and space ------------------------------------------------------------

func (m *Module) list() (Listing, error) {
	l := Listing{Files: []File{}, Quota: m.quota, Reserve: m.reserve}
	ents, err := os.ReadDir(m.dir)
	if err != nil {
		return l, err
	}
	for _, e := range ents {
		if !e.Type().IsRegular() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		l.Files = append(l.Files, File{Name: e.Name(), Size: info.Size(), MTime: info.ModTime().Unix(), Image: isImage(e.Name())})
		l.Used += info.Size()
	}
	sort.Slice(l.Files, func(i, j int) bool { return l.Files[i].MTime > l.Files[j].MTime })
	l.DiskFree = diskFree(m.dir)
	m.mu.Lock()
	busy := m.inflight
	m.mu.Unlock()
	l.MaxUpload = max(0, min(m.quota-l.Used-busy, l.DiskFree-m.reserve-busy))
	return l, nil
}

func diskFree(dir string) int64 {
	var st syscall.Statfs_t
	if syscall.Statfs(dir, &st) != nil {
		return 0
	}
	return int64(st.Bavail) * int64(st.Bsize)
}

// claim promises size bytes to an upload, if quota and disk allow.
func (m *Module) claim(size int64) error {
	m.space.Lock()
	defer m.space.Unlock()
	l, err := m.list()
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	switch {
	case len(l.Files) >= maxFiles:
		return fmt.Errorf("too many files (%d): delete some first", maxFiles)
	case l.Used+m.inflight+size > m.quota:
		return fmt.Errorf("PocketDrop is full: %s free of %s", human(max(0, m.quota-l.Used-m.inflight)), human(m.quota))
	case l.DiskFree-m.inflight-size < m.reserve:
		return fmt.Errorf("not enough space on the Pi's card (keeps %s free)", human(m.reserve))
	}
	m.inflight += size
	return nil
}

func (m *Module) release(size int64) {
	m.mu.Lock()
	m.inflight -= size
	m.mu.Unlock()
}

func human(b int64) string {
	switch {
	case b >= 1<<30:
		return fmt.Sprintf("%.1f GiB", float64(b)/(1<<30))
	case b >= 1<<20:
		return fmt.Sprintf("%.0f MiB", float64(b)/(1<<20))
	case b >= 1<<10:
		return fmt.Sprintf("%d KiB", b>>10)
	}
	return fmt.Sprintf("%d B", b)
}

// --- handlers ---------------------------------------------------------------------

func (m *Module) handleList(w http.ResponseWriter, r *http.Request) {
	l, err := m.list()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	writeJSON(w, l)
}

// handlePut stores the request body as a new file. The body is the file
// itself (no multipart), so it streams to disk and the phone's browser can
// show upload progress. Content-Length is required: it is checked against
// the limits before a byte is written.
func (m *Module) handlePut(w http.ResponseWriter, r *http.Request) {
	name, err := cleanName(r.PathValue("name"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	size := r.ContentLength
	if size < 0 {
		http.Error(w, "size unknown (Content-Length needed)", http.StatusLengthRequired)
		return
	}
	if err := m.claim(size); err != nil {
		http.Error(w, err.Error(), http.StatusInsufficientStorage)
		return
	}
	done := false // released when the file is moved in
	defer func() {
		if !done {
			m.release(size)
		}
	}()

	tmp, err := m.tempFile()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	n, err := io.Copy(&uncached{f: tmp}, io.LimitReader(r.Body, size))
	if err == nil { // the tail: flush and drop what is left
		err = tmp.Sync()
		(&uncached{f: tmp}).forget(n)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil && n != size {
		err = fmt.Errorf("upload cut off after %s of %s", human(n), human(size))
	}
	if err != nil {
		os.Remove(tmp.Name())
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m.space.Lock() // pick the final name, move in and release in one step
	final := m.free(name)
	err = os.Rename(tmp.Name(), filepath.Join(m.dir, final))
	m.release(size)
	done = true
	m.space.Unlock()
	if err != nil {
		os.Remove(tmp.Name())
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	log.Printf("drop: stored %q (%s)", final, human(size))
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusCreated)
	f := File{Name: final, Size: size, Image: isImage(final)}
	if info, err := os.Stat(filepath.Join(m.dir, final)); err == nil {
		f.MTime = info.ModTime().Unix()
	}
	_ = json.NewEncoder(w).Encode(f)
}

func (m *Module) tempFile() (*os.File, error) {
	b := make([]byte, 8)
	rand.Read(b)
	return os.OpenFile(filepath.Join(m.dir, tempPrefix+hex.EncodeToString(b)), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o640)
}

func (m *Module) handleGet(w http.ResponseWriter, r *http.Request) {
	p, err := m.path(r.PathValue("name"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.NotFound(w, r)
		return
	}
	name := filepath.Base(p)
	h := w.Header()
	h.Set("Content-Security-Policy", "sandbox; default-src 'none'")
	h.Set("Cache-Control", "private, no-cache")
	if r.URL.Query().Get("inline") == "1" && isImage(name) {
		h.Set("Content-Type", imageTypes[strings.ToLower(filepath.Ext(name))])
		h.Set("Content-Disposition", "inline")
	} else {
		h.Set("Content-Type", "application/octet-stream")
		h.Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": name}))
	}
	rs := &uncached{f: f}
	http.ServeContent(w, r, "", info.ModTime(), rs) // ranges, so big downloads can resume
	rs.forget(rs.pos)
}

func (m *Module) handleDelete(w http.ResponseWriter, r *http.Request) {
	p, err := m.path(r.PathValue("name"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := os.Remove(p); err != nil {
		http.NotFound(w, r)
		return
	}
	log.Printf("drop: deleted %q", filepath.Base(p))
	w.WriteHeader(http.StatusNoContent)
}

// uncached passes file data through without keeping it in the page cache.
// The service's memory cap (MemoryMax) counts cached file pages too: a
// 200 MB transfer otherwise fills the cap with cache, and the kernel
// reclaims thousands of times, also evicting the dashboard's own pages.
// Every chunk it writes is flushed to the card and dropped; every chunk
// it has read is dropped.
type uncached struct {
	f        *os.File
	pos      int64 // read/write offset
	forgotAt int64 // everything before this is already dropped
}

const chunk = 8 << 20

func (u *uncached) Write(p []byte) (int, error) {
	n, err := u.f.Write(p)
	u.pos += int64(n)
	if u.pos-u.forgotAt >= chunk {
		fd := int(u.f.Fd())
		_ = unix.SyncFileRange(fd, u.forgotAt, u.pos-u.forgotAt,
			unix.SYNC_FILE_RANGE_WAIT_BEFORE|unix.SYNC_FILE_RANGE_WRITE|unix.SYNC_FILE_RANGE_WAIT_AFTER)
		u.forget(u.pos)
	}
	return n, err
}

func (u *uncached) Read(p []byte) (int, error) {
	n, err := u.f.Read(p)
	u.pos += int64(n)
	if u.pos-u.forgotAt >= chunk {
		u.forget(u.pos)
	}
	return n, err
}

func (u *uncached) Seek(off int64, whence int) (int64, error) {
	pos, err := u.f.Seek(off, whence)
	if err == nil {
		u.pos = pos
	}
	return pos, err
}

// forget drops cached pages of the file before end.
func (u *uncached) forget(end int64) {
	if end > 0 {
		_ = unix.Fadvise(int(u.f.Fd()), 0, end, unix.FADV_DONTNEED)
	}
	u.forgotAt = max(u.forgotAt, end)
}

// raster images only: they can't carry script, unlike SVG or HTML
var imageTypes = map[string]string{
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".png": "image/png",
	".gif": "image/gif", ".webp": "image/webp",
}

func isImage(name string) bool { return imageTypes[strings.ToLower(filepath.Ext(name))] != "" }

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(v)
}

// Bytes parses a size setting in MiB ("5120"), for the env config.
func Bytes(mib string, def int64) int64 {
	if v, err := strconv.ParseInt(strings.TrimSpace(mib), 10, 64); err == nil && v > 0 {
		return v << 20
	}
	return def
}
