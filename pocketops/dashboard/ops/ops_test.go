package ops

import (
	"context"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
)

func TestDecodeThrottled(t *testing.T) {
	if got := decodeThrottled("0x0"); len(got) != 0 {
		t.Errorf("0x0: %v", got)
	}
	want := []string{"Under-voltage now", "Under-voltage since boot"}
	if got := decodeThrottled("0x10001"); !reflect.DeepEqual(got, want) {
		t.Errorf("0x10001: %v", got)
	}
	if decodeThrottled("junk") != nil {
		t.Error("junk must give nil")
	}
}

// Logs only read the watched units: never an arbitrary journalctl argument.
func TestLogsGuard(t *testing.T) {
	ctx := context.Background()
	if _, err := logs(ctx, "sshd.service; rm -rf /", "", ""); err == nil {
		t.Error("unit outside the watched list must be refused")
	}
	if _, err := logs(ctx, "", "debug", ""); err == nil {
		t.Error("unknown priority must be refused")
	}
}

// Right after start there are no samples yet: the UI needs [] to append to.
func TestHistoryEmptyIsArray(t *testing.T) {
	if h := NewCollector("lo", 4).History(); h == nil || len(h) != 0 {
		t.Fatalf("%#v", h)
	}
}

// The polkit rule must allow restarting exactly the units the dashboard
// offers: a unit missing there fails on the Pi, an extra one is a hole.
func TestPolkitRuleMatchesUnits(t *testing.T) {
	b, err := os.ReadFile("../../polkit/50-zrno.rules")
	if err != nil {
		t.Fatal(err)
	}
	rule := string(b)
	i, j := strings.Index(rule, "var units = ["), strings.Index(rule, "];")
	var inRule []string
	for _, f := range strings.Split(rule[i+len("var units = ["):j], ",") {
		inRule = append(inRule, strings.Trim(strings.TrimSpace(f), `"`))
	}
	sort.Strings(inRule)
	want := append([]string(nil), watchedUnits...)
	sort.Strings(want)
	if !reflect.DeepEqual(inRule, want) {
		t.Fatalf("polkit units %v\nwatched units %v", inRule, want)
	}
	if !restartable("ssh.service") || restartable("sshd.service; reboot") || restartable("systemd-logind.service") {
		t.Fatal("restartable must be exactly the watched units")
	}
}
