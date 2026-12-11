package pocketnet

import (
	"crypto/tls"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func dial(t *testing.T, addr string) net.Conn {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func TestGrabHTTP(t *testing.T) {
	h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodHead {
			t.Errorf("want HEAD, got %s", r.Method)
		}
		w.Header().Set("Server", "AirTunes/1005.13.5")
		w.WriteHeader(http.StatusForbidden)
	})
	srv := httptest.NewServer(h)
	defer srv.Close()
	host := strings.TrimPrefix(srv.URL, "http://")
	if got := grab(dial(t, host), "127.0.0.1", 5000); got != "AirTunes/1005.13.5" {
		t.Fatalf("http banner %q", got)
	}

	tlsSrv := httptest.NewUnstartedServer(h) // self-signed, old TLS: like a printer's admin page
	tlsSrv.TLS = &tls.Config{
		MinVersion:   tls.VersionTLS10,
		MaxVersion:   tls.VersionTLS10,
		CipherSuites: []uint16{tls.TLS_RSA_WITH_AES_128_CBC_SHA}, // RSA key exchange, off by default in Go
	}
	tlsSrv.StartTLS()
	defer tlsSrv.Close()
	host = strings.TrimPrefix(tlsSrv.URL, "https://")
	if got := grab(dial(t, host), "127.0.0.1", 443); got != "AirTunes/1005.13.5" {
		t.Fatalf("https banner %q", got)
	}
}

func TestGrabGreeting(t *testing.T) {
	for _, tc := range []struct{ hello, want string }{
		{"SSH-2.0-OpenSSH_9.2p1 Debian-2+deb12u3\r\n", "OpenSSH_9.2p1 Debian-2+deb12u3"},
		{"220 (vsFTPd 3.0.3)\r\n", "vsFTPd 3.0.3"},
		{"SSH-2.0-dropbear\x1b[31m\x00\r\n", "dropbear[31m"}, // control bytes stripped
	} {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			c, err := ln.Accept()
			if err == nil {
				c.Write([]byte(tc.hello))
				c.Close()
			}
		}()
		if got := grab(dial(t, ln.Addr().String()), "127.0.0.1", 22); got != tc.want {
			t.Errorf("greeting %q: got %q, want %q", tc.hello, got, tc.want)
		}
		ln.Close()
	}
}

func TestGrabSilent(t *testing.T) {
	// a port that accepts and says nothing must give up at the deadline
	ln, _ := net.Listen("tcp", "127.0.0.1:0")
	defer ln.Close()
	go func() {
		c, err := ln.Accept()
		if err == nil {
			defer c.Close()
			buf := make([]byte, 1)
			c.Read(buf) // hold until the client closes
		}
	}()
	if got := grab(dial(t, ln.Addr().String()), "127.0.0.1", 22); got != "" {
		t.Fatalf("silent port gave %q", got)
	}
}

func TestProduct(t *testing.T) {
	if got := product(21, "office-gw FTP server (MikroTik 6.49.10) ready"); got != "MikroTik" {
		t.Errorf("mikrotik ftp: %q", got)
	}
	if got := product(21, "office-gw FTP server ready"); got != "" {
		t.Errorf("unknown ftp greeting must not name a product (hostname leak): %q", got)
	}
	for banner, want := range map[string]string{
		"AirTunes/1005.13.5":             "AirPlay",
		"Linux/5.4 UPnP/1.0 miniupnpd/2": "UPnP",
		"OpenSSH_9.2p1 Debian-2":         "OpenSSH",
		"nginx/1.24.0":                   "nginx",
		"Werkzeug/3.0.1 Python/3.12.1":   "Flask dev server",
		"CUPS/2.4 IPP/2.1":               "CUPS printing",
		"lighttpd":                       "lighttpd",
		"":                               "",
	} {
		if got := product(80, banner); got != want {
			t.Errorf("product(%q) = %q, want %q", banner, got, want)
		}
	}
	if got := clean(strings.Repeat("x", 200)); len(got) != 64 {
		t.Fatalf("clean must cap at 64, got %d", len(got))
	}
}
