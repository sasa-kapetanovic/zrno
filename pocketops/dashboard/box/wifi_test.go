package box

import (
	"strings"
	"testing"
)

func TestNewWiFiValidate(t *testing.T) {
	ok := []NewWiFi{
		{SSID: "Office", Password: "12345678", Priority: 20},
		{SSID: " Café ", Password: "", Priority: 0},     // open network, name trimmed
		{SSID: "x", Password: strings.Repeat("ab", 32)}, // raw 64-hex key
		{SSID: strings.Repeat("z", 32), Password: strings.Repeat("p", 63), Priority: 100},
	}
	for _, n := range ok {
		if err := n.Validate(); err != nil {
			t.Errorf("%+v: %v", n, err)
		}
	}
	bad := []NewWiFi{
		{SSID: "", Password: "12345678"},
		{SSID: strings.Repeat("z", 33), Password: "12345678"},
		{SSID: "a\nb", Password: "12345678"},
		{SSID: "pocketops-ap", Password: "12345678"},
		{SSID: "Office", Password: "short"},
		{SSID: "Office", Password: strings.Repeat("p", 64)}, // 64 but not hex
		{SSID: "Office", Password: "pässwörd123"},
		{SSID: "Office", Password: "12345678", Priority: 101},
		{SSID: "Office", Password: "12345678", Priority: -1},
	}
	for _, n := range bad {
		if err := n.Validate(); err == nil {
			t.Errorf("%+v must be refused", n)
		}
	}
	n := NewWiFi{SSID: "  Home  ", Password: "12345678"}
	n.Validate()
	if n.SSID != "Home" {
		t.Errorf("trimmed %q", n.SSID)
	}
}

func TestNewUUID(t *testing.T) {
	u := newUUID()
	if len(u) != 36 || u[14] != '4' || !strings.ContainsRune("89ab", rune(u[19])) || u == newUUID() {
		t.Fatalf("%s", u)
	}
}

// The Pi's own access point is refused before NetworkManager is asked.
func TestForgetRefusesOwnAP(t *testing.T) {
	if err := ForgetWiFi("wlan0", APConnection); err == nil || !strings.Contains(err.Error(), "access point") {
		t.Fatalf("%v", err)
	}
}
