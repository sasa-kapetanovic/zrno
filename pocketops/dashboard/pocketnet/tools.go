package pocketnet

// PocketNet tools: ping, traceroute, DNS lookup and HTTP check, run from
// the Pi on request. Unlike the device scan these take a target, but only
// one: a single host or URL per run, one run at a time, with a hard cap on
// probes and time. No ranges, no sweeps.

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"time"
)

const toolTimeout = 2 * time.Minute

// ToolJob is the running (or last) tool run; the UI polls it.
type ToolJob struct {
	Tool     string       `json:"tool"` // ping | trace | dns | http | speed
	Target   string       `json:"target"`
	Addr     string       `json:"addr,omitempty"` // resolved IPv4 for ping / trace
	Running  bool         `json:"running"`
	Started  int64        `json:"started"`
	Finished int64        `json:"finished"`
	Error    string       `json:"error,omitempty"`
	Ping     *PingResult  `json:"ping,omitempty"`
	Trace    *TraceResult `json:"trace,omitempty"`
	DNS      *DNSResult   `json:"dns,omitempty"`
	HTTP     *HTTPResult  `json:"http,omitempty"`
	Speed    *SpeedResult `json:"speed,omitempty"`
}

type toolReq struct {
	Tool   string `json:"tool"`
	Target string `json:"target"`
	Count  int    `json:"count"`  // ping: 1–20
	Type   string `json:"type"`   // dns: ALL, A, AAAA, CNAME, MX, NS, TXT
	Server string `json:"server"` // dns: resolver IP, "" = system
}

type tools struct {
	mu     sync.Mutex
	job    ToolJob
	cancel context.CancelFunc
}

var hostRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

func (r *toolReq) validate() error {
	r.Target = strings.TrimSpace(r.Target)
	switch r.Tool {
	case "ping", "trace", "dns":
		if net.ParseIP(r.Target) == nil && !hostRe.MatchString(r.Target) {
			return errors.New("target must be a host name or IP address")
		}
	case "http":
		if r.Target == "" || len(r.Target) > 2048 {
			return errors.New("target must be a URL")
		}
	case "speed":
		r.Target = strings.TrimPrefix(speedBase, "https://") // fixed server: nothing to type
	default:
		return errors.New("unknown tool")
	}
	if r.Count <= 0 {
		r.Count = 5
	}
	r.Count = min(r.Count, 20)
	r.Type = strings.ToUpper(r.Type)
	if r.Type == "" {
		r.Type = "ALL"
	}
	if _, ok := dnsTypes[r.Type]; !ok && r.Type != "ALL" {
		return errors.New("unknown DNS record type")
	}
	r.Server = strings.TrimSpace(r.Server)
	if r.Tool != "dns" {
		r.Server = "" // the box is hidden for other tools: ignore whatever is left in it
	}
	if r.Server != "" && net.ParseIP(r.Server) == nil && !hostRe.MatchString(r.Server) {
		return errors.New("DNS server must be an IP address or a host name, e.g. 1.1.1.1 or dns.google")
	}
	return nil
}

func (m *Module) handleToolStart(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r) {
		return
	}
	var req toolReq
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil {
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	if err := req.validate(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	t := &m.tools
	t.mu.Lock()
	if t.job.Running {
		t.mu.Unlock()
		http.Error(w, "a tool is already running", http.StatusConflict)
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), toolTimeout)
	t.cancel = cancel
	t.job = ToolJob{Tool: req.Tool, Target: req.Target, Running: true, Started: time.Now().Unix()}
	t.mu.Unlock()
	go t.run(ctx, req)
	m.handleToolGet(w, r)
}

func (m *Module) handleToolStop(w http.ResponseWriter, r *http.Request) {
	if !writeAllowed(w, r) {
		return
	}
	m.tools.mu.Lock()
	if m.tools.cancel != nil {
		m.tools.cancel()
	}
	m.tools.mu.Unlock()
	m.handleToolGet(w, r)
}

