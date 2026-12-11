package pocketnet

// Banners: after a port answers, ask it once what is running there, as
// cheaply as possible. SSH and FTP greet first; HTTP(S) answers a HEAD
// request with a Server header (a Mac's AirPlay says "AirTunes/…", a
// router's UPnP says "miniupnpd/…"). One request per open port, a short
// deadline, and only on the network the Pi is on — same scope as the
// port check itself.

import (
	"bufio"
	"crypto/tls"
	"fmt"
	"net"
	"net/http"
	"strings"
	"time"
)

const bannerTimeout = 1500 * time.Millisecond

// grab returns the open port's short, printable banner, or "".
func grab(c net.Conn, host string, port int) string {
	_ = c.SetDeadline(time.Now().Add(bannerTimeout))
	switch port {
	case 21, 22:
		return greeting(c)
	case 80, 631, 5000, 8080, 8123:
		return httpServer(c, host)
	case 443, 8443:
		tc := tls.Client(c, tlsProbe)
		if tc.Handshake() != nil {
			return ""
		}
		return httpServer(tc, host)
	}
	return ""
}

// tlsProbe accepts whatever old TLS an embedded device speaks (printers,
// routers: TLS 1.0, RSA key exchange — off by default in Go). We only read
// one header and send nothing secret, so weak crypto costs nothing here.
var tlsProbe = &tls.Config{
	InsecureSkipVerify: true,
	MinVersion:         tls.VersionTLS10,
	CipherSuites:       allSuites(),
}

func allSuites() []uint16 {
	var ids []uint16
	for _, s := range append(tls.CipherSuites(), tls.InsecureCipherSuites()...) {
		ids = append(ids, s.ID)
	}
	return ids
}

// greeting reads the first line a server sends on its own:
// "SSH-2.0-OpenSSH_9.2p1 Debian-2", "220 (vsFTPd 3.0.3)".
func greeting(c net.Conn) string {
	line, _ := bufio.NewReaderSize(c, 256).ReadString('\n')
	line = strings.TrimPrefix(strings.TrimSpace(line), "SSH-2.0-")
	if len(line) > 3 && strings.HasPrefix(line, "220") {
		line = line[4:]
	}
	return clean(strings.Trim(line, "() "))
}

// httpServer sends one HEAD and returns the response's Server header.
func httpServer(c net.Conn, host string) string {
	if _, err := fmt.Fprintf(c, "HEAD / HTTP/1.0\r\nHost: %s\r\nUser-Agent: zrno\r\nConnection: close\r\n\r\n", host); err != nil {
		return ""
	}
	resp, err := http.ReadResponse(bufio.NewReaderSize(c, 4096), &http.Request{Method: http.MethodHead})
	if err != nil {
		return ""
	}
	return clean(resp.Header.Get("Server"))
}

// clean keeps printable ASCII and caps the length: banners come from
// other people's devices and end up in the page.
func clean(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= 0x20 && r < 0x7f {
			b.WriteRune(r)
		}
		if b.Len() >= 64 {
			break
		}
	}
	return strings.TrimSpace(b.String())
}

// products turns well-known banners into names people recognise.
// First match wins; matched case-insensitively against the banner.
var products = []struct{ match, name string }{
	{"airtunes", "AirPlay"},
	{"mikrotik", "MikroTik"},
	{"vsftpd", "vsftpd"},
	{"proftpd", "ProFTPD"},
	{"pure-ftpd", "Pure-FTPd"},
	{"filezilla", "FileZilla"},
	{"miniupnpd", "UPnP"},
	{"upnp", "UPnP"},
	{"cups", "CUPS printing"},
	{"hp http server", "HP printer"},
	{"werkzeug", "Flask dev server"},
	{"microsoft-httpapi", "Windows HTTP"},
	{"microsoft-iis", "IIS"},
	{"openssh", "OpenSSH"},
	{"dropbear", "Dropbear SSH"},
	{"goahead", "GoAhead (embedded)"},
	{"boa/", "Boa (embedded)"},
}

// product names a banner: a known one from the table, otherwise its first
// word without the version ("nginx/1.24.0" → "nginx"). FTP greetings are
// free text that often starts with the device's own name ("office-router
// FTP server ready"), so on port 21 only table names are used: a hostname
// must not show up as a product, least of all in privacy mode.
func product(port int, banner string) string {
	if banner == "" {
		return ""
	}
	low := strings.ToLower(banner)
	for _, p := range products {
		if strings.Contains(low, p.match) {
			return p.name
		}
	}
	if port == 21 {
		return ""
	}
	if i := strings.IndexAny(banner, "/ _("); i > 0 {
		return banner[:i]
	}
	return banner
}
