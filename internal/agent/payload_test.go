package agent

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// fields lists every key a struct can send, those it often leaves out too.
func fields(value any) []string {
	var names []string
	for field := range reflect.TypeOf(value).Fields() {
		name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

func keys(value any) []string {
	object, _ := value.(map[string]any)
	return slices.Sorted(maps.Keys(object))
}

// docs/payload.md promises that the example shows every key a report can
// have. A new key has to be added there, and so to the documentation.
func TestReportHasExactlyTheDocumentedKeys(t *testing.T) {
	raw, err := os.ReadFile("../../contract/tick-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var example map[string]any
	if err = json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	at := func(path ...any) any {
		var value any = example
		for _, step := range path {
			if index, ok := step.(int); ok {
				value = value.([]any)[index]
			} else {
				value = value.(map[string]any)[step.(string)]
			}
		}
		return value
	}
	same := func(name string, actual, documented []string) {
		t.Helper()
		if !slices.Equal(actual, documented) {
			t.Errorf("%s sends %v, documented is %v", name, actual, documented)
		}
	}
	for name, pair := range map[string][2]any{
		"processes":       {ProcessReport{}, at("processes")},
		"users":           {userStats{}, at("processes", "users", 0)},
		"names":           {group{}, at("processes", "users", 0, "names", 0)},
		"disks":           {Disk{}, at("signals", "disks", 0)},
		"update_packages": {upgrade{}, at("host", "update_packages", 0)},
		"package_changes": {Change{}, at("host", "package_changes", 0)},
		"oom_kill_events": {OOM{}, at("oom_kill_events", 0)},
		"connectivity":    {gap{}, at("connectivity")},
		"services":        {Service{}, at("services", 0)},
		"machine_summary": {Statistic{}, at("machine_summary", "ram")},
	} {
		same(name, fields(pair[0]), keys(pair[1]))
	}

	dir := t.TempDir()
	now := time.Now()
	history := NewHistory()
	history.add(now.Truncate(time.Minute).Add(-time.Second), map[string]int64{"ram": 1})
	c := Config{Mode: "system", StateDir: dir, File: filepath.Join(dir, "config.json")}
	pending, err := NewRunner().prepare(t.Context(), c, State{}, now, history)
	if err != nil {
		t.Fatal(err)
	}
	var report map[string]any
	if err = json.Unmarshal(pending.Payload, &report); err != nil {
		t.Fatal(err)
	}
	same("report", keys(report), keys(example))
	same("host", keys(report["host"]), keys(example["host"]))

	// What this machine does not offer is left out, so look for extra keys.
	within := func(name string, actual, documented []string) {
		t.Helper()
		for _, key := range actual {
			if !slices.Contains(documented, key) {
				t.Errorf("%s sends %s, which is not documented", name, key)
			}
		}
	}
	sent := report["signals"].(map[string]any)
	within("signals", keys(sent), keys(at("signals")))
	for _, name := range []string{"load", "memory", "cpu", "pressure", "disk"} {
		within(name, keys(sent[name]), keys(at("signals", name)))
	}
}

func TestReadingsHaveOnlyDocumentedNames(t *testing.T) {
	raw, err := os.ReadFile("../../contract/tick-v1.json")
	if err != nil {
		t.Fatal(err)
	}
	var example struct {
		Summary map[string]any `json:"machine_summary"`
	}
	if err = json.Unmarshal(raw, &example); err != nil {
		t.Fatal(err)
	}
	history := NewHistory()
	done := make(chan struct{})
	go history.sample(done, true)
	time.Sleep(2600 * time.Millisecond)
	close(done)
	points := history.after(0, time.Now())
	if len(points) < 3 {
		t.Fatal("expected a reading each second, got", len(points))
	}
	for _, point := range points {
		for name := range point.Values {
			if example.Summary[name] == nil {
				t.Errorf("a reading has %s, which is not documented", name)
			}
		}
	}
}
