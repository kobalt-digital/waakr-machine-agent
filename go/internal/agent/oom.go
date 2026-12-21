package agent

import (
	"bufio"
	"encoding/json"
	"os"
	"regexp"
	"strconv"
	"strings"
	"time"
)

type OOM struct {
	At      int64  `json:"at"`
	PID     int64  `json:"pid"`
	Process string `json:"process"`
	Scope   string `json:"scope"`
	UID     *int64 `json:"uid"`
	RSS     int64  `json:"rss_bytes"`
}

var killed = regexp.MustCompile(`^(Memory cgroup out of memory|Out of memory): Killed process ([1-9][0-9]*) \((.{1,64})\) total-vm:[0-9]+kB, anon-rss:([0-9]+)kB, file-rss:([0-9]+)kB, shmem-rss:([0-9]+)kB(?:, UID:([0-9]+))?`)

func oom(path string, now time.Time) []OOM {
	events := []OOM{}
	f, err := os.Open(path)
	if err != nil {
		return events
	}
	defer f.Close()
	seen := map[[2]int64]bool{}
	lines := bufio.NewScanner(f)
	for len(events) < 100 && lines.Scan() {
		var rec struct {
			At      string `json:"__REALTIME_TIMESTAMP"`
			Message string `json:"MESSAGE"`
		}
		if json.Unmarshal(lines.Bytes(), &rec) != nil {
			continue
		}
		at, err := strconv.ParseInt(rec.At, 10, 64)
		second := at / 1e6
		if err != nil || second <= now.Unix()-86400 || second > now.Unix() {
			continue
		}
		m := killed.FindStringSubmatch(rec.Message)
		if len(m) == 0 {
			continue
		}
		number := func(i int) int64 { n, _ := strconv.ParseInt(m[i], 10, 64); return n }
		name := strings.TrimSpace(strings.Map(func(r rune) rune {
			if r < 32 || r == 127 {
				return -1
			}
			return r
		}, m[3]))
		if name == "" {
			name = "(unknown)"
		}
		e := OOM{At: at, PID: number(2), Scope: "host", Process: name, RSS: (number(4) + number(5) + number(6)) * 1024}
		if m[1] != "Out of memory" {
			e.Scope = "cgroup"
		}
		if m[7] != "" {
			e.UID = ptr(number(7))
		}
		key := [2]int64{second, e.PID}
		if !seen[key] {
			events = append(events, e)
			seen[key] = true
		}
	}
	return events
}
