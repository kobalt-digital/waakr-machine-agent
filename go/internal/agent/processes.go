package agent

import (
	"cmp"
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"
)

type Snapshot struct {
	TakenAt float64          `json:"taken_at"`
	Uptime  float64          `json:"uptime"`
	Ticks   map[string]int64 `json:"ticks"`
}

type Process struct {
	PID     int
	UID     int
	Name    string
	Started int64
	Ticks   int64
	RSS     int64  `json:"rss_bytes"`
	Swap    *int64 `json:"swap_bytes"`
	Kernel  bool
}
type Watch struct {
	User    string `json:"user"`
	Process string `json:"process"`
}
type group struct {
	Name  string   `json:"name"`
	Count int      `json:"count"`
	CPU   *float64 `json:"cpu_seconds"`
	RSS   int64    `json:"rss_bytes"`
}
type userStats struct {
	User  string   `json:"user"`
	Count int      `json:"processes"`
	CPU   *float64 `json:"cpu_seconds"`
	RSS   int64    `json:"rss_bytes"`
	Swap  *int64   `json:"swap_bytes"`
	Names []group  `json:"names"`
}
type ProcessReport struct {
	Interval *int64      `json:"interval_seconds"`
	Count    int         `json:"process_count"`
	Total    *float64    `json:"cpu_seconds_total"`
	Scope    string      `json:"scope"`
	Users    []userStats `json:"users"`
}

type accounts struct {
	names map[int]string
	local []string
}

func parseAccounts(data string) accounts {
	a := accounts{names: map[int]string{}, local: []string{}}
	seen := map[string]bool{}
	for line := range strings.SplitSeq(data, "\n") {
		f := strings.SplitN(line, ":", 4)
		if len(f) < 3 || !validName(f[0]) {
			continue
		}
		uid, err := strconv.Atoi(f[2])
		if err != nil || uid < 0 {
			continue
		}
		if a.names[uid] == "" {
			a.names[uid] = f[0]
		}
		if !seen[f[0]] {
			a.local = append(a.local, f[0])
			seen[f[0]] = true
		}
	}
	return a
}

// Static builds have no libc lookup. Resolve only missing process owners
// through the host's configured name service, in one bounded invocation.
// Directory users never become part of the local account inventory.
func (a accounts) resolve(ctx context.Context, uids []int) {
	args := []string{"passwd"}
	seen := map[int]bool{}
	for _, uid := range uids {
		if uid < 0 || a.names[uid] != "" || seen[uid] {
			continue
		}
		seen[uid] = true
		args = append(args, strconv.Itoa(uid))
		if len(seen) == 128 {
			break
		}
	}
	if len(seen) == 0 {
		return
	}
	task, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	cmd := exec.CommandContext(task, "/usr/bin/getent", args...)
	cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
	cmd.WaitDelay = 250 * time.Millisecond
	// A missing UID can cause an error even when other entries resolved.
	data, _ := cmd.Output()
	for uid, name := range parseAccounts(string(data)).names {
		if seen[uid] {
			a.names[uid] = name
		}
	}
}

