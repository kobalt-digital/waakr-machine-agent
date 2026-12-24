package agent

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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

func TestAnUpdateIsHealthyAfterThreeRecordedMinutes(t *testing.T) {
	dir := t.TempDir()
	c := Config{Mode: "user", StateDir: dir}
	put(t, filepath.Join(dir, "state.json"), `{"unknown":{"keep":true},"package_log":{"inode":7,"offset":99}}`)
	s, err := LoadState(dir)
	if err != nil {
		t.Fatal(err)
	}
	if Healthy(c, Version, time.Now().Add(-time.Hour)) {
		t.Fatal("healthy without a recorded minute")
	}
	s.set("go_last_recorded", dateString(time.Now()))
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
	s, err = LoadState(dir)
	if err != nil || get[Cursor](s, "package_log").Offset != 99 || string(s["unknown"]) != `{"keep":true}` {
		t.Fatal("lost state another version wrote")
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

func TestNameServiceFindsAnAccountMissingFromPasswd(t *testing.T) {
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
	if a.name(uid) != expected {
		t.Fatal("account not found")
	}
}
