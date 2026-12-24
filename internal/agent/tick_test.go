package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func fixture(_ context.Context, c Config, s State, now time.Time) collection {
	return collection{body: map[string]any{"unix_user": "shop", "mode": c.Mode, "sent_at": dateString(now), "connectivity": get[*gap](s, "unreachable")}, next: &Cursor{2, 30}}
}
func TestTickConfirmation(t *testing.T) {
	for _, test := range []struct {
		status           int
		body             string
		accepted, failed bool
		reason           string
	}{
		{200, `{"status":"paused","machine_live":true}`, false, false, ""},
		{200, `{"status":"recorded","watch_users":["shop","shop"],"watch_processes":[{"user":"shop","process":"php-fpm"}]}`, true, false, ""},
		{200, `{"status":"other"}`, false, true, ""},
		{401, "", false, true, ""}, {429, "", false, true, "rate_limited"}, {503, "", false, true, "http_5xx"},
	} {
		t.Run(fmt.Sprint(test.status, test.accepted, test.failed), func(t *testing.T) {
			now := time.Now()
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path != "/custom/api/machine/tick" || r.Header.Get("Authorization") != "Bearer fixture" {
					t.Error("wrong endpoint")
				}
				w.WriteHeader(test.status)
				fmt.Fprint(w, test.body)
			}))
			defer srv.Close()
			c := Config{URL: srv.URL + "/custom", Key: "fixture", Mode: "system", StateDir: t.TempDir()}
			put(t, c.StateDir+"/state.json", `{"package_log":{"inode":2,"offset":20}}`)
			r := NewRunner()
			r.collect = fixture
			ack, e := r.Tick(t.Context(), c, now, nil)
			if (e != nil) != test.failed || ack.Live {
				t.Fatal(e)
			}
			s, e := LoadState(c.StateDir)
			if e != nil {
				t.Fatal(e)
			}
			if (get[Cursor](s, "package_log").Offset == 30) != test.accepted {
				t.Fatal("unconfirmed changes consumed")
			}
			if actual := get[gap](s, "unreachable").Error; actual != test.reason {
				t.Errorf("%s != %s", actual, test.reason)
			}
			if test.accepted && (len(get[[]string](s, "watch_users")) != 1 || len(get[[]Watch](s, "watch_processes")) != 1) {
				t.Error("watch rules")
			}
			if _, e = r.Tick(t.Context(), c, now, nil); e == nil {
				t.Error("duplicate local tick")
			}
		})
	}
}
func TestNoRedirect(t *testing.T) {
	var seen atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if seen.Add(1) == 1 {
			http.Redirect(w, r, "/other", 307)
		}
	}))
	defer srv.Close()
	r := NewRunner()
	r.collect = fixture
	_, e := r.Tick(t.Context(), Config{URL: srv.URL, Key: "fixture", StateDir: t.TempDir()}, time.Now(), nil)
	if e == nil || seen.Load() != 1 {
		t.Fatal("redirect followed")
	}
}
func TestSystemReportHoldsNoListOfAccounts(t *testing.T) {
	dir := t.TempDir()
	data := collect(t.Context(), Config{Mode: "system", StateDir: dir, File: dir + "/config.json"}, State{}, time.Now())
	if _, ok := data.body["unix_users"]; ok || data.body["mode"] != "system" {
		t.Fatal("the report names every account")
	}
}

func TestActualMachineAgainstIsolatedReceiver(t *testing.T) {
	if testing.Short() {
		t.Skip("reads real Linux counters")
	}
	var recorded atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		if e := json.NewDecoder(r.Body).Decode(&m); e != nil {
			t.Error(e)
			return
		}
		for _, field := range []string{"signals", "host", "server", "processes", "tick_id", "agent_runtime", "unix_user", "machine_id", "cores", "oom_kill_events"} {
			if _, ok := m[field]; !ok {
				t.Errorf("missing %s", field)
			}
		}
		if m["mode"] != "user" || m["live_capable"] != false {
			t.Error("unexpected system fields")
		}
		b, _ := json.Marshal(m["processes"])
		if strings.Contains(string(b), "secret=hidden") {
			t.Error("unexpected command arguments")
		}
		recorded.Store(true)
		fmt.Fprint(w, `{"status":"recorded"}`)
	}))
	defer srv.Close()
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	put(t, file, fmt.Sprintf(`{"url":%q,"key":"fixture","state_dir":%q,"mode":"user"}`, srv.URL, dir))
	c, e := LoadConfig(file)
	if e != nil {
		t.Fatal(e)
	}
	_, e = NewRunner().Tick(t.Context(), c, time.Now(), nil)
	if e != nil || !recorded.Load() {
		t.Fatal("not recorded", e)
	}
	info, e := os.Stat(dir + "/state.json")
	if e != nil || info.Mode().Perm()&0007 != 0 {
		t.Fatal("state was exposed")
	}
}
