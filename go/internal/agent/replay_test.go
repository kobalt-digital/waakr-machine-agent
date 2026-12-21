package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStdinIsNotAScriptName(t *testing.T) {
	for _, binary := range []string{"node", "python3"} {
		option := map[string]string{"node": "-r", "python3": "-W"}[binary]
		for _, flags := range []string{"", "--\x00", option + "\x00\x00"} {
			if got := normalized(binary, binary+"\x00"+flags+"-\x00PRIVATE_ARGUMENT"); got != binary {
				t.Errorf("%s emitted an argument after stdin", binary)
			}
		}
	}
}

type cancelAfterRead struct {
	io.Reader
	cancel context.CancelFunc
}

func (b cancelAfterRead) Close() error {
	b.cancel()
	return nil
}

type retryThenStop struct {
	cancel context.CancelFunc
	calls  int
}

func (r *retryThenStop) RoundTrip(req *http.Request) (*http.Response, error) {
	req.Body.Close()
	r.calls++
	if r.calls == 1 {
		return &http.Response{StatusCode: 503, Body: http.NoBody}, nil
	}
	reply := strings.NewReader(`{"status":"recorded","tick_receipts":true}`)
	return &http.Response{StatusCode: 200, Body: cancelAfterRead{reply, r.cancel}}, nil
}

func TestCancellationAfterRetryKeepsTheReceipt(t *testing.T) {
	now := time.Now().Truncate(time.Minute)
	c := Config{URL: "https://fixture.example", Mode: "system", Key: "fixture", StateDir: t.TempDir()}
	s := State{}
	s.set("go_receipts_source", c.source())
	if err := s.Save(c.StateDir); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	transport := &retryThenStop{cancel: cancel}
	r := NewRunner()
	r.collect = fixture
	r.clock = func() time.Time { return now }
	r.client.Transport = transport
	ack, err := r.Tick(ctx, c, now, nil)
	if err != nil || ack.Status != "recorded" || ctx.Err() == nil || transport.calls != 2 {
		t.Fatalf("lost acknowledgement after retry: %v", err)
	}
	s, err = LoadState(c.StateDir)
	if err != nil || get[Cursor](s, "package_log").Offset != 30 || s["go_pending"] != nil || get[int64](s, "go_streak") != 1 {
		t.Fatal("retry did not commit the cursor and receipt")
	}
}

func TestSlowFirstMinuteDoesNotSkipTheNext(t *testing.T) {
	start := time.Now().Truncate(time.Minute).Add(55 * time.Second)
	var sent atomic.Int64
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var tick struct {
			Slot int64 `json:"tick_id"`
		}
		if json.NewDecoder(r.Body).Decode(&tick) != nil || tick.Slot != start.Unix()/60+sent.Load() {
			t.Error("wrong minute")
		}
		fmt.Fprint(w, `{"status":"recorded"}`)
		if sent.Add(1) == 2 {
			cancel()
		}
	}))
	defer srv.Close()
	dir := t.TempDir()
	file := filepath.Join(dir, "config.json")
	put(t, file, fmt.Sprintf(`{"url":%q,"key":"fixture","state_dir":%q,"mode":"system"}`, srv.URL, dir))
	c, err := LoadConfig(file)
	if err != nil {
		t.Fatal(err)
	}
	runner := NewRunner()
	runner.clock = func() time.Time {
		if sent.Load() == 0 {
			return start
		}
		return start.Add(10 * time.Second)
	}
	runner.collect = fixture
	if err = runner.Run(ctx, c, false); err != nil || sent.Load() != 2 {
		t.Fatalf("lost next minute: %d reports, %v", sent.Load(), err)
	}
}

// Simulate a process disappearing after its durable reservation. The next
// process only has the state file and the original installation.
type crashBeforePost struct{ body []byte }

func (c *crashBeforePost) RoundTrip(req *http.Request) (*http.Response, error) {
	c.body, _ = io.ReadAll(req.Body)
	req.Body.Close()
	panic(c)
}
func TestRestartReplaysOnlyAnIdenticalPendingReceipt(t *testing.T) {
	for _, test := range []string{"same", "rotated", "endpoint", "previous minute", "old receiver"} {
		t.Run(test, func(t *testing.T) {
			now := time.Now().Truncate(time.Minute)
			var received atomic.Int64
			crash := &crashBeforePost{}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
				received.Add(1)
				raw, _ := io.ReadAll(req.Body)
				if (test == "same") != bytes.Equal(raw, crash.body) {
					t.Error("incorrect replay payload")
				}
				fmt.Fprint(w, `{"status":"recorded","tick_receipts":true}`)
			}))
			defer srv.Close()
			c := Config{URL: srv.URL, Mode: "system", Key: "synthetic-credential", StateDir: t.TempDir()}
			s := State{}
			if test != "old receiver" {
				s.set("go_receipts_source", c.source())
			}
			if e := s.Save(c.StateDir); e != nil {
				t.Fatal(e)
			}
			r := NewRunner()
			r.collect = fixture
			r.client.Transport = crash
			func() {
				defer func() {
					if recover() != crash {
						t.Fatal("did not stop after reserving the minute")
					}
				}()
				r.Tick(t.Context(), c, now, nil)
			}()
			raw, e := os.ReadFile(filepath.Join(c.StateDir, "state.json"))
			if e != nil || strings.Contains(string(raw), c.Key) {
				t.Fatal("invalid recovery state")
			}
			if test == "rotated" {
				c.Key = "changed"
			}
			if test == "endpoint" {
				c.URL += "/another"
			}
			if test == "previous minute" {
				now = now.Add(time.Minute)
			}
			r = NewRunner()
			r.collect = fixture
			r.clock = func() time.Time { return now.Add(15 * time.Second) }
			ack, e := r.Tick(t.Context(), c, r.clock(), nil)
			if test != "same" && test != "previous minute" {
				if e == nil || received.Load() != 0 {
					t.Fatal("replayed to unconfirmed receiver")
				}
				return
			}
			if e != nil || ack.Status != "recorded" || received.Load() != 1 {
				t.Fatalf("lost pending report: %v", e)
			}
			s, e = LoadState(c.StateDir)
			if e != nil || get[Cursor](s, "package_log").Offset != 30 || s["go_pending"] != nil {
				t.Fatal("cursor or receipt state not committed")
			}
			if _, e = r.Tick(t.Context(), c, r.clock(), nil); e == nil || received.Load() != 1 {
				t.Fatal("duplicate after confirmation")
			}
		})
	}
}
