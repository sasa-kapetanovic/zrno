package pocketnet

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func runTool(t *testing.T, req toolReq) ToolJob {
	t.Helper()
	if err := req.validate(); err != nil {
		t.Fatal(err)
	}
	var tl tools
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	tl.cancel = cancel
	tl.job = ToolJob{Tool: req.Tool, Running: true}
	tl.run(ctx, req)
	return tl.job
}

func TestToolValidate(t *testing.T) {
	bad := []toolReq{
		{Tool: "ping", Target: "a b"},
		{Tool: "ping", Target: "-oProxyCommand=x"},
		{Tool: "ping", Target: ""},
		{Tool: "dns", Target: "example.com", Type: "AXFR"},
		{Tool: "dns", Target: "example.com", Server: "1.1.1.1:53"},
		{Tool: "rm", Target: "x"},
	}
	for _, r := range bad {
		if r.validate() == nil {
			t.Errorf("%+v must be rejected", r)
		}
	}
	r := toolReq{Tool: "ping", Target: " 10.0.0.1 ", Count: 500, Server: "left over"}
	if err := r.validate(); err != nil || r.Count != 20 || r.Target != "10.0.0.1" || r.Server != "" {
		t.Fatalf("%+v %v", r, err)
	}
	if d := (toolReq{Tool: "dns", Target: "example.com", Server: " dns.google "}); d.validate() != nil || d.Server != "dns.google" {
		t.Fatalf("DNS server by name: %+v", d)
	}
	if _, err := normalizeURL("ftp://x"); err == nil {
		t.Fatal("only http(s)")
	}
	if u, _ := normalizeURL("example.com/a"); u.String() != "https://example.com/a" {
		t.Fatalf("default scheme: %v", u)
	}
}

func TestToolDNS(t *testing.T) {
	j := runTool(t, toolReq{Tool: "dns", Target: "localhost", Type: "A"}) // from /etc/hosts
	if j.Error != "" || len(j.DNS.Answers) != 1 || j.DNS.Answers[0].Type != "A" {
		t.Fatalf("%+v", j.DNS)
	}
	if got := strings.Join(j.DNS.Answers[0].Records, ","); !strings.Contains(got, "127.0.0.1") {
		t.Fatalf("localhost A = %q", got)
	}
	if j.Running || j.Finished == 0 {
		t.Fatal("job must be finished")
	}
}

func TestToolHTTP(t *testing.T) {
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Server", "test/1")
		w.Write([]byte(strings.Repeat("x", 1000)))
	}))
	defer final.Close()
	mid := httptest.NewServer(http.RedirectHandler(final.URL+"/end", http.StatusFound))
	defer mid.Close()

	j := runTool(t, toolReq{Tool: "http", Target: mid.URL})
	h := j.HTTP
	if j.Error != "" || h.Status != 200 || len(h.Hops) != 2 || h.Hops[0].Status != 302 || h.Bytes != 1000 || h.Server != "test/1" {
		t.Fatalf("err=%q %+v", j.Error, h)
	}
	if h.TLS != nil {
		t.Fatal("plain http has no TLS")
	}

	self := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer self.Close()
	j = runTool(t, toolReq{Tool: "http", Target: self.URL})
	if j.Error != "" || j.HTTP.Status != 200 || j.HTTP.TLS == nil || j.HTTP.TLS.Verified || j.HTTP.TLS.VerifyError != "unknown issuer (self-signed?)" {
		t.Fatalf("self-signed must load but show as not verified: err=%q %+v", j.Error, j.HTTP.TLS)
	}

	// an old device: TLS 1.0 only, refuses Go's default handshake
	old := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	old.TLS = &tls.Config{MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS10,
		CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_128_CBC_SHA}}
	old.StartTLS()
	defer old.Close()
	j = runTool(t, toolReq{Tool: "http", Target: old.URL})
	if j.Error != "" || j.HTTP.Status != 200 || j.HTTP.TLS == nil || !j.HTTP.TLS.Old || j.HTTP.TLS.Verified {
		t.Fatalf("old TLS must load and be marked: err=%q %+v", j.Error, j.HTTP.TLS)
	}

	// no scheme typed, device only speaks http
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer plain.Close()
	j = runTool(t, toolReq{Tool: "http", Target: strings.TrimPrefix(plain.URL, "http://")})
	if j.Error != "" || j.HTTP.Status != 200 || !strings.HasPrefix(j.HTTP.URL, "http://") || j.HTTP.Note == "" {
		t.Fatalf("bare host must fall back to http: err=%q %+v", j.Error, j.HTTP)
	}
}

// needICMP skips where unprivileged ping sockets are off (many desktops);
// Raspberry Pi OS and Docker containers allow them.
func needICMP(t *testing.T) {
	s, err := openICMP()
	if err != nil {
		t.Skip(err)
	}
	s.Close()
}

func TestToolPing(t *testing.T) {
	needICMP(t)
	j := runTool(t, toolReq{Tool: "ping", Target: "127.0.0.1", Count: 3})
	p := j.Ping
	if j.Error != "" || p.Sent != 3 || p.Received != 3 || p.Replies[0].TTL != 64 || p.Max < p.Min {
		t.Fatalf("err=%q %+v", j.Error, p)
	}
}

func TestToolTrace(t *testing.T) {
	needICMP(t)
	j := runTool(t, toolReq{Tool: "trace", Target: "127.0.0.1"})
	tr := j.Trace
	if j.Error != "" || !tr.Reached || len(tr.Hops) != 1 || tr.Hops[0].Addr != "127.0.0.1" {
		t.Fatalf("err=%q %+v", j.Error, tr)
	}
}

// A port that accepts TLS but never answers the request (seen on a laptop)
// must say how far it got, not Go's raw timeout text.
func TestToolHTTPNoAnswer(t *testing.T) {
	defer func(d time.Duration) { httpWait = d }(httpWait)
	httpWait = 500 * time.Millisecond
	mute := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	}))
	mute.StartTLS()
	defer mute.Close()
	j := runTool(t, toolReq{Tool: "http", Target: mute.URL})
	h := j.HTTP
	if !strings.HasPrefix(j.Error, "connected, request sent, but no answer") || h.Timing.Connect <= 0 || h.Timing.TLS <= 0 || h.Remote == "" {
		t.Fatalf("err=%q %+v", j.Error, h)
	}

	ln, _ := net.Listen("tcp", "127.0.0.1:0") // closed again: nothing listens there
	addr := ln.Addr().String()
	ln.Close()
	j = runTool(t, toolReq{Tool: "http", Target: "http://" + addr})
	if !strings.HasPrefix(j.Error, "connection refused") {
		t.Fatalf("err=%q", j.Error)
	}
}
