package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

func TestWatchPauseAndResume(t *testing.T) {
	h := NewHistory()
	now := time.Now()
	for n := range 300 {
		h.add(now.Add(time.Duration(n-299)*time.Second), map[string]int64{"ram": 42})
	}
	r := NewRunner()
	done := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.URL.Path == "/api/machine/live-sessions" {
			fmt.Fprintf(w, `{"ticket":%q}`, strings.Repeat("a", 64))
			return
		}
		if req.Header.Get("Authorization") != "" || req.URL.RawQuery != "" {
			t.Error("credential on socket")
		}
		ws, e := (&websocket.Upgrader{}).Upgrade(w, req, nil)
		if e != nil {
			done <- e
			return
		}
		defer ws.Close()
		ws.SetReadDeadline(time.Now().Add(4 * time.Second))
		var msg liveMessage
		if e = ws.ReadJSON(&msg); e != nil || msg.Type != "auth" || msg.Stream != h.stream {
			done <- fmt.Errorf("auth failed %v", e)
			return
		}
		ws.WriteJSON(liveMessage{Type: "ready"})
		ws.WriteJSON(liveMessage{Type: "watch"})
		last := int64(0)
		for last < 300 {
			var m liveMessage
			if e = ws.ReadJSON(&m); e != nil || m.Type != "history" || len(m.Points) == 0 {
				done <- fmt.Errorf("history failed %v", e)
				return
			}
			for _, p := range m.Points {
				last++
				if p.Seq != last {
					done <- fmt.Errorf("expected %d, got %d", last, p.Seq)
					return
				}
			}
		}
		ws.WriteJSON(liveMessage{Type: "pause"})
		ws.WriteJSON(liveMessage{Type: "watch", Stream: h.stream, From: 299})
		var resume liveMessage
		if e = ws.ReadJSON(&resume); e != nil || len(resume.Points) != 1 || resume.Points[0].Seq != 300 {
			done <- fmt.Errorf("resume failed %v", e)
			return
		}
		h.add(time.Now(), map[string]int64{"ram": 99})
		var sample liveMessage
		if e = ws.ReadJSON(&sample); e != nil || sample.Type != "sample" || len(sample.Points) != 1 || sample.Points[0].Seq != 301 {
			done <- fmt.Errorf("sample failed %v", e)
			return
		}
		done <- nil
	}))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	r.connect(ctx, Config{URL: srv.URL, Key: "private", StateDir: t.TempDir()}, h)
	select {
	case e := <-done:
		if e != nil {
			t.Fatal(e)
		}
	case <-ctx.Done():
		t.Fatal("no connection")
	}
}

func TestDayOfMinuteSlots(t *testing.T) {
	if testing.Short() {
		t.Skip("simulated day")
	}
	var previous atomic.Int64
	var total atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var msg struct {
			Slot int64 `json:"tick_id"`
		}
		if e := json.NewDecoder(r.Body).Decode(&msg); e != nil {
			t.Error(e)
		}
		if prior := previous.Swap(msg.Slot); prior > 0 && msg.Slot != prior+1 {
			t.Errorf("slot gap after %d", prior)
		}
		total.Add(1)
		fmt.Fprint(w, `{"status":"recorded","tick_receipts":true}`)
	}))
	defer srv.Close()
	c := Config{URL: srv.URL, Key: "fixture", StateDir: t.TempDir()}
	r := NewRunner()
	r.collect = fixture
	for n := range 1440 {
		at := time.Unix(1700000000+60*int64(n), 0)
		if _, e := r.Tick(t.Context(), c, at, nil); e != nil {
			t.Fatal(n, e)
		}
	}
	if total.Load() != 1440 {
		t.Fatal(total.Load())
	}
}

