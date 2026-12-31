package agent

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var Version = "dev"

type acknowledgement struct {
	Status   string   `json:"status"`
	Users    []string `json:"watch_users"`
	Watch    []Watch  `json:"watch_processes"`
	Receipts bool     `json:"tick_receipts"`
	Live     bool     `json:"machine_live"`
}
type gap struct {
	Since    string `json:"unreachable_since"`
	Until    string `json:"unreachable_until"`
	Attempts int    `json:"failed_attempts"`
	Error    string `json:"last_error"`
}
type collection struct {
	body       map[string]any
	next       *Cursor
	incomplete bool
	state      State
}
type Runner struct {
	clock     func() time.Time
	client    *http.Client
	collector chan struct{}
	collect   func(context.Context, Config, State, time.Time) collection
}

func NewRunner() *Runner {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.TLSClientConfig = &tls.Config{MinVersion: tls.VersionTLS12}
	transport.MaxResponseHeaderBytes = 32768
	return &Runner{
		clock: time.Now,
		client: &http.Client{
			Timeout: 10 * time.Second, Transport: transport,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
		collector: make(chan struct{}, 1),
		collect:   collect,
	}
}
func username(a accounts) string {
	uid := os.Geteuid()
	a.resolve(context.Background(), []int{uid})
	return a.name(uid)
}
func collect(ctx context.Context, c Config, state State, now time.Time) collection {
	a := parseAccounts(read("/etc/passwd"))
	me := username(a)
	system := c.Mode == "system"
	base := "/"
	if !system {
		base, _ = os.UserHomeDir()
	}
	name, e := os.Hostname()
	if e != nil || name == "" {
		name = "unknown"
	}
	osInfo := release("/etc/os-release")
	if len(osInfo) == 0 {
		osInfo = release("/usr/lib/os-release")
	}
	body := identity("/proc", osInfo)
	body["schema"] = 1
	body["version"] = Version
	body["server"] = name
	body["mode"] = c.Mode
	body["unix_user"] = me
	body["sent_at"] = dateString(now)
	body["connectivity"] = get[*gap](state, "unreachable")
	body["processes"] = nil
	body["oom_kill_events"] = []OOM{}
	body["services"] = nil
	sig := signals("/proc", base, system)
	body["signals"] = sig
	mem, _ := sig["memory"].(map[string]int64)
	up := uptime("/proc")
	if c.skips(SkipProcesses) {
		delete(state, "processes")
	} else if processes, full := processTable("/proc", mem["swap_used_bytes"] > 0); processes != nil && up > 0 {
		uids := make([]int, 0, len(processes))
		for _, p := range processes {
			if !p.Kernel && a.names[p.UID] == "" {
				uids = append(uids, p.UID)
			}
		}
		a.resolve(ctx, uids)
		r, snapshot := report(processes, get[*Snapshot](state, "processes"), now, up, a, full, me, get[[]string](state, "watch_users"), get[[]Watch](state, "watch_processes"))
		body["processes"] = r
		state.set("processes", snapshot)
	}
	// What the kernel killed until the first report with this on again stays
	// on the machine, also when the agent stood still meanwhile.
	if c.skips(SkipKilled) {
		state.set("killed_off", true)
	} else if get[bool](state, "killed_off") {
		delete(state, "killed_off")
		state.set("killed_from", now.UnixMicro())
	}
	if system && !c.skips(SkipKilled) {
		from := get[int64](state, "killed_from")
		events := oom(filepath.Join(filepath.Dir(c.File), "oom-kills.jsonl"), now)
		body["oom_kill_events"] = slices.DeleteFunc(events, func(e OOM) bool { return e.At <= from })
	}
	if found := services(ctx, c, "/", systemctl); found != nil {
		body["services"] = found
	}
	facts := host(ctx, state, osInfo, up)
	if c.skips(SkipPackages) {
		// Forget the position in the log as well. What changes meanwhile is
		// not sent later, when the owner turns this on again.
		delete(state, "package_log")
		facts["reboot_packages"] = nil
		facts["update_packages"] = nil
		body["host"] = facts
		return collection{body: body, state: state}
	}
	changes, next, incomplete := readChanges("/var/log/dpkg.log", "/var/log/apt/history.log", get[*Cursor](state, "package_log"), time.Local)
	facts["package_changes"] = changes
	body["host"] = facts
	if len(changes) == 0 && next != nil {
		state.set("package_log", next)
	}
	return collection{body: body, next: next, incomplete: incomplete, state: state}
}
func (r *Runner) gather(ctx context.Context, c Config, s State, now time.Time) (collection, error) {
	// At most one blocked kernel read can survive a deadline. The live path
	// has no references to this worker or the state file.
	select {
	case r.collector <- struct{}{}:
	default:
		return collection{}, errors.New("previous collection is still running")
	}
	done := make(chan collection, 1)
	ctx, cancel := context.WithTimeout(ctx, 22*time.Second)
	defer cancel()
	go func() { defer func() { <-r.collector }(); done <- r.collect(ctx, c, s, now) }()
	select {
	case <-ctx.Done():
		return collection{}, errors.New("machine collection timed out")
	case data := <-done:
		return data, nil
	}
}

func networkReason(err error) string {
	var dns *net.DNSError
	var cert *tls.CertificateVerificationError
	var auth x509.UnknownAuthorityError
	var neterr net.Error
	var op *net.OpError
	switch {
	case errors.As(err, &dns):
		return "dns"
	case errors.As(err, &cert) || errors.As(err, &auth) || strings.Contains(err.Error(), "tls:"):
		return "tls"
	case errors.As(err, &neterr) && neterr.Timeout():
		return "timeout"
	case errors.As(err, &op) && op.Op == "dial":
		return "connect"
	}
	return "other"
}
func (r *Runner) post(ctx context.Context, c Config, path string, payload []byte, out any) (int, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.URL+path, bytes.NewReader(payload))
	if err != nil {
		return 0, "other"
	}
	req.Header.Set("Authorization", "Bearer "+c.Key)
	req.Header.Set("User-Agent", "waakr-machine-go/"+Version)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	res, err := r.client.Do(req)
	if err != nil {
		return 0, networkReason(err)
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode >= 500:
		return res.StatusCode, "http_5xx"
	case res.StatusCode == 429:
		return res.StatusCode, "rate_limited"
	case res.StatusCode < 200 || res.StatusCode >= 300:
		return res.StatusCode, ""
	}
	b, e := io.ReadAll(io.LimitReader(res.Body, (1<<20)+1))
	if e != nil || len(b) > 1<<20 || json.Unmarshal(b, out) != nil {
		return res.StatusCode, "other"
	}
	return res.StatusCode, ""
}
func validWatches(ack acknowledgement) ([]string, []Watch) {
	users := []string{}
	groups := []Watch{}
	seen := map[string]bool{}
	for _, u := range ack.Users {
		u = strings.TrimSpace(u)
		if validName(u) && clean(u) == u && !seen[u] && len(users) < 128 {
			seen[u] = true
			users = append(users, u)
		}
	}
	names := map[Watch]bool{}
	for _, g := range ack.Watch {
		g.User = strings.TrimSpace(g.User)
		g.Process = clean(g.Process)
		if validName(g.User) && clean(g.User) == g.User && g.Process != "" && !names[g] && len(groups) < 4096 {
			names[g] = true
			groups = append(groups, g)
		}
	}
	return users, groups
}