func (m *Module) handleToolGet(w http.ResponseWriter, r *http.Request) {
	m.tools.mu.Lock()
	b, err := json.Marshal(m.tools.job) // results are only changed under mu
	m.tools.mu.Unlock()
	if err != nil {
		httpErr(w, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.Write(b)
}

// update changes the job under the lock.
func (t *tools) update(fn func(j *ToolJob)) {
	t.mu.Lock()
	fn(&t.job)
	t.mu.Unlock()
}

func (t *tools) run(ctx context.Context, req toolReq) {
	defer t.cancel()
	var err error
	switch req.Tool {
	case "ping":
		err = t.ping(ctx, req.Target, req.Count)
	case "trace":
		err = t.trace(ctx, req.Target)
	case "dns":
		err = t.dns(ctx, req.Target, req.Type, req.Server)
	case "http":
		err = t.http(ctx, req.Target)
	case "speed":
		err = t.speed(ctx)
	}
	if errors.Is(ctx.Err(), context.Canceled) {
		err = errors.New("stopped")
	} else if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		err = errors.New("took too long, stopped")
	} // otherwise a step's own timeout, e.g. "i/o timeout": keep that error
	t.update(func(j *ToolJob) {
		j.Running, j.Finished = false, time.Now().Unix()
		if err != nil {
			j.Error = err.Error()
		}
	})
}

// resolve4 turns a host into one IPv4 address (ping and trace are IPv4 only).
func (t *tools) resolve4(ctx context.Context, host string) (net.IP, error) {
	if ip := net.ParseIP(host); ip != nil {
		if ip.To4() == nil {
			return nil, errors.New("only IPv4 for now")
		}
		return ip.To4(), nil
	}
	rctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIP(rctx, "ip4", host)
	if err != nil || len(ips) == 0 {
		return nil, fmt.Errorf("can't resolve %s: %w", host, err)
	}
	t.update(func(j *ToolJob) { j.Addr = ips[0].String() })
	return ips[0].To4(), nil
}

func ms(d time.Duration) float64 { return math.Round(float64(d)/1e4) / 100 } // 2 decimals

func sleepCtx(ctx context.Context, d time.Duration) error {
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(d):
		return nil
	}
}

// --- ping -----------------------------------------------------------------------

type PingReply struct {
	Seq  int     `json:"seq"`
	From string  `json:"from,omitempty"`
	MS   float64 `json:"ms"` // -1 = no answer
	TTL  int     `json:"ttl,omitempty"`
	Note string  `json:"note,omitempty"` // "TTL exceeded", "host unreachable" …
}

type PingResult struct {
	Count    int         `json:"count"`
	Replies  []PingReply `json:"replies"`
	Sent     int         `json:"sent"`
	Received int         `json:"received"`
	Min      float64     `json:"min"`
	Avg      float64     `json:"avg"`
	Max      float64     `json:"max"`
}

