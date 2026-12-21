package agent

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestRetriesRequireAReceiptFromTheSameInstallation(t *testing.T) {
	for _, tc := range []struct {
		name              string
		confirmed, rotate bool
		elapsed           time.Duration
		want              int
	}{
		{"lost acknowledgement", true, false, time.Second, 2},
		{"no receipt support", false, false, time.Second, 1},
		{"key rotation", true, true, time.Second, 1},
		{"late first attempt", true, false, 48 * time.Second, 1},
		{"different minute", true, false, time.Minute, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var bodies [][]byte
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				b, err := io.ReadAll(req.Body)
				if err != nil {
					t.Error(err)
				}
				mu.Lock()
				defer mu.Unlock()
				bodies = append(bodies, b)
				if len(bodies) == 1 {
					// Simulate a commit followed by a truncated reply.
					fmt.Fprint(w, `{"status":"rec`)
					return
				}
				fmt.Fprint(w, `{"status":"recorded","tick_receipts":true}`)
			}))
			defer receiver.Close()
			at := time.Unix(1_800_000_000, 0).Truncate(time.Minute)
			c := Config{URL: receiver.URL, Mode: "system", Key: "old", StateDir: t.TempDir()}
			s := State{}
			if tc.confirmed {
				s.set("go_receipts_source", c.source())
			}
			if tc.rotate {
				c.Key = "changed"
			}
			if err := s.Save(c.StateDir); err != nil {
				t.Fatal(err)
			}
			r := NewRunner()
			r.collect = fixture
			r.clock = func() time.Time { return at.Add(tc.elapsed) }
			ack, err := r.Tick(t.Context(), c, at, nil)
			mu.Lock()
			defer mu.Unlock()
			if len(bodies) != tc.want || (err == nil) != (tc.want == 2) {
				t.Fatalf("posts=%d, err=%v", len(bodies), err)
			}
			if tc.want == 2 && (ack.Status != "recorded" || !bytes.Equal(bodies[0], bodies[1])) {
				t.Fatal("the retry changed the report")
			}
		})
	}
}

func TestHandoverPreservesStateAndReservesOnlyTheConfirmedMinute(t *testing.T) {
	dir := t.TempDir()
	c := Config{Mode: "user", StateDir: dir}
	original := `{"unknown":{"keep":true},"package_log":{"inode":7,"offset":99}}`
	put(t, filepath.Join(dir, "state.json"), original)
	if MarkHandover(c, "1") == nil {
		t.Fatal("accepted a stale handover")
	}
	lock, err := c.Lock()
	if err != nil {
		t.Fatal(err)
	}
	slot := func() string { return strconv.FormatInt(time.Now().Unix()/60, 10) }
	if MarkHandover(c, slot()) == nil {
		t.Fatal("changed the schedule under a running process")
	}
	lock.Close()
	confirmed := slot()
	if err = MarkHandover(c, confirmed); err != nil {
		t.Fatal(err)
	}
	if ConfirmRestore(c, confirmed) != nil || ConfirmRestore(c, "1") == nil {
		t.Fatal("invalid confirmation for immediate PHP restoration")
	}
	s, err := LoadState(dir)
	if err != nil || string(s["go_sent_slot"]) != confirmed || get[Cursor](s, "package_log").Offset != 99 || string(s["unknown"]) != `{"keep":true}` {
		t.Fatal("lost migration state")
	}
	b, err := os.ReadFile(filepath.Join(dir, "state.before-go.json"))
	if err != nil || string(b) != original {
		t.Fatal("missing original state")
	}
	if Healthy(c, Version, time.Now().Add(-time.Hour)) {
		t.Fatal("a PHP receipt must not confirm Go")
	}
	delete(s, "go_php_slot")
	if s.Save(dir) != nil || ConfirmRestore(c, confirmed) == nil {
		t.Fatal("unconfirmed minute allowed a service stop")
	}
	s.set("go_last_recorded", dateString(time.Now()))
	if s.Save(dir) != nil || ConfirmRestore(c, confirmed) != nil {
		t.Fatal("confirmed minute was refused")
	}
	s.set("go_last_version", Version)
	for n := 1; n <= 3; n++ {
		s.set("go_streak", n)
		if err = s.Save(dir); err != nil {
			t.Fatal(err)
		}
		if Healthy(c, Version, time.Now().Add(-time.Minute)) != (n == 3) || Healthy(c, "different", time.Now().Add(-time.Minute)) || Healthy(c, Version, time.Now().Add(time.Hour)) {
			t.Fatal("unsafe health check")
		}
	}
}

func TestPreflightNeverReplacesUnexpectedState(t *testing.T) {
	dir := t.TempDir()
	if err := checkState(filepath.Join(dir, "new-state")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "new-state")); !os.IsNotExist(err) {
		t.Fatal("preflight mutated the file system")
	}
	put(t, filepath.Join(dir, "unrelated"), "unrelated")
	if err := os.Symlink(filepath.Join(dir, "unrelated"), filepath.Join(dir, "state.json")); err != nil {
		t.Fatal(err)
	}
	if checkState(dir) == nil {
		t.Fatal("accepted linked state")
	}
}

func TestNameServiceKeepsTheLocalInventorySeparate(t *testing.T) {
	if !exists("/usr/bin/getent") {
		t.Skip("no host name service tool")
	}
	uid := os.Geteuid()
	local := parseAccounts(read("/etc/passwd"))
	expected := local.names[uid]
	if expected == "" {
		t.Skip("account absent from local passwd")
	}
	a := parseAccounts("")
	a.resolve(t.Context(), []int{uid, uid, -1})
	if a.name(uid) != expected || len(a.local) != 0 {
		t.Fatal("looked up account crossed into the inventory")
	}
}
