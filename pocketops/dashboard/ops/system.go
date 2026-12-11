package ops

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"pocketops/dashboard/box"
)

// run executes a command with a timeout and returns trimmed stdout.
func run(ctx context.Context, name string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Env = append(os.Environ(), "LC_ALL=C", "PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

// --- system -----------------------------------------------------------------

type SystemInfo struct {
	Hostname  string   `json:"hostname"`
	Model     string   `json:"model"`
	OS        string   `json:"os"`
	Kernel    string   `json:"kernel"`
	CPU       string   `json:"cpu"`
	CPUMHz    int      `json:"cpuMHz"`
	Throttled string   `json:"throttled"` // raw hex, "" if unknown
	Health    []string `json:"health"`    // human-readable throttling flags
}

func systemInfo(ctx context.Context) SystemInfo {
	s := SystemInfo{
		Model:  readStr("/proc/device-tree/model"),
		Kernel: readStr("/proc/sys/kernel/osrelease"),
		CPUMHz: int(readUint("/sys/devices/system/cpu/cpu0/cpufreq/scaling_cur_freq") / 1000),
	}
	s.Hostname = box.Hostname()
	for _, l := range strings.Split(readStr("/etc/os-release"), "\n") {
		if v, ok := strings.CutPrefix(l, "PRETTY_NAME="); ok {
			s.OS = strings.Trim(v, `"`)
		}
	}
	for _, l := range strings.Split(readStr("/proc/cpuinfo"), "\n") {
		if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
			s.CPU = strings.TrimSpace(v)
			break
		}
	}
	if out, err := run(ctx, "vcgencmd", "get_throttled"); err == nil {
		if hex, ok := strings.CutPrefix(out, "throttled="); ok {
			s.Throttled = hex
			s.Health = decodeThrottled(hex)
		}
	}
	return s
}

func decodeThrottled(hex string) []string {
	v, err := strconv.ParseUint(strings.TrimPrefix(hex, "0x"), 16, 32)
	if err != nil {
		return nil
	}
	flags := []struct {
		bit  uint
		text string
	}{
		{0, "Under-voltage now"}, {1, "CPU frequency capped now"},
		{2, "Throttled now"}, {3, "Soft temperature limit now"},
		{16, "Under-voltage since boot"}, {17, "Frequency capped since boot"},
		{18, "Throttled since boot"}, {19, "Soft temperature limit since boot"},
	}
	out := []string{}
	for _, f := range flags {
		if v&(1<<f.bit) != 0 {
			out = append(out, f.text)
		}
	}
	return out
}

// --- services -----------------------------------------------------------------

var watchedUnits = []string{
	"pocketops-dashboard.service", "pocketops-wifi.service",
	"NetworkManager.service", "ssh.service", "avahi-daemon.service",
	"bluetooth.service", "cron.service", "systemd-timesyncd.service",
}

type Service struct {
	Unit        string `json:"unit"`
	Description string `json:"description"`
	Active      string `json:"active"`
	Sub         string `json:"sub"`
	Since       string `json:"since"`
	MemoryBytes uint64 `json:"memoryBytes"`
	PID         int    `json:"pid"`
}

// --- logs ---------------------------------------------------------------------

var logPriorities = map[string]bool{"": true, "err": true, "warning": true, "info": true}

func logs(ctx context.Context, unit, prio, nStr string) ([]string, error) {
	n, err := strconv.Atoi(nStr)
	if err != nil || n <= 0 {
		n = 200
	}
	n = min(n, 1000)
	if !logPriorities[prio] {
		return nil, errors.New("invalid priority")
	}
	args := []string{"--no-pager", "-o", "short-iso", "-n", strconv.Itoa(n)}
	if unit != "" {
		ok := false
		for _, u := range watchedUnits {
			ok = ok || u == unit
		}
		if !ok {
			return nil, fmt.Errorf("unit %q not allowed", unit)
		}
		args = append(args, "-u", unit)
	}
	if prio != "" {
		args = append(args, "-p", prio)
	}
	out, err := run(ctx, "journalctl", args...)
	if err != nil && out == "" {
		return []string{"(journalctl failed: " + err.Error() + ")"}, nil
	}
	return strings.Split(out, "\n"), nil
}
