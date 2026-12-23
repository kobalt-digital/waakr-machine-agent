package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// Configure is an installer operation. Preserve the original file byte for
// byte during migration. A different key requires an explicit rotation.
func Configure(path, mode, key, url string, rotate bool) error {
	if !filepath.IsAbs(path) || (mode != "user" && mode != "system") {
		return errors.New("invalid installation path or mode")
	}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		if rotate || key == "" {
			return errors.New("a new installation requires a machine key")
		}
		if url == "" {
			url = "https://ping.waakr.com"
		}
		raw, err := json.MarshalIndent(map[string]string{"key": key, "url": url, "mode": mode}, "", "    ")
		if err != nil {
			return err
		}
		tmp, err := os.MkdirTemp(filepath.Dir(path), ".config-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(tmp)
		file := filepath.Join(tmp, "config.json")
		if err = writeFile(file, append(raw, '\n'), 0600); err != nil {
			return err
		}
		if _, err = LoadConfig(file); err != nil {
			return err
		}
		return os.Link(file, path)
	}
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("a regular machine configuration is required")
	}
	c, err := LoadConfig(path)
	if err != nil {
		return err
	}
	if c.Mode != mode {
		return errors.New("the configured installation mode differs from the requested one")
	}
	if key == "" || key == c.Key {
		return nil
	}
	if !rotate {
		return errors.New("machine key differs, use explicit key rotation")
	}
	if strings.ContainsAny(key, " \r\n\t") {
		return errors.New("invalid machine key")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	var values State
	if err = json.Unmarshal(raw, &values); err != nil {
		return err
	}
	values.set("key", key)
	raw, err = json.MarshalIndent(values, "", "    ")
	if err != nil {
		return err
	}
	stat := info.Sys().(*syscall.Stat_t)
	tmp, err := os.CreateTemp(filepath.Dir(path), ".rotation-")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	if _, err = tmp.Write(append(raw, '\n')); err != nil {
		return err
	}
	if err = tmp.Chown(int(stat.Uid), int(stat.Gid)); err != nil {
		return err
	}
	if err = tmp.Chmod(info.Mode().Perm()); err != nil {
		return err
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// The installer has stopped the previous scheduler and waited for the
// current PHP tick. Reserve its slot before starting a replacement service.
func MarkHandover(c Config, slot string) error {
	at, err := strconv.ParseInt(slot, 10, 64)
	if err != nil || time.Now().Unix()/60 != at {
		return errors.New("the confirmed minute has passed, recheck receipt before switching")
	}
	lock, err := c.Lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	state, err := LoadState(c.StateDir)
	if err != nil {
		return err
	}
	if get[int64](state, "go_sent_slot") > at {
		return errors.New("a later minute is already reserved")
	}
	if data, readErr := os.ReadFile(filepath.Join(c.StateDir, "state.json")); readErr == nil {
		if err := writeFile(filepath.Join(c.StateDir, "state.before-go.json"), data, 0600); err != nil {
			return err
		}
	} else if !errors.Is(readErr, os.ErrNotExist) {
		return readErr
	}
	delete(state, "go_pending")
	state.set("go_php_slot", at)
	state.set("go_sent_slot", at)
	return state.Save(c.StateDir)
}

// Only stop an active daemon after both Waakr and its atomically saved
// local state confirm this minute. An immediate undo can use PHP's receipt.
func ConfirmRestore(c Config, slot string) error {
	at, err := strconv.ParseInt(slot, 10, 64)
	if err != nil || time.Now().Unix()/60 != at {
		return errors.New("confirm this minute before restoring PHP")
	}
	state, err := LoadState(c.StateDir)
	if err != nil {
		return err
	}
	last, _ := time.Parse(time.RFC3339, get[string](state, "go_last_recorded"))
	if get[int64](state, "go_sent_slot") != at || state["go_pending"] != nil ||
		(last.Unix()/60 != at && get[int64](state, "go_php_slot") != at) {
		return errors.New("wait for a confirmed minute and a saved cursor before stopping the agent")
	}
	return nil
}

// A daily updater follows actual recorded receipts, including the first
// three consecutive minute slots of a new release. Paused is not recorded.
func Healthy(c Config, version string, started time.Time) bool {
	state, err := LoadState(c.StateDir)
	if err != nil {
		return false
	}
	at, err := time.Parse(time.RFC3339, get[string](state, "go_last_recorded"))
	return err == nil && !at.Before(started) && get[string](state, "go_last_version") == version && get[int64](state, "go_streak") >= 3
}

func schedulerInfo(c Config, w io.Writer) error {
	var contents string
	if c.Mode == "system" {
		for _, name := range []string{"waakr-machine", "pingpong-machine"} {
			contents += readLimit("/etc/cron.d/"+name, 65536) + "\n"
		}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if raw, err := exec.CommandContext(ctx, "crontab", "-l").Output(); err == nil {
			contents = string(raw)
		}
	}
	ticks, runs, updates := 0, 0, 0
	for line := range strings.SplitSeq(contents, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if !strings.Contains(line, "waakr-machine") && !strings.Contains(line, "pingpong-machine") {
			continue
		}
		for _, word := range strings.Fields(line) {
			switch word {
			case "tick":
				ticks++
			case "run":
				runs++
			case "self-update":
				updates++
			}
		}
	}
	fmt.Fprintf(w, "Cron ticks %d\nCron runs %d\nDaily updates %d\n", ticks, runs, updates)
	if ticks+runs > 1 || updates > 1 {
		return errors.New("multiple machine schedules found")
	}
	return nil
}

func binaryReplaced(path string, original os.FileInfo) bool {
	if original == nil {
		return false
	}
	next, err := os.Stat(path)
	return err == nil && !os.SameFile(original, next)
}