func (t *tools) ping(ctx context.Context, host string, count int) error {
	t.update(func(j *ToolJob) { j.Ping = &PingResult{Count: count, Replies: []PingReply{}} })
	dst, err := t.resolve4(ctx, host)
	if err != nil {
		return err
	}
	s, err := openICMP()
	if err != nil {
		return err
	}
	defer s.Close()
	var sum float64
	for seq := 1; seq <= count; seq++ {
		t0 := time.Now()
		if err := s.send(dst, seq, 64); err != nil {
			return err
		}
		a, ok, err := s.wait(seq, 2*time.Second)
		if err != nil {
			return err
		}
		rep := PingReply{Seq: seq, MS: -1}
		if ok {
			rep.From = a.From.String()
			if a.Kind == "reply" {
				rep.MS, rep.TTL = ms(time.Since(t0)), a.TTL
			} else {
				rep.Note = answerNote(a)
			}
		}
		t.update(func(j *ToolJob) {
			p := j.Ping
			p.Sent++
			p.Replies = append(p.Replies, rep)
			if rep.MS >= 0 {
				p.Received++
				sum += rep.MS
				if p.Received == 1 || rep.MS < p.Min {
					p.Min = rep.MS
				}
				p.Max = max(p.Max, rep.MS)
				p.Avg = math.Round(sum/float64(p.Received)*100) / 100
			}
		})
		if seq < count {
			if err := sleepCtx(ctx, time.Second-time.Since(t0)); err != nil {
				return err
			}
		} else if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	return nil
}

func answerNote(a icmpAnswer) string {
	if a.Kind == "exceeded" {
		return "TTL exceeded"
	}
	switch a.Code {
	case 0:
		return "network unreachable"
	case 1:
		return "host unreachable"
	case 9, 10, 13:
		return "blocked by a filter"
	}
	return fmt.Sprintf("unreachable (code %d)", a.Code)
}

// --- traceroute -------------------------------------------------------------------

type Hop struct {
	TTL  int       `json:"ttl"`
	Addr string    `json:"addr,omitempty"` // "" = no answer
	Name string    `json:"name,omitempty"` // reverse DNS
	MS   []float64 `json:"ms"`             // per probe, -1 = no answer
	Note string    `json:"note,omitempty"`
}

type TraceResult struct {
	Hops    []Hop `json:"hops"`
	Reached bool  `json:"reached"`
}

const (
	maxHops       = 30
	probesPerHop  = 3
	probeTimeout  = time.Second
	maxSilentHops = 6 // stop after this many hops in a row without any answer
)

func (t *tools) trace(ctx context.Context, host string) error {
	t.update(func(j *ToolJob) { j.Trace = &TraceResult{Hops: []Hop{}} })
	dst, err := t.resolve4(ctx, host)
	if err != nil {
		return err
	}
	s, err := openICMP()
	if err != nil {
		return err
	}
	defer s.Close()
	var names sync.WaitGroup
	defer names.Wait()
	silent := 0
	for ttl := 1; ttl <= maxHops; ttl++ {
		hop := Hop{TTL: ttl, MS: []float64{}}
		t.update(func(j *ToolJob) { j.Trace.Hops = append(j.Trace.Hops, hop) })
		idx := ttl - 1
		done := false
		for p := 0; p < probesPerHop; p++ {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			seq := ttl*probesPerHop + p
			t0 := time.Now()
			if err := s.send(dst, seq, ttl); err != nil {
				return err
			}
			a, ok, err := s.wait(seq, probeTimeout)
			if err != nil {
				return err
			}
			rtt := -1.0
			if ok {
				rtt = ms(time.Since(t0))
			}
			t.update(func(j *ToolJob) {
				h := &j.Trace.Hops[idx]
				h.MS = append(h.MS, rtt)
				if ok && h.Addr == "" {
					h.Addr = a.From.String()
				}
				switch {
				case ok && a.Kind == "reply":
					j.Trace.Reached, done = true, true
				case ok && a.Kind == "unreachable":
					h.Note, done = answerNote(a), true
				}
			})
		}
		var addr string
		t.update(func(j *ToolJob) { addr = j.Trace.Hops[idx].Addr })
		if addr != "" {
			silent = 0
			names.Add(1)
			go func() { // names fill in while the next hops run
				defer names.Done()
				nctx, cancel := context.WithTimeout(ctx, 2*time.Second)
				defer cancel()
				if n, err := net.DefaultResolver.LookupAddr(nctx, addr); err == nil && len(n) > 0 {
					t.update(func(j *ToolJob) { j.Trace.Hops[idx].Name = strings.TrimSuffix(n[0], ".") })
				}
			}()
		} else if silent++; silent >= maxSilentHops {
			return fmt.Errorf("no answers from %d hops in a row, stopped", silent)
		}
		if done {
			return nil
		}
	}
	return nil
}

// --- DNS ----------------------------------------------------------------------------

type DNSAnswer struct {
	Type    string   `json:"type"`
	Records []string `json:"records"`
	MS      float64  `json:"ms"`
	Error   string   `json:"error,omitempty"`
}

type DNSResult struct {
	Server  string      `json:"server"` // what answered: "<resolver IP> (system)" or the chosen one
	Answers []DNSAnswer `json:"answers"`
}

var dnsTypes = map[string]func(ctx context.Context, r *net.Resolver, name string) ([]string, error){
	"A": func(ctx context.Context, r *net.Resolver, n string) ([]string, error) {
		return lookupIPs(ctx, r, "ip4", n)
	},
	"AAAA": func(ctx context.Context, r *net.Resolver, n string) ([]string, error) {
		return lookupIPs(ctx, r, "ip6", n)
	},
	"CNAME": lookupCNAME,
	"MX": func(ctx context.Context, r *net.Resolver, n string) ([]string, error) {
		mx, err := r.LookupMX(ctx, n)
		out := []string{}
		for _, x := range mx {
			if x.Host == "." { // "null MX", RFC 7505
				out = append(out, "none (domain accepts no mail)")
				continue
			}
			out = append(out, fmt.Sprintf("%d %s", x.Pref, strings.TrimSuffix(x.Host, ".")))
		}
		return out, err
	},
	"NS": func(ctx context.Context, r *net.Resolver, n string) ([]string, error) {
		ns, err := r.LookupNS(ctx, n)
		out := []string{}
		for _, x := range ns {
			out = append(out, strings.TrimSuffix(x.Host, "."))
		}
		return out, err
	},
	"TXT": func(ctx context.Context, r *net.Resolver, n string) ([]string, error) { return r.LookupTXT(ctx, n) },
}

var dnsOrder = []string{"A", "AAAA", "CNAME", "MX", "NS", "TXT"}

func lookupIPs(ctx context.Context, r *net.Resolver, network, n string) ([]string, error) {
	ips, err := r.LookupIP(ctx, network, n)
	out := []string{}
	for _, ip := range ips {
		out = append(out, ip.String())
	}
	return out, err
}

func lookupCNAME(ctx context.Context, r *net.Resolver, n string) ([]string, error) {
	c, err := r.LookupCNAME(ctx, n)
	if err != nil {
		return nil, err
	}
	c = strings.TrimSuffix(c, ".")
	if strings.EqualFold(c, strings.TrimSuffix(n, ".")) {
		return []string{}, nil // Go returns the name itself when there is no CNAME
	}
	return []string{c}, nil
}

func (t *tools) dns(ctx context.Context, target, typ, server string) error {
	r := net.DefaultResolver
	label := strings.Join(systemNameservers(), ", ") + " (system)"
	if server != "" {
		label = server
		if net.ParseIP(server) == nil { // a name: find its address with the Pi's own resolver first
			addrs, err := net.DefaultResolver.LookupHost(ctx, server)
			if err != nil || len(addrs) == 0 {
				return fmt.Errorf("DNS server %s: name not found", server)
			}
			server = addrs[0]
			label += " (" + server + ")"
		}
		var d net.Dialer
		r = &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return d.DialContext(ctx, network, net.JoinHostPort(server, "53"))
		}}
	}
	t.update(func(j *ToolJob) { j.DNS = &DNSResult{Server: label, Answers: []DNSAnswer{}} })

	type q struct {
		typ string
		fn  func(ctx context.Context) ([]string, error)
	}
	var qs []q
	if net.ParseIP(target) != nil { // an address: reverse lookup
		qs = append(qs, q{"PTR", func(ctx context.Context) ([]string, error) {
			names, err := r.LookupAddr(ctx, target)
			for i := range names {
				names[i] = strings.TrimSuffix(names[i], ".")
			}
			return names, err
		}})
	} else {
		for _, name := range dnsOrder {
			if typ == "ALL" || typ == name {
				f := dnsTypes[name]
				qs = append(qs, q{name, func(ctx context.Context) ([]string, error) { return f(ctx, r, target) }})
			}
		}
	}
	ans := make([]DNSAnswer, len(qs))
	var wg sync.WaitGroup
	for i, x := range qs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
			defer cancel()
			t0 := time.Now()
			recs, err := x.fn(qctx)
			a := DNSAnswer{Type: x.typ, Records: recs, MS: ms(time.Since(t0))}
			if a.Records == nil {
				a.Records = []string{}
			}
			if err != nil {
				a.Error = dnsErr(err)
			}
			ans[i] = a
		}()
	}
	wg.Wait()
	t.update(func(j *ToolJob) { j.DNS.Answers = ans })
	return ctx.Err()
}

