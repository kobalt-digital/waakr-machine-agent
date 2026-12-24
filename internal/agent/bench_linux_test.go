package agent

import (
	"testing"
	"time"
)

// Benchmarks use the host's read-only counters. They never send a report.
func BenchmarkLiveSample(b *testing.B) {
	network, disk := devices(true), devices(false)
	var prev counters
	var buf [4096]byte
	for b.Loop() {
		current := counters{at: time.Now(), cpu: cpuTimes(readProcPrefix("/proc/stat", buf[:512])), net: deviceCounters(read("/proc/net/dev"), network, true), disk: deviceCounters(read("/proc/diskstats"), disk, false)}
		_ = memory(readProcPrefix("/proc/meminfo", buf[:]))
		_ = loadAverage(readProcPrefix("/proc/loadavg", buf[:]))
		derive(current, prev, map[string]int64{})
		prev = current
	}
}
func BenchmarkProcessTable(b *testing.B) {
	swap := memory(read("/proc/meminfo"))["swap_used_bytes"] > 0
	for b.Loop() {
		processTable("/proc", swap)
	}
}
func BenchmarkMinute(b *testing.B) {
	cfg := Config{Mode: "system", StateDir: b.TempDir(), File: "/nonexistent/config.json"}
	state := State{}
	for b.Loop() {
		collect(b.Context(), cfg, state, time.Now())
	}
}
