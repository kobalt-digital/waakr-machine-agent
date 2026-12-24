package agent

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func put(t *testing.T, path, data string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}
func TestLinuxReadingsContract(t *testing.T) {
	b, e := os.ReadFile("../../contract/linux.json")
	if e != nil {
		t.Fatal(e)
	}
	var f struct {
		Meminfo, Stat, Passwd, Apt string
		CPU, Memory                map[string]int64
		Names                      [][3]string
		Previous                   Snapshot
		Processes                  []Process
		Report                     ProcessReport
		Updates                    summary
	}
	if e = json.Unmarshal(b, &f); e != nil {
		t.Fatal(e)
	}
	if !reflect.DeepEqual(cpuTimes(f.Stat), f.CPU) || !reflect.DeepEqual(memory(f.Meminfo), f.Memory) || !reflect.DeepEqual(parseUpdates(f.Apt), f.Updates) {
		t.Fatal("Linux readings differ from the contract")
	}
	for _, row := range f.Names {
		if got := normalized(row[0], row[1]); got != row[2] {
			t.Errorf("%s != %s", got, row[2])
		}
	}
	got, snapshot := report(f.Processes, &f.Previous, time.Unix(1000, 0), 5000, parseAccounts(f.Passwd), true, "shop", []string{"idle"}, []Watch{{"shop", "redis-server"}})
	if !reflect.DeepEqual(got, f.Report) {
		v, _ := json.Marshal(got)
		t.Fatalf("process report %s", v)
	}
	if snapshot.Ticks["6:495000"] != 200 {
		t.Fatal("reused pid")
	}
	limited, _ := report(f.Processes, &f.Previous, time.Unix(1000, 0), 42, parseAccounts(f.Passwd), false, "shop", []string{"idle"}, nil)
	if limited.Scope != "user" || limited.Total != nil || len(limited.Users) != 1 || limited.Users[0].CPU != nil {
		t.Fatal("reboot or restricted process view")
	}
}
func TestConfigAndLock(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("HOME", dir)
	f := filepath.Join(dir, ".config/pingpong-machine/config.json")
	put(t, f, `{"url":"https://custom.example/base/","key":"fixture"}`)
	t.Setenv("WAAKR_MACHINE_CONFIG", "")
	t.Setenv("PINGPONG_MACHINE_CONFIG", f)
	c, e := LoadConfig("")
	if e != nil || c.StateDir != dir+"/.local/state/pingpong-machine" || c.URL != "https://custom.example/base" || c.Mode != "user" {
		t.Fatal(e)
	}
	other := dir + "/different.json"
	t.Setenv("WAAKR_MACHINE_CONFIG", other)
	for _, u := range []string{"http://custom.example", "https://user:pass@bad.example", "https://bad.example/x?secret=x", "https://"} {
		put(t, other, fmt.Sprintf(`{"url":%q,"key":"fixture"}`, u))
		if _, e = LoadConfig(""); e == nil {
			t.Fatal("accepted invalid URL")
		}
	}
	put(t, other, fmt.Sprintf(`{"url":"https://waakr.example","key":"fixture","state_dir":%q,"mode":"system"}`, dir))
	c, e = LoadConfig("")
	if e != nil || c.StateDir != dir || c.Mode != "system" {
		t.Fatal("override", e)
	}
	lock, e := c.Lock()
	if e != nil {
		t.Fatal(e)
	}
	defer lock.Close()
	if _, e = c.Lock(); e == nil {
		t.Fatal("second agent acquired lock")
	}
	put(t, dir+"/state.json", `{"extension":9007199254740993,"processes":{"taken_at":1,"ticks":[]}}`)
	s, e := LoadState(dir)
	if e != nil {
		t.Fatal(e)
	}
	s.set("watch_users", []string{"alice"})
	if e = s.Save(dir); e != nil {
		t.Fatal(e)
	}
	if !strings.Contains(read(dir+"/state.json"), "9007199254740993") {
		t.Fatal("state was rounded")
	}
	put(t, dir+"/state.json", "{")
	if _, e = LoadState(dir); e == nil {
		t.Fatal("unreadable state overwritten")
	}
}
func TestPackageRotation(t *testing.T) {
	dir := t.TempDir()
	log := dir + "/dpkg.log"
	history := dir + "/history.log"
	put(t, history, "Start-Date: 2026-01-01  09:00:00\nRequested-By: forge (101)\nEnd-Date: 2026-01-01 09:30:00\n")
	put(t, log, "2026-01-01 08:00:00 install ignored <none> 1\n")
	changes, first, _ := readChanges(log, history, nil, time.UTC)
	if len(changes) != 0 || first == nil {
		t.Fatal("first start should begin at end")
	}
	put(t, log, read(log)+"2026-01-01 09:01:00 upgrade abc:amd64 2:1 1:4\n")
	if e := os.Rename(log, log+".1"); e != nil {
		t.Fatal(e)
	}
	put(t, log, "2026-01-01 09:01:01 install def <none> 2\n2026-01-01 09:01:03 purge partial 3 <none>")
	changes, next, gap := readChanges(log, history, first, time.UTC)
	if gap || len(changes) != 2 || changes[0].Action != "downgrade" || changes[0].By == nil || *changes[0].By != "forge" || changes[1].From != nil || changes[0].At != "2026-01-01T09:01:00+00:00" {
		t.Fatal(changes)
	}
	put(t, log, read(log)+"\n"+strings.Repeat("2026-01-01 09:01:04 install xyz <none> 4\n", 200))
	changes, last, _ := readChanges(log, history, next, time.UTC)
	if len(changes) != 200 || changes[0].Action != "purge" {
		t.Fatal(len(changes))
	}
	changes, _, _ = readChanges(log, history, last, time.UTC)
	if len(changes) != 1 {
		t.Fatal(len(changes))
	}
}
func TestVersionOrder(t *testing.T) {
	for _, pair := range [][2]string{{"1.0~rc1", "1.0"}, {"1.9", "1.10"}, {"1:9", "2:1"}, {"1.0-1ubuntu1", "1.0-1ubuntu2"}, {"1.0a", "1.0+"}} {
		if compareVersions(pair[0], pair[1]) >= 0 || compareVersions(pair[1], pair[0]) <= 0 {
			t.Fatal(pair)
		}
	}
	if compareVersions("1.01", "1.1-0") != 0 {
		t.Fatal("leading zero")
	}
}
func TestKernelEvents(t *testing.T) {
	path := t.TempDir() + "/oom-kills.jsonl"
	line := `{"__REALTIME_TIMESTAMP":"123456789012","MESSAGE":"Memory cgroup out of memory: Killed process 123 (php) total-vm:12kB, anon-rss:3kB, file-rss:5kB, shmem-rss:4kB, UID:501"}` + "\n"
	put(t, path, line+line+"bad\n")
	got := oom(path, time.Unix(123457, 0))
	if len(got) != 1 || got[0].Scope != "cgroup" || got[0].RSS != 12288 || val(got[0].UID) != 501 || len(oom(path, time.Unix(223457, 0))) != 0 {
		t.Fatalf("%+v", got)
	}
}
func TestDisks(t *testing.T) {
	disks := mounts("/dev/a /long ext4 rw\n/dev/a / ext4 rw\nsysfs /sys sysfs rw\n/dev/b /work\\040dir xfs rw\nnfs /mnt nfs rw\n")
	if len(disks) != 2 || disks[0].Mount != "/" || disks[1].Mount != "/work dir" {
		t.Fatal(disks)
	}
}