func dnsErr(err error) string {
	var de *net.DNSError
	if errors.As(err, &de) {
		switch {
		case de.IsNotFound:
			return "no record"
		case de.IsTimeout:
			return "timeout"
		}
		return de.Err
	}
	return err.Error()
}

// systemNameservers reads /etc/resolv.conf, which Go's resolver uses too.
func systemNameservers() []string {
	f, err := os.Open("/etc/resolv.conf")
	if err != nil {
		return []string{"?"}
	}
	defer f.Close()
	var out []string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		if fs := strings.Fields(sc.Text()); len(fs) >= 2 && fs[0] == "nameserver" {
			out = append(out, fs[1])
		}
	}
	if len(out) == 0 {
		return []string{"?"}
	}
	return out
}

// --- HTTP check ---------------------------------------------------------------------

type HTTPHop struct {
	URL    string  `json:"url"`
	Status int     `json:"status"`
	MS     float64 `json:"ms"`
}

type HTTPTiming struct {
	DNS     float64 `json:"dns"`
	Connect float64 `json:"connect"`
	TLS     float64 `json:"tls"`
	Wait    float64 `json:"wait"` // request sent → first byte
	Total   float64 `json:"total"`

	connected, secured, sent bool // how far a failed request got
}

type TLSInfo struct {
	Version     string   `json:"version"`
	Cipher      string   `json:"cipher"`
	Subject     string   `json:"subject"`
	Issuer      string   `json:"issuer"`
	Names       []string `json:"names"`
	NotAfter    int64    `json:"notAfter"`
	DaysLeft    int      `json:"daysLeft"`
	Verified    bool     `json:"verified"`
	VerifyError string   `json:"verifyError,omitempty"`
	Old         bool     `json:"old,omitempty"` // answered only with old TLS versions or ciphers
}

