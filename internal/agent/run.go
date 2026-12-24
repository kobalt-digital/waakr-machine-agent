package agent

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
)

// Inspect the closest existing parent for a new installation. Doctor is
// read only, including during an upgrade while the old service still runs.
func checkState(dir string) error {
	state := filepath.Join(dir, "state.json")
	info, err := os.Lstat(state)
	if err == nil {
		if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
			return errors.New("state.json must be a regular file owned by the agent")
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	for {
		info, err = os.Stat(dir)
		if err == nil {
			break
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir {
			return err
		}
		dir = filepath.Dir(dir)
	}
	const writeAndSearch = 3
	if !info.IsDir() || syscall.Access(dir, writeAndSearch) != nil {
		return errors.New("agent cannot write its state directory")
	}
	return nil
}

func Doctor(c Config, w io.Writer) error {
	if err := checkState(c.StateDir); err != nil {
		return err
	}
	s, e := LoadState(c.StateDir)
	if e != nil {
		return e
	}
	live := "inactive"
	if st, e := os.Stat(c.StateDir + "/live-status"); e == nil && time.Since(st.ModTime()) < 100*time.Second {
		switch readLimit(c.StateDir+"/live-status", 40) {
		case "connected":
			live = "connected"
		case "reconnecting":
			live = "reconnecting"
		}
	}
	fmt.Fprintf(w, "Version %s\nMode %s\nUser %s\nLast tick %s\nLive %s\n", Version, c.Mode, username(parseAccounts(read("/etc/passwd"))), get[string](s, "go_last_recorded"), live)
	if len(c.Unknown) > 0 {
		fmt.Fprintf(w, "Unknown settings %s\n", strings.Join(c.Unknown, ", "))
	}
	if len(c.Skip) > 0 {
		fmt.Fprintf(w, "Left out %s\n", strings.Join(c.Skip, ", "))
	}
	if !c.AutomaticUpdates() {
		fmt.Fprintln(w, "Automatic updates off")
	}
	if last := strings.TrimSpace(readLimit(filepath.Join(c.StateDir, updateStatus), 400)); last != "" {
		fmt.Fprintf(w, "Last update check %s\n", last)
	}
	if get[bool](s, "package_history_incomplete") {
		fmt.Fprintln(w, "Package history incomplete")
	}
	for _, p := range []string{"/proc/stat", "/proc/meminfo", "/proc/pressure", "/var/log/dpkg.log", filepath.Join(filepath.Dir(c.File), "oom-kills.jsonl")} {
		fmt.Fprintf(w, "%s available=%t\n", p, exists(p))
	}
	if len(cpuTimes(read("/proc/stat"))) == 0 || memory(read("/proc/meminfo")) == nil {
		return errors.New("mandatory Linux counters unavailable")
	}
	return schedulerInfo(c, w)
}

func (r *Runner) Run(ctx context.Context, c Config, once bool) error {
	lock, e := c.Lock()
	if e != nil {
		return e
	}
	defer lock.Close()
	if once {
		_, e := r.Tick(ctx, c, time.Now(), nil)
		return e
	}
	binary := os.Args[0]
	original, _ := os.Stat(binary)
	var history *History
	var stopSampling, stopLive context.CancelFunc
	defer func() {
		if stopLive != nil {
			stopLive()
		}
		if stopSampling != nil {
			stopSampling()
		}
		statusFile(c, "inactive")
	}()
	for ctx.Err() == nil {
		current, e := LoadConfig(c.File)
		if e != nil {
			return fmt.Errorf("machine configuration unavailable: %w", e)
		}
		if c.StateDir != current.StateDir {
			return errors.New("state directory changed, restart required")
		}
		// Who turns live readings on again does not send those of before.
		restart := c.skips(SkipLive) && !current.skips(SkipLive)
		if history == nil || current.source() != c.source() || restart {
			if stopLive != nil {
				stopLive()
				stopLive = nil
			}
			if stopSampling != nil {
				stopSampling()
			}
			sampleCtx, cancel := context.WithCancel(ctx)
			stopSampling = cancel
			history = NewHistory()
			go history.sample(sampleCtx.Done(), current.Mode == "system")
		}
		c = current
		now := r.clock()
		s, e := LoadState(c.StateDir)
		if e != nil {
			return e
		}
		if due(s, c, now.Unix()/60) {
			ack, err := r.Tick(ctx, c, now, history)
			if err != nil {
				fmt.Fprintln(os.Stderr, err)
			}
			live := ack.Live && !c.skips(SkipLive)
			if live && ack.Status == "recorded" && stopLive == nil {
				liveCtx, cancel := context.WithCancel(ctx)
				stopLive = cancel
				go r.maintain(liveCtx, c, history)
			} else if (!live || err != nil) && stopLive != nil {
				stopLive()
				stopLive = nil
				statusFile(c, "inactive")
			}
		}
		// If collection crossed a minute boundary, start the next slot immediately.
		next := now.Truncate(time.Minute).Add(time.Minute)
		for r.clock().Before(next) {
			select {
			case <-ctx.Done():
				return nil
			case <-time.After(min(2*time.Second, next.Sub(r.clock()))):
				// systemd restarts through the link after the updater switches it.
				if binaryReplaced(binary, original) {
					return nil
				}
			}
		}
	}
	return nil
}
