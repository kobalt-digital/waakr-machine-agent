package agent

import (
	"testing"
	"time"
)

func TestHistoryAndPeak(t *testing.T) {
	h := NewHistory()
	end := time.Unix(600, 0)
	for n := 0; n < 600; n++ {
		v := int64(100)
		if n >= 550 && n < 558 {
			v = 1000
		}
		h.add(time.Unix(int64(n), 500000000), map[string]int64{"cpu_bp": v})
	}
	full := h.after(0, end)
	if len(full) != 300 || full[0].Seq != 301 || len(h.after(590, end)) != 10 || len(h.after(0, end.Add(5*time.Minute))) != 0 {
		t.Fatal("history window")
	}
	s := h.summary(end)["cpu_bp"]
	if s.Min != 100 || s.Max != 1000 || s.PeakAt != 550500 || s.Count != 60 || s.Avg < 219.99 || s.Avg > 220.01 {
		t.Fatal(s)
	}
}
func TestSamplingNearASecondBoundary(t *testing.T) {
	h := NewHistory()
	now := time.Unix(540, 0).Add(-time.Millisecond)
	for i := range 60 {
		target := nextSample(now)
		if target.Unix() != now.Unix()+1 || target.Nanosecond() != 500_000_000 {
			t.Fatal("sampling near the edge of a second", target)
		}
		now = target.Add(time.Duration(i%2) * 4 * time.Millisecond)
		h.add(now, map[string]int64{"ram": int64(i)})
	}
	stats := h.summary(time.Unix(600, 0))["ram"]
	if stats.Count != 60 || stats.Max != 59 || stats.PeakAt != now.UnixMilli() {
		t.Fatal("timer jitter dropped a reading", stats)
	}
}

func TestCounterResets(t *testing.T) {
	a := deviceCounters("lo: 564 0 0 0 0 0 0 0 876\neth0: 42 0 0 0 0 0 0 0 23\n", map[string]bool{"eth0": true}, true)
	b := map[string]pair{"eth0": {43, 49}}
	if rx, tx, ok := rates(b, a, 1, 1); !ok || rx != 1 || tx != 26 {
		t.Fatal(rx, tx)
	}
	if _, _, ok := rates(a, b, 1, 1); ok {
		t.Fatal("reset was counted")
	}
	if _, _, ok := rates(b, nil, 1, 1); ok {
		t.Fatal("missing counters were counted")
	}
}
