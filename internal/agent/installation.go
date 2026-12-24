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
	"strings"
	"syscall"
	"time"
)

// Configure is an installer operation. It writes a new configuration and
// leaves an existing one as it is. A different key requires an explicit
// rotation.
func Configure(path, mode, key, url string, skip []string, updates, rotate bool) error {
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
		values := map[string]any{"key": key, "url": url, "mode": mode}
		if len(skip) > 0 {
			values["skip"] = skip
		}
		if !updates {
			values["updates"] = false
		}
		raw, err := json.MarshalIndent(values, "", "    ")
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

const updateStatus = "update-status"

// RecordUpdate keeps how the last look for a new version ended, for doctor.
// The daily job has nobody who reads what it prints.
func RecordUpdate(c Config, result error) error {
	line := dateString(time.Now()) + " ok"
	if result != nil {
		line = dateString(time.Now()) + " failed, " + limit(result.Error(), 300)
	}
	return writeFile(filepath.Join(c.StateDir, updateStatus), []byte(line+"\n"), 0600)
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
