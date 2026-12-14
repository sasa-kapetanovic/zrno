package pocketnet

// Speed test: latency, download and upload against Cloudflare's public
// speed test (speed.cloudflare.com: free, no account, many locations).
// Files grow (100 kB → 1 MB → 10 MB …) until one transfer lasts long enough
// to be meaningful, so a slow line doesn't wait and a fast one doesn't burn
// data. On a Pi Zero W the Pi itself is often the limit (2.4 GHz Wi-Fi with
// one antenna, slow CPU for TLS): the CPU load during the transfers is
// reported so the result can say so.

import (
	"bufio"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

var speedBase = "https://speed.cloudflare.com" // tests point it at a local server

const (
	speedPings   = 12                      // latency samples (the first, with the TLS handshake, is dropped)
	speedEnough  = 1500 * time.Millisecond // a transfer this long is a good measure: stop growing
	speedDirMax  = 15 * time.Second        // per direction, whatever the sizes
	speedLiveGap = 250 * time.Millisecond
)

var (
	speedDownSizes = []int64{100e3, 1e6, 1e6, 10e6, 10e6, 25e6, 25e6}
	speedUpSizes   = []int64{100e3, 1e6, 1e6, 5e6, 5e6, 10e6, 10e6}
)

type SpeedResult struct {
	Phase     string    `json:"phase"`          // latency | download | upload | done
	Colo      string    `json:"colo,omitempty"` // Cloudflare location code, e.g. VIE
	LatencyMs float64   `json:"latencyMs"`      // median
	JitterMs  float64   `json:"jitterMs"`       // mean difference between consecutive samples
	Pings     []float64 `json:"pings"`
	Down      SpeedDir  `json:"down"`
	Up        SpeedDir  `json:"up"`
	BytesUsed int64     `json:"bytesUsed"` // data the test cost, both directions
}

type SpeedDir struct {
	Mbps float64    `json:"mbps"` // result so far (rateOf)
	Live float64    `json:"live"` // the transfer running now
	CPU  float64    `json:"cpu"`  // % of the Pi's CPU busy meanwhile
	Runs []SpeedRun `json:"runs"`
}

type SpeedRun struct {
	Bytes int64   `json:"bytes"`
	Mbps  float64 `json:"mbps"`
	Ms    float64 `json:"ms"`
}

func (t *tools) speed(ctx context.Context) error {
	set := func(f func(s *SpeedResult)) { t.update(func(j *ToolJob) { f(j.Speed) }) }
	t.update(func(j *ToolJob) {
		j.Speed = &SpeedResult{Phase: "latency", Pings: []float64{}, Down: SpeedDir{Runs: []SpeedRun{}}, Up: SpeedDir{Runs: []SpeedRun{}}}
	})
	tr := &http.Transport{
		Proxy: nil, ForceAttemptHTTP2: true, DisableCompression: true,
		TLSHandshakeTimeout: 10 * time.Second, MaxIdleConnsPerHost: 2,
	}
	defer tr.CloseIdleConnections()
	c := &http.Client{Transport: tr, Timeout: 30 * time.Second}

	// latency: tiny requests over one connection, minus the server's own time
	var pings []float64
	for i := range speedPings {
		d, colo, err := speedPing(ctx, c)
		if err != nil {
			return speedErr(err)
		}
		if i == 0 {
			set(func(s *SpeedResult) { s.Colo = colo })
			continue
		}
		pings = append(pings, ms(d))
		med, jit := medianJitter(pings)
		set(func(s *SpeedResult) { s.Pings, s.LatencyMs, s.JitterMs = append(s.Pings, ms(d)), med, jit })
	}
	latency, _ := medianJitter(pings)

	set(func(s *SpeedResult) { s.Phase = "download" })
	if err := t.speedDir(ctx, c, false, 0, set); err != nil {
		return err
	}
	set(func(s *SpeedResult) { s.Phase = "upload" })
	if err := t.speedDir(ctx, c, true, time.Duration(latency*float64(time.Millisecond)), set); err != nil {
		return err
	}
	set(func(s *SpeedResult) { s.Phase = "done" })
	return nil
}

func speedErr(err error) error {
	err = shortErr(err)
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errors.New("no internet? " + err.Error())
}

// speedPing: time to the answer of an empty download, without the time the
// server says it spent (Server-Timing), so it is the network's round trip.
func speedPing(ctx context.Context, c *http.Client) (time.Duration, string, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", speedBase+"/__down?bytes=0", nil)
	t0 := time.Now()
	resp, err := c.Do(req)
	if err != nil {
		return 0, "", err
	}
	d := time.Since(t0)
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, "", errors.New("speed test server answered " + resp.Status)
	}
	d -= serverTime(resp.Header.Get("Server-Timing"))
	return max(d, 0), coloOf(resp.Header.Get("Cf-Ray")), nil
}