// Real binary, real counters, a disposable state directory and a receiver
// bound to loopback. Never read or write a deployed installation.
func TestSoak(t *testing.T) {
	binary := os.Getenv("WAAKR_SOAK_BINARY")
	if binary == "" {
		t.Skip("set WAAKR_SOAK_BINARY to a local build")
	}
	duration, err := time.ParseDuration(os.Getenv("WAAKR_SOAK_DURATION"))
	if err != nil || duration < 3*time.Minute {
		t.Fatal("invalid duration")
	}
	var ticks, samples, renewals, last, slots atomic.Int64
	key := randomID()
	ticket := randomID() + randomID()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/live/v1/machine" && r.Header.Get("Authorization") != "Bearer "+key {
			http.Error(w, "", 401)
			return
		}
		switch r.URL.Path {
		case "/api/machine/tick":
			var payload struct {
				Slot      int64                `json:"tick_id"`
				Stats     map[string]Statistic `json:"machine_summary"`
				Processes *ProcessReport       `json:"processes"`
			}
			if e := json.NewDecoder(r.Body).Decode(&payload); e != nil || payload.Processes == nil {
				t.Error("invalid report")
				return
			}
			if prev := slots.Swap(payload.Slot); prev != 0 && payload.Slot != prev+1 {
				t.Error("missing or duplicate minute")
			}
			n := ticks.Add(1)
			if n > 2 && payload.Stats["cpu_bp"].Count < 55 {
				t.Error("missing second samples")
			}
			t.Logf("minutes=%d points=%d renewals=%d", n, samples.Load(), renewals.Load())
			fmt.Fprint(w, `{"status":"recorded","tick_receipts":true,"machine_live":true}`)
		case "/api/machine/live-sessions":
			fmt.Fprintf(w, `{"ticket":%q}`, ticket)
		case "/live/v1/machine":
			ws, e := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if e != nil {
				t.Error(e)
				return
			}
			defer ws.Close()
			for {
				var m liveMessage
				if ws.ReadJSON(&m) != nil {
					return
				}
				switch m.Type {
				case "auth", "renew":
					if m.Ticket != ticket {
						t.Error("invalid grant")
						return
					}
					if m.Type == "auth" {
						ws.WriteJSON(liveMessage{Type: "ready"})
						ws.WriteJSON(liveMessage{Type: "watch", From: last.Load(), Stream: m.Stream})
					} else {
						renewals.Add(1)
						ws.WriteJSON(liveMessage{Type: "renewed"})
					}
				case "sample", "history":
					for _, p := range m.Points {
						if p.Seq != last.Add(1) {
							t.Error("missing or duplicate second")
							return
						}
						if samples.Add(1) == 100 {
							return
						}
					}
				}
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	put(t, file, fmt.Sprintf(`{"url":%q,"key":%q,"state_dir":%q,"mode":"system"}`, srv.URL, key, dir))
	cmd := exec.Command(binary, "run")
	cmd.Env = []string{"HOME=" + dir, "WAAKR_MACHINE_CONFIG=" + file, "PATH=/usr/bin:/bin"}
	cmd.Stdout = io.Discard
	cmd.Stderr = io.Discard
	if e := cmd.Start(); e != nil {
		t.Fatal(e)
	}
	started := time.Now()
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	var rss []int64
	for time.Since(started) < duration {
		time.Sleep(time.Second)
		mem := numberLines(read("/proc/" + strconv.Itoa(cmd.Process.Pid) + "/status"))["VmRSS"]
		if mem == 0 {
			t.Fatal("agent stopped")
		}
		rss = append(rss, mem)
	}
	cmd.Process.Signal(syscall.SIGTERM)
	if e := cmd.Wait(); e != nil {
		t.Fatal(e)
	}
	usage := cmd.ProcessState.SysUsage().(*syscall.Rusage)
	cpu := float64(usage.Utime.Nano()+usage.Stime.Nano()) * 100 / float64(time.Since(started))
	slices.Sort(rss)
	p95 := float64(rss[(len(rss)*95-1)/100]) / 1024
	t.Logf("ticks=%d samples=%d renewals=%d CPU=%.3f%% p95=%.2f MiB peak_kib=%d", ticks.Load(), samples.Load(), renewals.Load(), cpu, p95, usage.Maxrss)
	if cpu > 0.5 || p95 > 32 {
		t.Error("machine resource budget exceeded")
	}
	if samples.Load() < int64(duration.Seconds())-5 || ticks.Load() < int64(duration.Minutes()) || renewals.Load() < 1 {
		t.Fatal("incomplete soak")
	}
}

func TestLiveReadingsUseTheirOwnHost(t *testing.T) {
	const live = "https://live.waakr.com"
	for base, want := range map[string]string{
		"https://ping.waakr.com":              live,
		"https://api.waakr.com":               live,
		"https://pingpong.kobaltdigital.nl":   live,
		"https://api.acc.waakr.com":           "https://ping.acc.waakr.com",
		"https://ping.acc.waakr.com":          "https://ping.acc.waakr.com",
		"https://own.example/tenant":          "https://own.example/tenant",
		"https://ping.waakr.com.evil.example": "https://ping.waakr.com.evil.example",
	} {
		if got := liveBase(base); got != want {
			t.Errorf("%s asks for tickets on %s", base, got)
		}
	}
}

func TestLiveAddressIsScopedToItsHost(t *testing.T) {
	const live = "wss://live.waakr.com/live/v1/machine"
	const custom = "wss://own.example/tenant/live/v1/machine"
	for _, tc := range []struct{ base, advertised, want string }{
		{"https://live.waakr.com", live, live},
		{"https://live.waakr.com", "", live},
		{"https://own.example/tenant", "", custom},
		{"https://own.example/tenant", custom, custom},
		{"https://own.example/tenant", live, ""},
		{"https://live.waakr.com", "wss://ping.waakr.com/live/v1/machine", ""},
		{"https://live.waakr.com", live + "?key=x", ""},
		{"https://live.waakr.com", "ws://live.waakr.com/live/v1/machine", ""},
		{"https://live.waakr.com", "wss://live.waakr.com.evil.example/live/v1/machine", ""},
	} {
		got, err := socketURL(tc.base, tc.advertised)
		if got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("unexpected socket for %s", tc.base)
		}
	}
}
