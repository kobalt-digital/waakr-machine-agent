package agent

import (
	"crypto/rand"
	"encoding/hex"
	"math"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Seconds are never persisted or fed to incident rules. Missing counters
// remain absent, especially on the first observation after a reset.
type Point struct {
	Seq    int64            `json:"seq"`
	At     int64            `json:"at"`
	Values map[string]int64 `json:"values"`
}
type Statistic struct {
	Count  int     `json:"count"`
	Min    int64   `json:"min"`
	Max    int64   `json:"max"`
	Avg    float64 `json:"avg"`
	PeakAt int64   `json:"peak_at"`
}

type History struct {
	mu      sync.Mutex
	points  [300]Point
	seq     int64
	stream  string
	changed chan struct{}
}

func randomID() string     { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }
func NewHistory() *History { return &History{stream: randomID(), changed: make(chan struct{}, 1)} }
func (h *History) add(at time.Time, v map[string]int64) {
	h.mu.Lock()
	h.seq++
	h.points[(h.seq-1)%300] = Point{h.seq, at.UnixMilli(), v}
	h.mu.Unlock()
	select {
	case h.changed <- struct{}{}:
	default:
	}
}
func (h *History) after(from int64, now time.Time) []Point {
	h.mu.Lock()
	defer h.mu.Unlock()
	start := max(1, h.seq-299, from+1)
	var points []Point
	for n := start; n <= h.seq; n++ {
		p := h.points[(n-1)%300]
		if p.At > now.Add(-5*time.Minute).UnixMilli() && p.At <= now.UnixMilli() {
			points = append(points, p)
		}
	}
	return points
}
func (h *History) summary(now time.Time) map[string]Statistic {
	end := now.Truncate(time.Minute)
	result := map[string]Statistic{}
	seen := map[int64]bool{}
	for _, p := range h.after(0, now) {
		if p.At < end.Add(-time.Minute).UnixMilli() || p.At >= end.UnixMilli() || seen[p.At/1000] {
			continue
		}
		seen[p.At/1000] = true
		for k, v := range p.Values {
			s := result[k]
			if s.Count == 0 || v > s.Max {
				s.Max = v
				s.PeakAt = p.At
			}
			if s.Count == 0 || v < s.Min {
				s.Min = v
			}
			s.Count++
			s.Avg += (float64(v) - s.Avg) / float64(s.Count)
			result[k] = s
		}
	}
	return result
}

type pair struct{ a, b int64 }
type counters struct {
	at        time.Time
	cpu       map[string]int64
	net, disk map[string]pair
}

func devices(net bool) map[string]bool {
	root := "/sys/block"
	if net {
		root = "/sys/class/net"
	}
	entries, _ := os.ReadDir(root)
	keep := map[string]bool{}
	for _, e := range entries {
		name := e.Name()
		if net {
			if name == "lo" || !exists(root+"/"+name+"/device") {
				continue
			}
		} else if strings.HasPrefix(name, "loop") || strings.HasPrefix(name, "ram") || strings.HasPrefix(name, "sr") || strings.HasPrefix(name, "dm-") || strings.HasPrefix(name, "md") || strings.HasPrefix(name, "zram") {
			continue
		}
		keep[name] = true
	}
	return keep
}
func deviceCounters(text string, allowed map[string]bool, net bool) map[string]pair {
	values := map[string]pair{}
	for line := range strings.SplitSeq(text, "\n") {
		var name string
		ia, ib := 5, 9
		if net {
			name, line, _ = strings.Cut(line, ":")
			name = strings.TrimSpace(name)
			ia, ib = 0, 8
		}
		f := strings.Fields(line)
		if len(f) <= ib {
			continue
		}
		if !net {
			name = f[2]
		}
		if !allowed[name] {
			continue
		}
		a, e1 := strconv.ParseInt(f[ia], 10, 64)
		b, e2 := strconv.ParseInt(f[ib], 10, 64)
		if e1 == nil && e2 == nil && a >= 0 && b >= 0 {
			values[name] = pair{a, b}
		}
	}
	return values
}
func rates(cur, old map[string]pair, seconds, scale float64) (int64, int64, bool) {
	if len(cur) == 0 || len(cur) != len(old) || seconds <= 0 {
		return 0, 0, false
	}
	var a, b int64
	for name, v := range cur {
		before, ok := old[name]
		if !ok || v.a < before.a || v.b < before.b {
			return 0, 0, false
		}
		a += v.a - before.a
		b += v.b - before.b
	}
	return int64(math.Round(float64(a) * scale / seconds)), int64(math.Round(float64(b) * scale / seconds)), true
}
func derive(current, prev counters, values map[string]int64) {
	elapsed := current.at.Sub(prev.at).Seconds()
	if elapsed <= 0 || elapsed > 2 {
		return
	}
	if len(current.cpu) > 0 && len(prev.cpu) > 0 {
		var total, idle int64
		for _, field := range cpuFields {
			delta := current.cpu[field] - prev.cpu[field]
			if delta < 0 {
				total = 0
				break
			}
			total += delta
			if field == "idle" || field == "iowait" {
				idle += delta
			}
		}
		if total > 0 {
			values["cpu_bp"] = ((total-idle)*10000 + total/2) / total
		}
	}
	if rx, tx, ok := rates(current.net, prev.net, elapsed, 1); ok {
		values["rx"] = rx
		values["tx"] = tx
	}
	if r, w, ok := rates(current.disk, prev.disk, elapsed, 512); ok {
		values["read"] = r
		values["write"] = w
	}
}

// Aim for the middle of the next wall second. A fixed ticker started near
// a boundary can put two samples in one second and none in the next.
func nextSample(now time.Time) time.Time {
	return now.Truncate(time.Second).Add(time.Second + time.Second/2)
}

func (h *History) sample(done <-chan struct{}, system bool) {
	tick := time.NewTimer(0)
	defer tick.Stop()
	var prev counters
	var buf [4096]byte
	var net, disk map[string]bool
	lastRefresh := time.Time{}
	for {
		select {
		case <-done:
			return
		case <-tick.C:
		}
		now := time.Now()
		tick.Reset(time.Until(nextSample(now)))
		if now.Sub(lastRefresh) >= time.Minute {
			if system {
				net = devices(true)
				disk = devices(false)
			}
			lastRefresh = now
		}
		c := counters{at: now, cpu: cpuTimes(readProcPrefix("/proc/stat", buf[:512]))}
		if system {
			c.net = deviceCounters(read("/proc/net/dev"), net, true)
			c.disk = deviceCounters(read("/proc/diskstats"), disk, false)
		}
		v := map[string]int64{}
		if mem := memory(readProcPrefix("/proc/meminfo", buf[:])); mem != nil {
			v["ram"] = mem["total_bytes"] - mem["available_bytes"]
			v["swap"] = mem["swap_used_bytes"]
		}
		if load := loadAverage(readProcPrefix("/proc/loadavg", buf[:])); load != nil {
			v["load100"] = int64(math.Round(load["1m"] * 100))
		}
		derive(c, prev, v)
		h.add(now, v)
		prev = c
	}
}
