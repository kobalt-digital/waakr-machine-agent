package agent

import (
	"bufio"
	"cmp"
	"compress/gzip"
	"context"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type upgrade struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Security bool   `json:"security"`
}
type summary struct {
	Pending  int       `json:"pending"`
	Security int       `json:"security"`
	Packages []upgrade `json:"packages"`
}
type updateCache struct {
	Stamp   int64   `json:"stamp"`
	Summary summary `json:"upgradable"`
}

var upgradable = regexp.MustCompile(`^([a-z0-9][a-z0-9.+-]*)/(\S+)\s+(\S+)`)
var firstInteger = regexp.MustCompile(`\d+`)

func parseUpdates(text string) summary {
	out := summary{Packages: []upgrade{}}
	for line := range strings.SplitSeq(text, "\n") {
		m := upgradable.FindStringSubmatch(strings.TrimSpace(line))
		if m == nil {
			continue
		}
		security := false
		for s := range strings.SplitSeq(m[2], ",") {
			if strings.HasSuffix(s, "-security") {
				security = true
				break
			}
		}
		out.Pending++
		if security {
			out.Security++
		}
		if len(out.Packages) < 500 {
			out.Packages = append(out.Packages, upgrade{limit(m[1], 255), limit(m[3], 255), security})
		}
	}
	return out
}
func notifier(text string) (pending, security int) {
	pending = -1
	for line := range strings.SplitSeq(text, "\n") {
		n, err := strconv.Atoi(firstInteger.FindString(line))
		if err != nil || strings.Contains(line, "additional") {
			continue
		}
		if strings.Contains(line, "can be applied") || strings.Contains(line, "can be installed") || strings.Contains(line, "can be updated") {
			if pending < 0 {
				pending = n
			}
		} else if strings.Contains(line, "security update") {
			security += n
		}
	}
	return
}
func updates(ctx context.Context, s State, result map[string]any) {
	const path = "/var/lib/update-notifier/updates-available"
	pending, security := notifier(read(path))
	if pending >= 0 {
		result["updates_pending"] = pending
		result["updates_security"] = security
	}
	if pending == 0 {
		return
	}
	stamp := int64(0)
	for _, p := range []string{path, "/var/lib/apt/lists", "/var/lib/dpkg/status"} {
		if info, err := os.Stat(p); err == nil {
			stamp = max(stamp, info.ModTime().Unix())
			if p == path {
				break
			}
		}
	}
	cache := get[updateCache](s, "upgradable")
	if cache.Stamp != stamp || stamp == 0 || cache.Summary.Packages == nil {
		files, _ := filepath.Glob("/var/lib/apt/lists/*_Packages*")
		if len(files) == 0 || !exists("/usr/bin/apt") {
			return
		}
		task, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		cmd := exec.CommandContext(task, "/usr/bin/apt", "list", "--upgradable")
		cmd.Env = []string{"LC_ALL=C", "PATH=/usr/bin:/bin"}
		cmd.WaitDelay = time.Second
		output, err := cmd.Output()
		if err != nil {
			return
		}
		cache = updateCache{stamp, parseUpdates(string(output))}
		if stamp != 0 {
			s.set("upgradable", cache)
		}
	}
	if pending < 0 {
		pending = cache.Summary.Pending
		result["updates_pending"] = pending
		result["updates_security"] = cache.Summary.Security
	}
	if pending > 0 {
		result["update_packages"] = cache.Summary.Packages
	}
}

type Cursor struct {
	Inode  uint64 `json:"inode"`
	Offset int64  `json:"offset"`
}
type Change struct {
	At      string  `json:"at"`
	Action  string  `json:"action"`
	Package string  `json:"package"`
	From    *string `json:"from"`
	To      *string `json:"to"`
	By      *string `json:"by"`
}
type installRun struct {
	start, end, by string
	automatic      bool
}

