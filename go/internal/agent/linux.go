package agent

import (
	"context"
	"io"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func ptr[T any](v T) *T { return &v }
func readLimit(path string, limit int64) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit))
	if err != nil {
		return ""
	}
	return string(b)
}
func read(path string) string { return readLimit(path, 4<<20) }
func exists(p string) bool    { _, err := os.Stat(p); return err == nil }
func numberLines(text string) map[string]int64 {
	result := map[string]int64{}
	for line := range strings.SplitSeq(text, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 {
			continue
		}
		v, err := strconv.ParseInt(fields[1], 10, 64)
		if err == nil && v >= 0 {
			result[strings.TrimSuffix(fields[0], ":")] = v
		}
	}
	return result
}

// readProcPrefix reads the leading fields of small Linux pseudo-files in
// one system call. The caller supplies the same scratch buffer for a whole
// process table. Never use this for files whose tail is needed.
func readProcPrefix(path string, buf []byte) string {
	fd, err := syscall.Open(path, syscall.O_CLOEXEC|syscall.O_RDONLY, 0)
	if err != nil {
		return ""
	}
	defer syscall.Close(fd)
	n, err := syscall.Read(fd, buf)
	if err != nil || n <= 0 {
		return ""
	}
	return string(buf[:n])
}

func kb(text, key string) (int64, bool) {
	_, rest, ok := strings.Cut(text, key+":")
	if !ok {
		return 0, false
	}
	line, _, _ := strings.Cut(rest, "\n")
	v, err := strconv.ParseInt(strings.TrimSpace(strings.TrimSuffix(line, "kB")), 10, 64)
	return v, err == nil && v >= 0 && v <= math.MaxInt64/1024
}

func memory(text string) map[string]int64 {
	values := make(map[string]int64, 4)
	for _, key := range []string{"MemTotal", "MemAvailable", "SwapTotal", "SwapFree"} {
		v, ok := kb(text, key)
		if !ok {
			return nil
		}
		values[key] = v
	}
	if values["MemTotal"] <= 0 || values["MemAvailable"] > values["MemTotal"] || values["SwapFree"] > values["SwapTotal"] {
		return nil
	}
	return map[string]int64{"total_bytes": values["MemTotal"] * 1024, "available_bytes": values["MemAvailable"] * 1024, "swap_used_bytes": (values["SwapTotal"] - values["SwapFree"]) * 1024}
}

var cpuFields = []string{"user", "nice", "system", "idle", "iowait", "irq", "softirq", "steal"}

func cpuTimes(text string) map[string]int64 {
	line, _, _ := strings.Cut(text, "\n")
	fields := strings.Fields(line)
	if len(fields) < 9 || fields[0] != "cpu" {
		return nil
	}
	cpu := map[string]int64{}
	for i, k := range cpuFields {
		v, err := strconv.ParseInt(fields[i+1], 10, 64)
		if err != nil || v < 0 {
			return nil
		}
		cpu[k] = v
	}
	return cpu
}

func loadAverage(text string) map[string]float64 {
	f := strings.Fields(text)
	if len(f) < 3 {
		return nil
	}
	out := map[string]float64{}
	for i, k := range []string{"1m", "5m", "15m"} {
		v, err := strconv.ParseFloat(f[i], 64)
		if err != nil || v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
			return nil
		}
		out[k] = v
	}
	return out
}
func pressure(proc string) map[string]*float64 {
	result := map[string]*float64{}
	found := false
	for _, resource := range []string{"cpu", "io", "memory"} {
		result[resource+"_some"] = nil
		if resource != "cpu" {
			result[resource+"_full"] = nil
		}
		for line := range strings.SplitSeq(read(proc+"/pressure/"+resource), "\n") {
			f := strings.Fields(line)
			if len(f) == 0 {
				continue
			}
			k := resource + "_" + f[0]
			if _, ok := result[k]; !ok {
				continue
			}
			for _, s := range f[1:] {
				if t, ok := strings.CutPrefix(s, "avg60="); ok {
					if v, err := strconv.ParseFloat(t, 64); err == nil && v >= 0 && v <= 100 {
						result[k] = &v
						found = true
					}
				}
			}
		}
	}
	if !found {
		return nil
	}
	return result
}

type Disk struct {
	Mount  string  `json:"mount,omitempty"`
	Type   string  `json:"type,omitempty"`
	Free   uint64  `json:"free_bytes"`
	Total  uint64  `json:"total_bytes"`
	Inodes *uint64 `json:"inodes_total"`
	Unused *uint64 `json:"inodes_free"`
}

