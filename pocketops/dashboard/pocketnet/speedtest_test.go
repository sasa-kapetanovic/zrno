package pocketnet

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

// fakeSpeed stands in for speed.cloudflare.com: /__down?bytes=N and /__up.
func fakeSpeed(t *testing.T) (*atomic.Int64, *atomic.Int64) {
	var down, up atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cf-Ray", "8f1c2d3e4a5b6c7d-ZAG")
		w.Header().Set("Server-Timing", "cfRequestDuration;dur=0.5")
		switch r.URL.Path {
		case "/__down":
			n, _ := strconv.ParseInt(r.URL.Query().Get("bytes"), 10, 64)
			w.Header().Set("Content-Length", strconv.FormatInt(n, 10))
			buf := make([]byte, 64<<10)
			for left := n; left > 0; {
				k, _ := w.Write(buf[:min(int64(len(buf)), left)])
				left -= int64(k)
				down.Add(int64(k))
			}
		case "/__up":
			k, _ := io.Copy(io.Discard, r.Body)
			up.Add(k)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	old := speedBase
	speedBase = srv.URL
	t.Cleanup(func() { speedBase = old })
	return &down, &up
}

func TestToolSpeed(t *testing.T) {
	down, up := fakeSpeed(t)
	j := runTool(t, toolReq{Tool: "speed", Target: "ignored"})
	if j.Error != "" {
		t.Fatal(j.Error)
	}
	s := j.Speed
	if s.Phase != "done" || s.Colo != "ZAG" || len(s.Pings) != speedPings-1 || s.LatencyMs < 0 {
		t.Fatalf("%+v", s)
	}
	if s.Down.Mbps <= 0 || s.Up.Mbps <= 0 || len(s.Down.Runs) == 0 || len(s.Up.Runs) == 0 || s.Down.Live != 0 {
		t.Fatalf("down %+v up %+v", s.Down, s.Up)
	}
	if s.BytesUsed != down.Load()+up.Load() || up.Load() == 0 {
		t.Fatalf("used %d, server saw down %d up %d", s.BytesUsed, down.Load(), up.Load())
	}
	// a local server is fast: transfers stay short, so it runs every size
	if len(s.Down.Runs) != len(speedDownSizes) && s.Down.Runs[len(s.Down.Runs)-1].Ms < float64(speedEnough/time.Millisecond) {
		t.Fatalf("stopped early: %+v", s.Down.Runs)
	}
}

func TestToolSpeedNoInternet(t *testing.T) {
	old := speedBase
	speedBase = "http://127.0.0.1:1" // nothing listens
	defer func() { speedBase = old }()
	j := runTool(t, toolReq{Tool: "speed"})
	if j.Error == "" || j.Speed == nil || j.Speed.Phase != "latency" {
		t.Fatalf("%+v", j)
	}
}

func TestSpeedHelpers(t *testing.T) {
	if m, jit := medianJitter([]float64{10, 20, 12, 30}); m != 16 || jit != 12 {
		t.Fatal(m, jit)
	}
	if serverTime("cfRequestDuration;dur=12.5") != 12500*time.Microsecond || serverTime("") != 0 {
		t.Fatal("server time")
	}
	if coloOf("8f1c-VIE") != "VIE" || coloOf("") != "" || coloOf("abc-toolongcode") != "" {
		t.Fatal("colo")
	}
	// 1 MB in 1 s + 3 MB in 2 s = 4 MB in 3 s; the fast tiny run doesn't count
	if r := rateOf([]SpeedRun{{100e3, 99, 1}, {1e6, 8, 1000}, {3e6, 12, 2000}}); r != 10.67 {
		t.Fatal(r)
	}
	if r := rateOf([]SpeedRun{{100e3, 8, 100}}); r != 8 {
		t.Fatal(r)
	}
	if mbps(1e6, time.Second) != 8 {
		t.Fatal(mbps(1e6, time.Second))
	}
	if b := (cpuTimes{200, 150}).busySince(cpuTimes{100, 100}); b != 50 {
		t.Fatal(b)
	}
}