type HTTPResult struct {
	URL         string     `json:"url"`
	Hops        []HTTPHop  `json:"hops"` // redirects, then the final answer
	Status      int        `json:"status"`
	Proto       string     `json:"proto"`
	Server      string     `json:"server"`
	ContentType string     `json:"contentType"`
	Bytes       int64      `json:"bytes"`
	Remote      string     `json:"remote"`
	Timing      HTTPTiming `json:"timing"` // of the final request
	TLS         *TLSInfo   `json:"tls,omitempty"`
	Note        string     `json:"note,omitempty"` // e.g. https failed, fell back to http
}

// httpWait limits one request, connect to last header (a var for tests).
var httpWait = 20 * time.Second

const (
	maxRedirects = 5
	maxBody      = 1 << 20 // read (and count) at most 1 MiB of the page
)

// normalizeURL makes an http(s) URL; a target without a scheme gets
// https, and http is tried when that fails (see http).
func normalizeURL(s string) (*url.URL, error) {
	if !strings.Contains(s, "://") {
		s = "https://" + s
	}
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, errors.New("target must be an http(s) URL")
	}
	return u, nil
}

func (t *tools) http(ctx context.Context, target string) error {
	u, err := normalizeURL(target)
	if err != nil {
		return err
	}
	guessed := !strings.Contains(target, "://")
	t.update(func(j *ToolJob) { j.HTTP = &HTTPResult{URL: u.String(), Hops: []HTTPHop{}} })
	for i := range maxRedirects + 1 {
		resp, tm, remote, ti, err := fetch(ctx, u)
		if err != nil && i == 0 && guessed && ctx.Err() == nil {
			// no scheme was typed and https didn't work: many devices only speak http
			herr := shortErr(err)
			hu := *u
			hu.Scheme = "http"
			if resp, tm, remote, ti, err = fetch(ctx, &hu); err == nil {
				u = &hu
				t.update(func(j *ToolJob) {
					j.HTTP.URL = u.String()
					j.HTTP.Note = "https failed (" + herr.Error() + "), used http"
				})
			}
		}
		if err != nil {
			t.update(func(j *ToolJob) { j.HTTP.Timing, j.HTTP.Remote = tm, remote })
			return failure(err, tm, u)
		}
		hop := HTTPHop{URL: u.String(), Status: resp.StatusCode, MS: tm.Total}
		loc, _ := resp.Location()
		if resp.StatusCode >= 300 && resp.StatusCode < 400 && loc != nil {
			resp.Body.Close()
			t.update(func(j *ToolJob) { j.HTTP.Hops = append(j.HTTP.Hops, hop) })
			u = loc
			continue
		}
		t0 := time.Now()
		n, _ := io.Copy(io.Discard, io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
		tm.Total = math.Round((tm.Total+ms(time.Since(t0)))*100) / 100
		t.update(func(j *ToolJob) {
			h := j.HTTP
			h.Hops = append(h.Hops, hop)
			h.Status, h.Proto, h.Remote, h.Timing, h.Bytes = resp.StatusCode, resp.Proto, remote, tm, n
			h.Server, h.ContentType = resp.Header.Get("Server"), resp.Header.Get("Content-Type")
			h.TLS = ti
		})
		return nil
	}
	return fmt.Errorf("more than %d redirects", maxRedirects)
}

// shortErr drops the `Get "https://…":` prefix; the URL is shown anyway.
func shortErr(err error) error {
	if ue := (*url.Error)(nil); errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// fetch does one GET without following redirects and times its phases.
// A certificate that doesn't verify is reported, not fatal: the request is
// repeated without verification so the page and the certificate can
// still be shown. A device that refuses the handshake gets one more try
// with old TLS versions and ciphers (old routers, printers, cameras).
func fetch(ctx context.Context, u *url.URL) (*http.Response, HTTPTiming, string, *TLSInfo, error) {
	resp, tm, remote, err := fetchOnce(ctx, u, &tls.Config{})
	var verr error
	old := false
	switch {
	case isCertErr(err):
		verr = err
		resp, tm, remote, err = fetchOnce(ctx, u, &tls.Config{InsecureSkipVerify: true})
	case isHandshakeRefused(err):
		old = true
		resp, tm, remote, err = fetchOnce(ctx, u, tlsProbe)
		if err == nil && resp.TLS != nil {
			verr = verifyPeer(resp.TLS, u.Hostname())
		}
	}
	if err != nil || resp.TLS == nil {
		return resp, tm, remote, nil, err
	}
	ti := tlsInfo(resp.TLS, verr)
	ti.Old = old
	return resp, tm, remote, ti, nil
}

// isHandshakeRefused: the server sent a TLS alert (handshake_failure,
// protocol_version, …), usually because it only knows old TLS.
func isHandshakeRefused(err error) bool {
	var oe *net.OpError // crypto/tls wraps alerts from the peer like this
	return errors.As(err, &oe) && oe.Op == "remote error"
}

// verifyPeer checks the certificate the way a normal client would, for
// connections that had to skip verification to get through.
func verifyPeer(cs *tls.ConnectionState, host string) error {
	if len(cs.PeerCertificates) == 0 {
		return errors.New("no certificate")
	}
	inter := x509.NewCertPool()
	for _, c := range cs.PeerCertificates[1:] {
		inter.AddCert(c)
	}
	_, err := cs.PeerCertificates[0].Verify(x509.VerifyOptions{DNSName: host, Intermediates: inter})
	return err
}

func isCertErr(err error) bool {
	var ve *tls.CertificateVerificationError
	var ue x509.UnknownAuthorityError
	var he x509.HostnameError
	var ie x509.CertificateInvalidError
	return errors.As(err, &ve) || errors.As(err, &ue) || errors.As(err, &he) || errors.As(err, &ie)
}

// failure says how far a failed request got, in place of Go's raw
// "context deadline exceeded (Client.Timeout exceeded while awaiting headers)".
func failure(err error, tm HTTPTiming, u *url.URL) error {
	err = shortErr(err)
	var ne net.Error
	if !errors.As(err, &ne) || !ne.Timeout() {
		if errors.Is(err, syscall.ECONNREFUSED) {
			return fmt.Errorf("connection refused: nothing listening on port %s", portOf(u))
		}
		return err
	}
	switch {
	case !tm.connected:
		return errors.New("no connection: nothing answered")
	case u.Scheme == "https" && !tm.secured:
		return errors.New("connected, but the TLS handshake never finished (maybe not TLS on this port)")
	case tm.sent:
		return fmt.Errorf("connected, request sent, but no answer within %v", httpWait)
	}
	return err
}

func portOf(u *url.URL) string {
	if p := u.Port(); p != "" {
		return p
	}
	if u.Scheme == "https" {
		return "443"
	}
	return "80"
}

func fetchOnce(ctx context.Context, u *url.URL, tc *tls.Config) (*http.Response, HTTPTiming, string, error) {
	// the trace hooks run on the transport's goroutines, which can still be
	// busy when Do gives up: guard what they write
	var mu sync.Mutex
	var tm HTTPTiming
	var remote string
	var dnsStart, connStart, tlsStart, wrote time.Time
	start := time.Now()
	set := func(f func()) { mu.Lock(); f(); mu.Unlock() }
	trace := &httptrace.ClientTrace{
		DNSStart:     func(httptrace.DNSStartInfo) { set(func() { dnsStart = time.Now() }) },
		DNSDone:      func(httptrace.DNSDoneInfo) { set(func() { tm.DNS = ms(time.Since(dnsStart)) }) },
		ConnectStart: func(_, _ string) { set(func() { connStart = time.Now() }) },
		ConnectDone: func(_, addr string, err error) {
			set(func() {
				tm.Connect = ms(time.Since(connStart))
				if err == nil {
					tm.connected, remote = true, addr
				}
			})
		},
		TLSHandshakeStart: func() { set(func() { tlsStart = time.Now() }) },
		TLSHandshakeDone: func(_ tls.ConnectionState, err error) {
			set(func() { tm.TLS, tm.secured = ms(time.Since(tlsStart)), err == nil })
		},
		WroteRequest: func(httptrace.WroteRequestInfo) { set(func() { wrote, tm.sent = time.Now(), true }) },
		GotFirstResponseByte: func() {
			set(func() {
				if !wrote.IsZero() {
					tm.Wait = ms(time.Since(wrote))
				}
			})
		},
	}
	tr := &http.Transport{
		Proxy:               nil,
		DisableKeepAlives:   true,
		TLSHandshakeTimeout: 10 * time.Second,
		TLSClientConfig:     tc,
	}
	defer tr.CloseIdleConnections()
	client := &http.Client{
		Transport:     tr,
		Timeout:       httpWait,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), http.MethodGet, u.String(), nil)
	if err != nil {
		return nil, tm, "", err
	}
	req.Header.Set("User-Agent", "zrno-pocketnet")
	resp, err := client.Do(req)
	mu.Lock()
	defer mu.Unlock()
	tm.Total = ms(time.Since(start))
	return resp, tm, remote, err
}

// certProblem says in a few words why a certificate isn't trusted.
func certProblem(err error) string {
	var ie x509.CertificateInvalidError
	var ue x509.UnknownAuthorityError
	var he x509.HostnameError
	switch {
	case errors.As(err, &ie) && ie.Reason == x509.Expired:
		return "expired or not yet valid"
	case errors.As(err, &ue):
		return "unknown issuer (self-signed?)"
	case errors.As(err, &he):
		return "issued for another name"
	}
	msg := err.Error()
	if i := strings.LastIndex(msg, "x509: "); i >= 0 {
		msg = msg[i+6:]
	}
	return msg
}

func tlsInfo(cs *tls.ConnectionState, verr error) *TLSInfo {
	ti := &TLSInfo{
		Version:  tls.VersionName(cs.Version),
		Cipher:   tls.CipherSuiteName(cs.CipherSuite),
		Verified: verr == nil,
		Names:    []string{},
	}
	if verr != nil {
		ti.VerifyError = certProblem(verr)
	}
	if len(cs.PeerCertificates) > 0 {
		c := cs.PeerCertificates[0]
		ti.Subject, ti.Issuer = c.Subject.CommonName, c.Issuer.CommonName
		if ti.Issuer == "" && len(c.Issuer.Organization) > 0 {
			ti.Issuer = c.Issuer.Organization[0]
		}
		ti.NotAfter = c.NotAfter.Unix()
		ti.DaysLeft = int(time.Until(c.NotAfter).Hours() / 24)
		ti.Names = append(ti.Names, c.DNSNames[:min(len(c.DNSNames), 10)]...)
	}
	return ti
}
