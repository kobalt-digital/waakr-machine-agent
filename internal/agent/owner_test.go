package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// What the owner leaves out never reaches the report, and what happened
// meanwhile is not sent afterwards.
func TestSkippedPartsAreNotSent(t *testing.T) {
	dir := t.TempDir()
	put(t, filepath.Join(dir, "oom-kills.jsonl"), fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"%d","MESSAGE":"Out of memory: Killed process 12 (shop) total-vm:1kB, anon-rss:1kB, file-rss:0kB, shmem-rss:0kB, UID:1"}`+"\n", time.Now().Add(-time.Hour).UnixMicro()))
	report := func(state State, skip ...string) map[string]any {
		t.Helper()
		c := Config{Mode: "system", StateDir: dir, File: filepath.Join(dir, "config.json"), Skip: skip}
		delete(state, "go_sent_slot")
		pending, err := NewRunner().prepare(t.Context(), c, state, time.Now(), NewHistory())
		if err != nil {
			t.Fatal(err)
		}
		var body map[string]any
		if err = json.Unmarshal(pending.Payload, &body); err != nil {
			t.Fatal(err)
		}
		return body
	}

	everything := report(State{})
	if everything["processes"] == nil || len(everything["oom_kill_events"].([]any)) != 1 || everything["live_capable"] != true {
		t.Fatal("the comparison needs a report with every part")
	}

	state := State{}
	state.set("package_log", Cursor{Inode: 1, Offset: 1})
	state.set("processes", Snapshot{TakenAt: 1})
	nothing := report(state, parts...)
	host := nothing["host"].(map[string]any)
	if nothing["processes"] != nil || nothing["services"] != nil || len(nothing["oom_kill_events"].([]any)) != 0 || nothing["live_capable"] != false ||
		host["package_changes"] != nil || host["update_packages"] != nil || host["reboot_packages"] != nil {
		t.Fatal("a skipped part is in the report", nothing)
	}
	if nothing["signals"].(map[string]any)["memory"] == nil || host["uptime_seconds"] == nil {
		t.Fatal("the readings of the machine are gone as well")
	}
	if state["package_log"] != nil || state["processes"] != nil {
		t.Fatal("kept a position to send from later")
	}
}

func TestOnlyKnownPartsCanBeSkipped(t *testing.T) {
	file := filepath.Join(t.TempDir(), "config.json")
	for content, valid := range map[string]bool{
		`"skip":["processes","live"]`: true,
		`"skip":[]`:                   true,
		`"updates":false`:             true,
		`"skip":["proceses"]`:         false,
		`"skip":"processes"`:          false,
		`"updates":"no"`:              false,
	} {
		put(t, file, `{"url":"https://waakr.example","key":"fixture",`+content+`}`)
		c, err := LoadConfig(file)
		if (err == nil) != valid {
			t.Errorf("%s: %v", content, err)
		}
		if valid && c.AutomaticUpdates() != !strings.Contains(content, "updates") {
			t.Errorf("%s: wrong choice for updates", content)
		}
	}
}

// The setting works without a restart, also when the live connection is open.
func TestSkippingLiveNeedsNoRestart(t *testing.T) {
	dir := t.TempDir()
	tickets := make(chan struct{}, 8)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/machine/live-sessions" {
			tickets <- struct{}{}
			http.Error(w, "", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, `{"status":"recorded","machine_live":true}`)
	}))
	defer srv.Close()
	file := filepath.Join(dir, "config.json")
	put(t, file, fmt.Sprintf(`{"url":%q,"key":"fixture","mode":"user","state_dir":%q,"skip":["live"]}`, srv.URL, dir))
	c, err := LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	r := NewRunner()
	r.collect = fixture
	ctx, cancel := context.WithTimeout(t.Context(), 700*time.Millisecond)
	defer cancel()
	if err = r.Run(ctx, c, false); err != nil {
		t.Fatal(err)
	}
	if len(tickets) != 0 {
		t.Fatal("asked for a live connection the owner does not want")
	}
}

func TestDoctorShowsTheChoicesAndTheLastUpdate(t *testing.T) {
	dir := t.TempDir()
	off := false
	c := Config{Mode: "user", StateDir: dir, File: filepath.Join(dir, "config.json"), Skip: []string{SkipProcesses}, Updates: &off}
	for result, expected := range map[error]string{
		nil: " ok\n",
		errors.New("machine release returned HTTP 404"): " failed, machine release returned HTTP 404\n",
	} {
		if err := RecordUpdate(c, result); err != nil {
			t.Fatal(err)
		}
		var output bytes.Buffer
		_ = Doctor(c, &output)
		for _, line := range []string{"Left out processes\n", "Automatic updates off\n", expected} {
			if !strings.Contains(output.String(), line) {
				t.Errorf("doctor does not show %q in %s", line, output.String())
			}
		}
	}
	if info, err := os.Stat(filepath.Join(dir, updateStatus)); err != nil || info.Mode().Perm() != 0600 {
		t.Fatal(info, err)
	}
}

// A kill from before the first report with this on again stays on the machine.
func TestKillsOfBeforeAreNotSentAfterwards(t *testing.T) {
	dir := t.TempDir()
	c := Config{Mode: "system", StateDir: dir, File: filepath.Join(dir, "config.json"), Skip: []string{SkipKilled}}
	now := time.Now()
	list := ""
	for pid, at := range []time.Duration{-time.Hour, time.Minute, 3 * time.Minute} {
		list = fmt.Sprintf(`{"__REALTIME_TIMESTAMP":"%d","MESSAGE":"Out of memory: Killed process %d (shop) total-vm:1kB, anon-rss:1kB, file-rss:0kB, shmem-rss:0kB, UID:1"}`+"\n", now.Add(at).UnixMicro(), pid+1) + list
	}
	put(t, filepath.Join(dir, "oom-kills.jsonl"), list)
	state := State{}
	sent := func(at time.Duration) (pids []int64) {
		for _, event := range collect(t.Context(), c, state, now.Add(at)).body["oom_kill_events"].([]OOM) {
			pids = append(pids, event.PID)
		}
		return pids
	}
	if pids := sent(0); len(pids) != 0 {
		t.Fatal("sent while it is off", pids)
	}
	c.Skip = nil
	if pids := sent(2 * time.Minute); len(pids) != 0 {
		t.Fatal("sent a kill of before", pids)
	}
	if pids := sent(4 * time.Minute); len(pids) != 1 || pids[0] != 3 {
		t.Fatal("expected only the kill of afterwards", pids)
	}
	state = State{}
	if pids := sent(4 * time.Minute); len(pids) != 3 {
		t.Fatal("a machine that never turned it off sends all of the last day", pids)
	}
}

// A report made before a new choice is not sent again after it.
func TestAWaitingReportFollowsANewChoice(t *testing.T) {
	c := Config{URL: "https://waakr.example", Key: "fixture", StateDir: t.TempDir()}
	state := State{}
	state.set("go_receipts_source", c.source())
	r := NewRunner()
	r.collect = fixture
	now := time.Now()
	if _, err := r.prepare(t.Context(), c, state, now, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := r.prepare(t.Context(), c, state, now, nil); err != nil {
		t.Fatal("the same choice can send it again", err)
	}
	c.Skip = []string{SkipProcesses}
	if _, err := r.prepare(t.Context(), c, state, now, nil); err == nil || state["go_pending"] != nil {
		t.Fatal("kept a report the owner no longer wants to send")
	}
	if _, err := r.prepare(t.Context(), c, state, now.Add(time.Minute), nil); err != nil {
		t.Fatal(err)
	}
}

func TestDoctorNamesUnknownSettings(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	put(t, file, fmt.Sprintf(`{"url":"https://waakr.example","key":"fixture","mode":"user","state_dir":%q,"skips":["processes"],"update":false}`, dir))
	c, err := LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	var output bytes.Buffer
	_ = Doctor(c, &output)
	if !strings.Contains(output.String(), "Unknown settings skips, update\n") {
		t.Fatal(output.String())
	}
	put(t, file, `{"url":"https://waakr.example","key":"fixture-secret","skip":"processes"}`)
	if _, err = LoadConfig(file); err == nil || !strings.Contains(err.Error(), "skip") || strings.Contains(err.Error(), "fixture-secret") {
		t.Fatal("the error has to name the setting and never the key", err)
	}
}

func TestLiveUsesOnlyAProxyItCanSpeakTo(t *testing.T) {
	// The environment is read once per process, so ask in another one.
	if target := os.Getenv("WAAKR_TEST_PROXY"); target != "" {
		request := httptest.NewRequest(http.MethodGet, "https://live.waakr.example/", nil)
		proxy, err := liveProxy(request)
		if err != nil || fmt.Sprint(proxy) != target {
			t.Fatal(proxy, err)
		}
		return
	}
	for address, expected := range map[string]string{
		"http://proxy.example:3128":   "http://proxy.example:3128",
		"socks5://proxy.example:1080": "socks5://proxy.example:1080",
		"https://proxy.example:3129":  "<nil>",
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestLiveUsesOnlyAProxyItCanSpeakTo$")
		cmd.Env = append(os.Environ(), "HTTPS_PROXY="+address, "WAAKR_TEST_PROXY="+expected)
		if output, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s: %s", address, output)
		}
	}
}