func aptRuns(path string, compressed bool) []installRun {
	f, err := os.Open(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	var r io.Reader = f
	if compressed {
		z, e := gzip.NewReader(f)
		if e != nil {
			return nil
		}
		defer z.Close()
		r = z
	}
	scan := bufio.NewScanner(io.LimitReader(r, 16<<20))
	scan.Buffer(nil, 2<<20)
	var runs []installRun
	for scan.Scan() {
		k, v, _ := strings.Cut(scan.Text(), ":")
		fields := strings.Fields(v)
		if len(fields) == 0 {
			continue
		}
		if k == "Start-Date" {
			when := strings.Join(fields, " ")
			if _, err := time.Parse(time.DateTime, when); err == nil {
				runs = append(runs, installRun{start: when})
			}
			continue
		}
		if len(runs) == 0 {
			continue
		}
		row := &runs[len(runs)-1]
		switch k {
		case "End-Date":
			row.end = strings.Join(fields, " ")
		case "Commandline":
			row.automatic = filepath.Base(fields[0]) == "unattended-upgrade"
		case "Requested-By":
			row.by = limit(fields[0], 64)
		}
	}
	return runs
}
func actor(runs []installRun, when string) *string {
	for i := len(runs) - 1; i >= 0; i-- {
		r := runs[i]
		if when < r.start {
			continue
		}
		if r.end != "" && when > r.end {
			return nil
		}
		if r.automatic {
			return ptr("unattended-upgrade")
		}
		if r.by != "" {
			return &r.by
		}
		break
	}
	return nil
}

func readChanges(path, history string, cursor *Cursor, zone *time.Location) ([]Change, *Cursor, bool) {
	f, err := os.Open(path)
	if err != nil {
		return nil, nil, cursor != nil
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, true
	}
	inode := info.Sys().(*syscall.Stat_t).Ino
	changes := []Change{}
	if cursor == nil || cursor.Inode == 0 || cursor.Offset < 0 {
		return changes, &Cursor{inode, info.Size()}, false
	}
	remaining := int64(1 << 20)
	incomplete := false
	var runs []installRun
	consume := func(log *os.File, offset, size int64, finished bool) int64 {
		if offset > size {
			offset = 0
		}
		if _, err := log.Seek(offset, io.SeekStart); err != nil {
			incomplete = true
			return offset
		}
		br := bufio.NewReader(io.LimitReader(log, min(remaining, size-offset)))
		for remaining > 0 && len(changes) < 200 {
			line, err := br.ReadString('\n')
			if err != nil && !(err == io.EOF && finished && int64(len(line))+offset == size && line != "") {
				break
			}
			offset += int64(len(line))
			remaining -= int64(len(line))
			fields := strings.Fields(line)
			if len(fields) != 6 || len(fields[3]) > 255 || len(fields[4]) > 255 || len(fields[5]) > 255 {
				continue
			}
			switch fields[2] {
			case "upgrade", "remove", "install", "purge":
			default:
				continue
			}
			local := fields[0] + " " + fields[1]
			at, err := time.ParseInLocation(time.DateTime, local, zone)
			if err != nil {
				continue
			}
			if runs == nil {
				runs = aptRuns(history, false)
				if len(runs) == 0 || local < runs[0].start {
					runs = append(aptRuns(history+".1.gz", true), runs...)
				}
				if runs == nil {
					runs = []installRun{}
				}
			}
			c := Change{At: at.Format("2006-01-02T15:04:05-07:00"), Action: fields[2], Package: fields[3], By: actor(runs, local)}
			if fields[4] != "<none>" {
				c.From = &fields[4]
			}
			if fields[5] != "<none>" {
				c.To = &fields[5]
			}
			if c.Action == "upgrade" && c.From != nil && c.To != nil && compareVersions(*c.To, *c.From) < 0 {
				c.Action = "downgrade"
			}
			changes = append(changes, c)
		}
		return offset
	}
	offset := cursor.Offset
	if cursor.Inode != inode {
		old, e := os.Open(path + ".1")
		if e == nil {
			defer old.Close()
			st, e := old.Stat()
			if e == nil && st.Sys().(*syscall.Stat_t).Ino == cursor.Inode {
				n := consume(old, offset, st.Size(), true)
				if n < st.Size() {
					return changes, &Cursor{cursor.Inode, n}, incomplete
				}
			} else {
				incomplete = true
			}
		} else {
			incomplete = true
		}
		offset = 0
	}
	n := consume(f, offset, info.Size(), false)
	return changes, &Cursor{inode, n}, incomplete
}

func versionParts(v string) (int, string, string) {
	epoch := 0
	if before, after, ok := strings.Cut(v, ":"); ok {
		epoch, _ = strconv.Atoi(before)
		v = after
	}
	if n := strings.LastIndexByte(v, '-'); n >= 0 {
		return epoch, v[:n], v[n+1:]
	}
	return epoch, v, "0"
}
func compareVersions(a, b string) int {
	ae, av, ar := versionParts(a)
	be, bv, br := versionParts(b)
	return cmp.Or(cmp.Compare(ae, be), versionCompare(av, bv), versionCompare(ar, br))
}

// Debian alternates lexical and numeric runs. Tilde sorts even before the empty suffix.
func versionCompare(a, b string) int {
	digit := func(s string) bool { return len(s) > 0 && s[0] >= '0' && s[0] <= '9' }
	order := func(s string) int {
		if len(s) == 0 || digit(s) {
			return 0
		}
		c := s[0]
		if c == '~' {
			return -1
		}
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' {
			return int(c)
		}
		return int(c) + 256
	}
	for a != "" || b != "" {
		for a != "" && !digit(a) || b != "" && !digit(b) {
			if diff := order(a) - order(b); diff != 0 {
				return diff
			}
			a = a[1:]
			b = b[1:]
		}
		a = strings.TrimLeft(a, "0")
		b = strings.TrimLeft(b, "0")
		i := 0
		for digit(a[i:]) && digit(b[i:]) {
			i++
		}
		if digit(a[i:]) {
			return 1
		}
		if digit(b[i:]) {
			return -1
		}
		if diff := strings.Compare(a[:i], b[:i]); diff != 0 {
			return diff
		}
		a = a[i:]
		b = b[i:]
	}
	return 0
}