func validName(s string) bool {
	return s != "" && utf8.ValidString(s) && utf8.RuneCountInString(s) <= 64 && !strings.ContainsRune(s, 0)
}
func (a accounts) name(uid int) string {
	if name := a.names[uid]; name != "" {
		return name
	}
	return strconv.Itoa(uid)
}
func readProcess(pid, uid int, stat string) (Process, bool) {
	open, end := strings.IndexByte(stat, '('), strings.LastIndexByte(stat, ')')
	if open < 0 || end <= open {
		return Process{}, false
	}
	fields := strings.Fields(stat[end+1:])
	if len(fields) < 22 {
		return Process{}, false
	}
	var values [5]int64
	for i, n := range []int{6, 11, 12, 19, 21} {
		v, e := strconv.ParseInt(fields[n], 10, 64)
		if e != nil {
			return Process{}, false
		}
		values[i] = v
	}
	return Process{PID: pid, UID: uid, Name: stat[open+1 : end], Started: values[3], Ticks: values[1] + values[2], Kernel: values[0]&0x00200000 != 0, RSS: max(0, values[4]) * int64(os.Getpagesize())}, true
}
func processTable(proc string, swap bool) ([]Process, bool) {
	entries, err := os.ReadDir(proc)
	if err != nil {
		return nil, false
	}
	all := make([]Process, 0, len(entries))
	var buf [16384]byte
	for _, e := range entries {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || pid <= 0 {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		dir := filepath.Join(proc, e.Name())
		p, ok := readProcess(pid, int(info.Sys().(*syscall.Stat_t).Uid), readProcPrefix(dir+"/stat", buf[:2048]))
		if !ok {
			continue
		}
		if !p.Kernel {
			p.Name = normalized(p.Name, readProcPrefix(dir+"/cmdline", buf[:]))
			if swap {
				if v, ok := kb(readProcPrefix(dir+"/status", buf[:4096]), "VmSwap"); ok {
					p.Swap = ptr(v * 1024)
				}
			}
		} else {
			p.Name = normalized(p.Name, "")
		}
		all = append(all, p)
	}
	return all, read(proc+"/1/stat") != ""
}
func val[T int64 | float64](v *T) T {
	if v == nil {
		return 0
	}
	return *v
}
func report(all []Process, prev *Snapshot, now time.Time, uptime float64, a accounts, full bool, me string, watchUsers []string, watch []Watch) (ProcessReport, Snapshot) {
	current := Snapshot{TakenAt: float64(now.UnixMicro()) / 1e6, Uptime: uptime, Ticks: map[string]int64{}}
	result := ProcessReport{Scope: "machine", Count: len(all), Users: []userStats{}}
	if !full {
		result.Scope = "user"
	}
	if prev != nil {
		dt := current.TakenAt - prev.TakenAt
		if dt < 1 || dt > 900 || uptime < prev.Uptime || prev.Ticks == nil {
			prev = nil
		} else {
			result.Interval = ptr(int64(math.Round(dt)))
		}
	}
	cpu := func(ticks int64) *float64 {
		if prev == nil {
			return nil
		}
		return ptr(float64(ticks) / 100)
	}
	type counts struct {
		n          int
		ticks, mem int64
		swap       *int64
		names      map[string]*counts
	}
	totals := map[string]*counts{}
	var ticks int64
	for _, p := range all {
		key := strconv.Itoa(p.PID) + ":" + strconv.FormatInt(p.Started, 10)
		current.Ticks[key] = p.Ticks
		var used int64
		if prev != nil {
			if old, ok := prev.Ticks[key]; ok {
				used = max(0, p.Ticks-old)
			} else if float64(p.Started)/100 >= prev.Uptime-1 {
				used = p.Ticks
			}
		}
		user := a.name(p.UID)
		if p.Kernel {
			user = "kernel"
		}
		u := totals[user]
		if u == nil {
			u = &counts{names: map[string]*counts{}}
			totals[user] = u
		}
		g := u.names[p.Name]
		if g == nil {
			g = &counts{}
			u.names[p.Name] = g
		}
		u.n++
		u.ticks += used
		u.mem += p.RSS
		if p.Swap != nil {
			u.swap = ptr(val(u.swap) + *p.Swap)
		}
		g.n++
		g.ticks += used
		g.mem += p.RSS
		ticks += used
	}
	result.Total = cpu(ticks)
	var watched []string
	groups := map[string][]string{}
	include := func(user string) bool {
		if !validName(user) || (!full && user != me) {
			return false
		}
		if !slices.Contains(watched, user) {
			watched = append(watched, user)
		}
		if totals[user] == nil {
			totals[user] = &counts{swap: ptr(int64(0))}
		}
		return true
	}
	for _, user := range watchUsers {
		include(user)
	}
	for _, w := range watch {
		if validName(w.Process) && include(w.User) && len(groups[w.User]) < 32 && !slices.Contains(groups[w.User], w.Process) {
			groups[w.User] = append(groups[w.User], w.Process)
		}
	}
	users := make([]userStats, 0, len(totals))
	for name, u := range totals {
		names := make([]group, 0, len(u.names))
		for label, g := range u.names {
			names = append(names, group{label, g.n, cpu(g.ticks), g.mem})
		}
		users = append(users, userStats{name, u.n, cpu(u.ticks), u.mem, u.swap, selectNames(names, groups[name], cpu(0))})
	}
	result.Users = selectUsers(users, watched)
	return result, current
}
func selectNames(groups []group, watch []string, zero *float64) []group {
	rank := func(a, b group) int {
		return cmp.Or(cmp.Compare(val(b.CPU), val(a.CPU)), cmp.Compare(b.RSS, a.RSS), cmp.Compare(b.Count, a.Count), cmp.Compare(a.Name, b.Name))
	}
	slices.SortFunc(groups, rank)
	selected := make([]group, 0, 4)
	seen := map[string]bool{}
	add := func(g group) {
		if !seen[g.Name] && len(selected) < 32 {
			seen[g.Name] = true
			selected = append(selected, g)
		}
	}
	for _, w := range watch {
		matched := false
		for _, g := range groups {
			if g.Name == w || w == "php-fpm" && strings.HasPrefix(g.Name, "php-fpm: ") {
				matched = true
				add(g)
			}
		}
		if !matched {
			add(group{Name: w, CPU: zero})
		}
	}
	for _, g := range groups[:min(4, len(groups))] {
		add(g)
	}
	slices.SortFunc(selected, rank)
	return selected
}
func selectUsers(users []userStats, watched []string) []userStats {
	chosen := map[string]userStats{}
	all := map[string]userStats{}
	for _, u := range users {
		all[u.User] = u
	}
	for i, score := range []func(userStats) float64{
		func(u userStats) float64 { return val(u.CPU) },
		func(u userStats) float64 { return float64(u.RSS) },
		func(u userStats) float64 { return float64(val(u.Swap)) },
	} {
		slices.SortFunc(users, func(a, b userStats) int { return cmp.Or(cmp.Compare(score(b), score(a)), cmp.Compare(a.User, b.User)) })
		for _, u := range users[:min(len(users), []int{8, 4, 2}[i])] {
			if score(u) > 0 {
				chosen[u.User] = u
			}
		}
	}
	for _, name := range watched {
		if len(chosen) >= 128 {
			break
		}
		chosen[name] = all[name]
	}
	selected := make([]userStats, 0, len(chosen))
	for _, u := range chosen {
		selected = append(selected, u)
	}
	slices.SortFunc(selected, func(a, b userStats) int {
		return cmp.Or(cmp.Compare(val(b.CPU), val(a.CPU)), cmp.Compare(b.RSS, a.RSS), cmp.Compare(b.Count, a.Count), cmp.Compare(a.User, b.User))
	})
	return selected
}