func disk(path string) *Disk {
	var stat syscall.Statfs_t
	if syscall.Statfs(path, &stat) != nil || stat.Blocks == 0 {
		return nil
	}
	d := Disk{Free: stat.Bavail * uint64(stat.Bsize), Total: stat.Blocks * uint64(stat.Bsize)}
	if stat.Files > 0 {
		d.Inodes = &stat.Files
		d.Unused = &stat.Ffree
	}
	return &d
}
func mounts(text string) []Disk {
	byDevice := map[string]Disk{}
	for line := range strings.SplitSeq(text, "\n") {
		f := strings.Fields(line)
		if len(f) < 3 || !slices.Contains([]string{"ext2", "ext3", "ext4", "xfs", "btrfs", "zfs", "f2fs", "jfs", "reiserfs", "bcachefs"}, f[2]) {
			continue
		}
		mount := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\134`, `\`).Replace(f[1])
		if !filepath.IsAbs(mount) || len(mount) > 255 {
			continue
		}
		if old, ok := byDevice[f[0]]; !ok || len(mount) < len(old.Mount) {
			byDevice[f[0]] = Disk{Mount: mount, Type: f[2]}
		}
	}
	disks := make([]Disk, 0, len(byDevice))
	for _, d := range byDevice {
		disks = append(disks, d)
	}
	slices.SortFunc(disks, func(a, b Disk) int { return strings.Compare(a.Mount, b.Mount) })
	return disks[:min(len(disks), 32)]
}

func signals(proc, base string, system bool) map[string]any {
	result := map[string]any{}
	if mem := memory(read(proc + "/meminfo")); mem != nil {
		values := numberLines(read(proc + "/vmstat"))
		for from, to := range map[string]string{"oom_kill": "oom_kills", "pswpin": "swap_in_pages", "pswpout": "swap_out_pages"} {
			if v, ok := values[from]; ok {
				mem[to] = v
			}
		}
		result["memory"] = mem
	}
	if load := loadAverage(read(proc + "/loadavg")); load != nil {
		result["load"] = load
	}
	if cpu := cpuTimes(read(proc + "/stat")); cpu != nil {
		result["cpu"] = cpu
	}
	if psi := pressure(proc); psi != nil {
		result["pressure"] = psi
	}
	if root := disk(base); root != nil {
		result["disk"] = root
	}
	if system {
		var disks []Disk
		for _, mount := range mounts(read(proc + "/mounts")) {
			if d := disk(mount.Mount); d != nil {
				d.Mount = mount.Mount
				d.Type = mount.Type
				disks = append(disks, *d)
			}
		}
		if len(disks) > 0 {
			result["disks"] = disks
		}
	}
	return result
}

var machineID = regexp.MustCompile("^[0-9a-f]{32}$")
var bootID = regexp.MustCompile("^[0-9a-f-]{1,64}$")

func ifValue(s string) any {
	if s == "" {
		return nil
	}
	return s
}
func release(path string) map[string]string {
	result := map[string]string{}
	for line := range strings.SplitSeq(read(path), "\n") {
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		if unquoted, e := strconv.Unquote(v); e == nil {
			v = unquoted
		} else {
			v = strings.Trim(v, "'\"")
		}
		result[k] = v
	}
	return result
}
func identity(proc string, osInfo map[string]string) map[string]any {
	values := map[string]any{"machine_id": nil, "cores": nil, "os_name": ifValue(limit(osInfo["PRETTY_NAME"], 100)), "kernel": ifValue(limit(read(proc+"/sys/kernel/osrelease"), 100))}
	for _, p := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		id := strings.ToLower(strings.TrimSpace(read(p)))
		if machineID.MatchString(id) {
			values["machine_id"] = id
			break
		}
	}
	cores := 0
	for line := range strings.SplitSeq(read(proc+"/stat"), "\n") {
		if len(line) > 3 && strings.HasPrefix(line, "cpu") && line[3] >= '0' && line[3] <= '9' {
			cores++
		}
	}
	if cores > 0 {
		values["cores"] = cores
	}
	return values
}

func uptime(proc string) float64 {
	s, _, _ := strings.Cut(read(proc+"/uptime"), " ")
	v, _ := strconv.ParseFloat(s, 64)
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return v
}

func host(ctx context.Context, s State, osInfo map[string]string, up float64) map[string]any {
	result := map[string]any{"uptime_seconds": nil, "boot_id": nil, "reboot_required": nil, "reboot_packages": nil, "updates_pending": nil, "updates_security": nil, "update_packages": nil, "package_changes": nil}
	if up > 0 {
		result["uptime_seconds"] = int64(up)
	}
	if boot := strings.TrimSpace(read("/proc/sys/kernel/random/boot_id")); bootID.MatchString(boot) {
		result["boot_id"] = boot
	}
	for _, platform := range strings.Fields(osInfo["ID"] + " " + osInfo["ID_LIKE"]) {
		if (platform == "debian" || platform == "ubuntu") && exists("/var/run") {
			result["reboot_required"] = exists("/var/run/reboot-required")
		}
	}
	if exists("/var/run/reboot-required.pkgs") {
		packages := []string{}
		for line := range strings.SplitSeq(read("/var/run/reboot-required.pkgs"), "\n") {
			if p := limit(line, 100); p != "" && !slices.Contains(packages, p) {
				packages = append(packages, p)
			}
			if len(packages) == 50 {
				break
			}
		}
		result["reboot_packages"] = packages
	}
	updates(ctx, s, result)
	return result
}

func dateString(t time.Time) string { return t.UTC().Format(time.RFC3339) }
