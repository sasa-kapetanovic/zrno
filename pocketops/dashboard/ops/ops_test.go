package ops

import (
	"context"
	"reflect"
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
