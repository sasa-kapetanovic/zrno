package pocketnet

import (
	"net"
	"testing"
)

func TestHosts(t *testing.T) {
	_, n, _ := net.ParseCIDR("10.42.0.0/24")
	hs := hosts(n, net.ParseIP("10.42.0.1").To4())
	if len(hs) != 253 {
		t.Fatalf("got %d hosts, want 253 (254 minus self)", len(hs))
	}
	if hs[0].String() != "10.42.0.2" || hs[len(hs)-1].String() != "10.42.0.254" {
		t.Fatalf("range %s..%s", hs[0], hs[len(hs)-1])
	}
	_, n32, _ := net.ParseCIDR("10.0.0.5/32")
	if len(hosts(n32, nil)) != 0 {
		t.Fatal("/32 must have no hosts")
	}
}

func TestParseNdMsg(t *testing.T) {
	b := make([]byte, 12)
	nativeEndian.PutUint32(b[4:8], 3)             // ifindex
	nativeEndian.PutUint16(b[8:10], nudReachable) // state
	attr := func(typ uint16, val []byte) []byte {
		a := make([]byte, 4, (4+len(val)+3)&^3)
		nativeEndian.PutUint16(a[0:2], uint16(4+len(val)))
		nativeEndian.PutUint16(a[2:4], typ)
		a = append(a, val...)
		for len(a)%4 != 0 {
			a = append(a, 0)
		}
		return a
	}
	b = append(b, attr(1, []byte{10, 42, 0, 7})...)
	b = append(b, attr(2, []byte{0xb8, 0x27, 0xeb, 1, 2, 3})...)
	n, idx, ok := parseNdMsg(b)
	if !ok || idx != 3 || n.IP.String() != "10.42.0.7" || n.MAC.String() != "b8:27:eb:01:02:03" || !n.online() {
		t.Fatalf("got %+v idx=%d ok=%v", n, idx, ok)
	}
}

func TestVendors(t *testing.T) {
	pi, _ := net.ParseMAC("b8:27:eb:00:00:01")
	rnd, _ := net.ParseMAC("da:a1:19:00:00:01")
	v := vendors([]net.HardwareAddr{pi, rnd})
	if v[ouiKey(pi)] != "Raspberry Pi Foundation" {
		t.Fatalf("pi vendor = %q", v[ouiKey(pi)])
	}
	if !randomMAC(rnd) || randomMAC(pi) {
		t.Fatal("randomMAC")
	}
	if _, ok := v[ouiKey(rnd)]; ok {
		t.Fatal("random MAC must not get a vendor")
	}
}