// serverTime reads "cfRequestDuration;dur=12.3" (ms) from Server-Timing.
func serverTime(h string) time.Duration {
	for _, part := range strings.Split(h, ";") {
		if v, ok := strings.CutPrefix(strings.TrimSpace(part), "dur="); ok {
			if f, err := strconv.ParseFloat(v, 64); err == nil && f > 0 {
				return time.Duration(f * float64(time.Millisecond))
			}
		}
	}
	return 0
}

// coloOf: "8f1c2d3e4a5b6c7d-VIE" → "VIE".
func coloOf(ray string) string {
	if i := strings.LastIndexByte(ray, '-'); i >= 0 && len(ray)-i-1 <= 4 {
		return ray[i+1:]
	}
	return ""
}

func medianJitter(v []float64) (float64, float64) {
	if len(v) == 0 {
		return 0, 0
	}
	s := slices.Clone(v)
	slices.Sort(s)
	med := s[len(s)/2]
	if len(s)%2 == 0 {
		med = (s[len(s)/2-1] + s[len(s)/2]) / 2
	}
	var jit float64
	for i := 1; i < len(v); i++ {
		jit += math.Abs(v[i] - v[i-1])
	}
	if len(v) > 1 {
		jit /= float64(len(v) - 1)
	}
	return round2(med), round2(jit)
}

func round2(f float64) float64 { return math.Round(f*100) / 100 }

func mbps(n int64, d time.Duration) float64 {
	if d <= 0 {
		return 0
	}
	return round2(float64(n) * 8 / d.Seconds() / 1e6)
}

// speedDir runs growing transfers in one direction. For uploads the time
// to the server's answer includes one round trip, which is taken off.
func (t *tools) speedDir(ctx context.Context, c *http.Client, up bool, rtt time.Duration, set func(func(*SpeedResult))) error {
	dir := func(s *SpeedResult) *SpeedDir {
		if up {
			return &s.Up
		}
		return &s.Down
	}
	sizes := speedDownSizes
	if up {
		sizes = speedUpSizes
	}
	cpu0 := readCPU()
	start := time.Now()
	var runs []SpeedRun
	for _, n := range sizes {
		live := func(b int64, d time.Duration) { set(func(s *SpeedResult) { dir(s).Live = mbps(b, d) }) }
		var d time.Duration
		var err error
		if up {
			d, err = speedUpload(ctx, c, n, rtt, live)
		} else {
			d, err = speedDownload(ctx, c, n, live)
		}
		if err != nil {
			return speedErr(err)
		}
		r := SpeedRun{Bytes: n, Mbps: mbps(n, d), Ms: ms(d)}
		runs = append(runs, r)
		rate := rateOf(runs)
		cpu := readCPU().busySince(cpu0)
		set(func(s *SpeedResult) {
			ds := dir(s)
			ds.Runs, ds.Mbps, ds.Live, ds.CPU = append(ds.Runs, r), rate, 0, cpu
			s.BytesUsed += n
		})
		if d >= speedEnough || time.Since(start) >= speedDirMax {
			break
		}
	}
	return nil
}

