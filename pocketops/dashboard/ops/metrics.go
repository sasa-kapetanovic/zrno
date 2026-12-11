package ops

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// Sample is one point of live metrics, taken every collector tick.
type Sample struct {
	T         int64   `json:"t"` // unix ms
	CPU       float64 `json:"cpu"`
	Load1     float64 `json:"load1"`
	Load5     float64 `json:"load5"`
	Load15    float64 `json:"load15"`
	MemTotal  uint64  `json:"memTotal"`
	MemAvail  uint64  `json:"memAvail"`
	ZramData  uint64  `json:"zramData"`
	ZramSize  uint64  `json:"zramSize"`
	TempC     float64 `json:"tempC"`
	RxBps     float64 `json:"rxBps"`
	TxBps     float64 `json:"txBps"`
	RxTotal   uint64  `json:"rxTotal"`
	TxTotal   uint64  `json:"txTotal"`
	DiskUsed  uint64  `json:"diskUsed"`
	DiskTotal uint64  `json:"diskTotal"`
	Uptime    float64 `json:"uptime"`
}

type Collector struct {
	iface string
	mu    sync.RWMutex
	ring  []Sample
	next  int
	full  bool
	subs  map[chan Sample]struct{}
}

func NewCollector(iface string, size int) *Collector {
	return &Collector{iface: iface, ring: make([]Sample, size), subs: map[chan Sample]struct{}{}}
}

func (c *Collector) Run(interval time.Duration) {
	var pIdle, pTotal, pRx, pTx uint64
	var pT time.Time
	tick := time.NewTicker(interval)
	defer tick.Stop()
	for {
		now := time.Now()
		idle, total := cpuTimes()
		rx := readUint(fmt.Sprintf("/sys/class/net/%s/statistics/rx_bytes", c.iface))
		tx := readUint(fmt.Sprintf("/sys/class/net/%s/statistics/tx_bytes", c.iface))

		if !pT.IsZero() {
			s := Sample{T: now.UnixMilli(), RxTotal: rx, TxTotal: tx}
			if total > pTotal {
				s.CPU = round1(100 * (1 - float64(idle-pIdle)/float64(total-pTotal)))
			}
			dt := now.Sub(pT).Seconds()
			if rx >= pRx && tx >= pTx && dt > 0 {
				s.RxBps = float64(rx-pRx) / dt
				s.TxBps = float64(tx-pTx) / dt
			}
			s.Load1, s.Load5, s.Load15 = loadAvg()
			mem := meminfo()
			s.MemTotal, s.MemAvail = mem["MemTotal"]*1024, mem["MemAvailable"]*1024
			s.ZramData = firstField("/sys/block/zram0/mm_stat")
			s.ZramSize = readUint("/sys/block/zram0/disksize")
			s.TempC = round1(float64(readUint("/sys/class/thermal/thermal_zone0/temp")) / 1000)
			var st syscall.Statfs_t
			if syscall.Statfs("/", &st) == nil {
				bs := uint64(st.Bsize)
				s.DiskTotal = st.Blocks * bs
				s.DiskUsed = (st.Blocks - st.Bfree) * bs
			}
			if f, err := strconv.ParseFloat(strings.Fields(readStr("/proc/uptime") + " 0")[0], 64); err == nil {
				s.Uptime = f
			}
			c.publish(s)
		}
		pIdle, pTotal, pRx, pTx, pT = idle, total, rx, tx, now
		<-tick.C
	}
}

func (c *Collector) publish(s Sample) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.ring[c.next] = s
	c.next = (c.next + 1) % len(c.ring)
	if c.next == 0 {
		c.full = true
	}
	for ch := range c.subs {
		select {
		case ch <- s:
		default: // slow client: drop the sample rather than block
		}
	}
}

// History returns samples oldest first.
func (c *Collector) History() []Sample {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if !c.full {
		return append([]Sample{}, c.ring[:c.next]...) // [] not null before the first sample
	}
	return append(append([]Sample(nil), c.ring[c.next:]...), c.ring[:c.next]...)
}

// ServeSSE streams every new sample as a Server-Sent Event.
func (c *Collector) ServeSSE(w http.ResponseWriter, r *http.Request) {
	fl, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("X-Accel-Buffering", "no")

	ch := make(chan Sample, 4)
	c.mu.Lock()
	c.subs[ch] = struct{}{}
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		delete(c.subs, ch)
		c.mu.Unlock()
	}()

	fmt.Fprint(w, "retry: 3000\n\n")
	fl.Flush()
	for {
		select {
		case <-r.Context().Done():
			return
		case s := <-ch:
			b, _ := json.Marshal(s)
			if _, err := fmt.Fprintf(w, "data: %s\n\n", b); err != nil {
				return
			}
			fl.Flush()
		}
	}
}

// --- /proc and /sys helpers ---------------------------------------------------

func readStr(p string) string {
	b, err := os.ReadFile(p)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(strings.TrimRight(string(b), "\x00"))
}

func readUint(p string) uint64 {
	v, _ := strconv.ParseUint(readStr(p), 10, 64)
	return v
}

func firstField(p string) uint64 {
	f := strings.Fields(readStr(p))
	if len(f) == 0 {
		return 0
	}
	v, _ := strconv.ParseUint(f[0], 10, 64)
	return v
}

func cpuTimes() (idle, total uint64) {
	line, _, _ := strings.Cut(readStr("/proc/stat"), "\n")
	f := strings.Fields(line)
	if len(f) < 6 || f[0] != "cpu" {
		return 0, 0
	}
	for i, s := range f[1:] {
		if i >= 8 { // user nice system idle iowait irq softirq steal
			break
		}
		v, _ := strconv.ParseUint(s, 10, 64)
		total += v
		if i == 3 || i == 4 {
			idle += v
		}
	}
	return
}

func loadAvg() (a, b, c float64) {
	f := strings.Fields(readStr("/proc/loadavg"))
	if len(f) < 3 {
		return
	}
	a, _ = strconv.ParseFloat(f[0], 64)
	b, _ = strconv.ParseFloat(f[1], 64)
	c, _ = strconv.ParseFloat(f[2], 64)
	return
}

// meminfo returns /proc/meminfo values in kB.
func meminfo() map[string]uint64 {
	m := map[string]uint64{}
	for _, line := range strings.Split(readStr("/proc/meminfo"), "\n") {
		k, rest, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if f := strings.Fields(rest); len(f) > 0 {
			m[k], _ = strconv.ParseUint(f[0], 10, 64)
		}
	}
	return m
}

func round1(f float64) float64 { return float64(int64(f*10+0.5)) / 10 }