// Commit the exact bytes with the reservation. Only a receiver that
// advertised durable receipts may see them again, and only in this slot.
type pendingTick struct {
	Payload []byte
	Next    *Cursor
	Version string
	At      time.Time
	Skip    []string
}

func due(s State, c Config, slot int64) bool {
	last := get[int64](s, "go_sent_slot")
	return last < slot || (last == slot && s["go_pending"] != nil && get[string](s, "go_receipts_source") == c.source())
}

func (r *Runner) prepare(ctx context.Context, c Config, s State, now time.Time, h *History) (pendingTick, error) {
	slot := now.Unix() / 60
	if !due(s, c, slot) {
		return pendingTick{}, errors.New("this minute was already attempted")
	}
	if get[int64](s, "go_sent_slot") == slot {
		pending := get[pendingTick](s, "go_pending")
		if !slices.Equal(pending.Skip, c.Skip) {
			delete(s, "go_pending")
			return pendingTick{}, errors.Join(errors.New("the parts to leave out changed, the next minute reports again"), s.Save(c.StateDir))
		}
		if pending.At.Unix()/60 != slot || !json.Valid(pending.Payload) {
			return pendingTick{}, errors.New("invalid pending report")
		}
		return pending, nil
	}
	delete(s, "go_pending")
	data, err := r.gather(ctx, c, s, now)
	if err != nil {
		return pendingTick{}, err
	}
	data.body["tick_id"] = slot
	data.body["agent_runtime"] = "go"
	data.body["live_capable"] = h != nil && !c.skips(SkipLive)
	if h != nil {
		if stats := h.summary(now); len(stats) > 0 {
			data.body["machine_summary"] = stats
		}
	}
	payload, err := json.Marshal(data.body)
	if err != nil {
		return pendingTick{}, err
	}
	pending := pendingTick{payload, data.next, Version, now, c.Skip}
	s.set("go_sent_slot", slot)
	s.set("package_history_incomplete", data.incomplete)
	if get[string](s, "go_receipts_source") == c.source() {
		s.set("go_pending", pending)
	}
	return pending, s.Save(c.StateDir)
}