// rateOf: all bytes over all time of the runs of 1 MB or more, so long
// runs count most (small ones are mostly start-up time; Wi-Fi varies a
// lot from run to run). Before the first such run: the runs so far.
func rateOf(runs []SpeedRun) float64 {
	for _, minBytes := range []int64{1e6, 0} {
		var n int64
		var msSum float64
		for _, r := range runs {
			if r.Bytes >= minBytes {
				n, msSum = n+r.Bytes, msSum+r.Ms
			}
		}
		if n > 0 {
			return mbps(n, time.Duration(msSum*float64(time.Millisecond)))
		}
	}
	return 0
}

// speedDownload times the body only: from the first byte to the last.
func speedDownload(ctx context.Context, c *http.Client, n int64, live func(int64, time.Duration)) (time.Duration, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", speedBase+"/__down?bytes="+strconv.FormatInt(n, 10), nil)
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, errors.New("speed test server answered " + resp.Status)
	}
	buf := make([]byte, 32<<10)
	var got int64
	t0 := time.Now()
	last := t0
	for {
		k, err := resp.Body.Read(buf)
		got += int64(k)
		if now := time.Now(); now.Sub(last) >= speedLiveGap {
			last = now
			live(got, now.Sub(t0))
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return 0, err
		}
	}
	if got < n {
		return 0, io.ErrUnexpectedEOF
	}
	return time.Since(t0), nil
}

// speedUpload sends n bytes of random data (repeated: nothing on the way
// compresses it) and times it until the server's answer, minus one round
// trip. The server answers only once it has the whole body.
func speedUpload(ctx context.Context, c *http.Client, n int64, rtt time.Duration, live func(int64, time.Duration)) (time.Duration, error) {
	body := &upBody{left: n, live: live, t0: time.Now()}
	body.last = body.t0
	req, _ := http.NewRequestWithContext(ctx, "POST", speedBase+"/__up", body)
	req.ContentLength = n
	req.Header.Set("Content-Type", "text/plain")
	resp, err := c.Do(req)
	if err != nil {
		return 0, err
	}
	io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return 0, errors.New("speed test server answered " + resp.Status)
	}
	// not minus Server-Timing: for uploads that includes receiving the body
	d := time.Since(body.t0) - rtt
	return max(d, time.Millisecond), nil
}

var upBlock = func() []byte {
	b := make([]byte, 64<<10)
	rand.Read(b)
	return b
}()

type upBody struct {
	left, sent int64
	t0, last   time.Time
	live       func(int64, time.Duration)
}

func (u *upBody) Read(p []byte) (int, error) {
	if u.left <= 0 {
		return 0, io.EOF
	}
	k := copy(p[:min(int64(len(p)), u.left)], upBlock)
	u.left -= int64(k)
	u.sent += int64(k)
	if now := time.Now(); now.Sub(u.last) >= speedLiveGap {
		u.last = now
		u.live(u.sent, now.Sub(u.t0))
	}
	return k, nil
}

// cpuTimes: total and idle jiffies from /proc/stat ("cpu" line).
type cpuTimes struct{ total, idle uint64 }

func readCPU() cpuTimes {
	f, err := os.Open("/proc/stat")
	if err != nil {
		return cpuTimes{}
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	if !sc.Scan() {
		return cpuTimes{}
	}
	var c cpuTimes
	for i, s := range strings.Fields(sc.Text())[1:] {
		v, _ := strconv.ParseUint(s, 10, 64)
		if i < 8 { // user nice system idle iowait irq softirq steal (guest is inside user)
			c.total += v
		}
		if i == 3 || i == 4 {
			c.idle += v
		}
	}
	return c
}

// busySince: % of CPU time not idle since an earlier reading.
func (c cpuTimes) busySince(before cpuTimes) float64 {
	dt := float64(c.total - before.total)
	if before.total == 0 || dt <= 0 {
		return 0
	}
	return math.Round(100 * (dt - float64(c.idle-before.idle)) / dt)
}