func (r *Runner) Tick(ctx context.Context, c Config, now time.Time, h *History) (acknowledgement, error) {
	var ack acknowledgement
	s, err := LoadState(c.StateDir)
	if err != nil {
		return ack, err
	}
	report, err := r.prepare(ctx, c, s, now, h)
	if err != nil {
		return ack, err
	}
	slot := now.Unix() / 60
	payload := report.Payload
	status, reason := r.post(ctx, c, "/api/machine/tick", payload, &ack)
	// Retry only an unchanged byte sequence on a server that has advertised
	// durable receipts. Never post yesterday's telemetry as a fresh sample.
	current := r.clock()
	uncertain := func() bool {
		return status == 0 || status >= 500 || (status >= 200 && status < 300 && reason != "")
	}
	if get[string](s, "go_receipts_source") == c.source() && uncertain() && ctx.Err() == nil && current.Unix()/60 == slot && current.Second() < 48 {
		ack = acknowledgement{}
		status, reason = r.post(ctx, c, "/api/machine/tick", payload, &ack)
	}
	if ctx.Err() != nil && s["go_pending"] != nil && uncertain() {
		return acknowledgement{}, ctx.Err()
	}
	delete(s, "go_pending")
	accepted := status >= 200 && status < 300 && reason == ""
	if !accepted || ack.Status != "recorded" && ack.Status != "paused" {
		if reason != "" {
			g := get[gap](s, "unreachable")
			if g.Since == "" {
				g.Since = dateString(now)
			}
			g.Attempts++
			g.Error = reason
			g.Until = dateString(now)
			s.set("unreachable", g)
		} else if status >= 400 && status < 500 {
			delete(s, "unreachable")
		}
		if e := s.Save(c.StateDir); e != nil {
			return acknowledgement{}, e
		}
		return acknowledgement{}, fmt.Errorf("machine tick was not confirmed (HTTP %d, %s)", status, reason)
	}
	delete(s, "unreachable")
	if ack.Status == "recorded" {
		users, groups := validWatches(ack)
		s.set("watch_users", users)
		s.set("watch_processes", groups)
		if report.Next != nil {
			s.set("package_log", report.Next)
		}
		streak := int64(1)
		if previous, err := time.Parse(time.RFC3339, get[string](s, "go_last_recorded")); err == nil && previous.Unix()/60+1 == slot && get[string](s, "go_last_version") == report.Version {
			streak = min(3, get[int64](s, "go_streak")+1)
		}
		s.set("go_streak", streak)
		s.set("go_last_version", report.Version)
		s.set("go_last_recorded", dateString(report.At))
		if ack.Receipts {
			s.set("go_receipts_source", c.source())
		} else {
			delete(s, "go_receipts_source")
		}
	} else {
		ack.Live = false
	}
	return ack, s.Save(c.StateDir)
}
