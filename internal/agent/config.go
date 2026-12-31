// Package agent implements the Linux machine agent. It has no application runtime dependency.
package agent

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

type Config struct {
	URL      string `json:"url"`
	Key      string `json:"key"`
	Mode     string `json:"mode"`
	StateDir string `json:"state_dir"`
	// Skip names the parts the owner of the machine leaves out of a report.
	Skip []string `json:"skip"`
	// Updates is false when the owner installs new versions by hand.
	Updates *bool  `json:"updates"`
	File    string `json:"-"`
	// Unknown are the settings this version does not have. A misspelt one
	// changes nothing, so doctor names them.
	Unknown []string `json:"-"`
}

// The parts that can be left out. docs/operating.md explains each.
const (
	SkipProcesses = "processes"
	SkipPackages  = "packages"
	SkipKilled    = "killed_processes"
	SkipLive      = "live"
	SkipServices  = "services"
)

var parts = []string{SkipProcesses, SkipPackages, SkipKilled, SkipLive, SkipServices}

func (c Config) skips(part string) bool { return slices.Contains(c.Skip, part) }

// AutomaticUpdates is what the daily job asks. The owner can still update by
// hand when it is false.
func (c Config) AutomaticUpdates() bool { return c.Updates == nil || *c.Updates }

func ConfigFile(home string) string {
	for _, name := range []string{"WAAKR_MACHINE_CONFIG", "PINGPONG_MACHINE_CONFIG"} {
		if f := os.Getenv(name); f != "" {
			return f
		}
	}
	for _, base := range []string{"/etc", filepath.Join(home, ".config")} {
		for _, name := range []string{"waakr-machine", "pingpong-machine"} {
			file := filepath.Join(base, name, "config.json")
			if _, err := os.Stat(file); err == nil {
				return file
			}
		}
	}
	return filepath.Join(home, ".config/waakr-machine/config.json")
}

func LoadConfig(file string) (Config, error) {
	home, _ := os.UserHomeDir()
	if file == "" {
		file = ConfigFile(home)
	}
	file, err := filepath.Abs(file)
	if err != nil {
		return Config{}, err
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return Config{}, err
	}
	var c Config
	var settings map[string]json.RawMessage
	if err = json.Unmarshal(raw, &settings); err == nil {
		err = json.Unmarshal(raw, &c)
	}
	if err != nil {
		return Config{}, fmt.Errorf("invalid machine configuration: %w", err)
	}
	if strings.TrimSpace(c.Key) == "" || strings.ContainsAny(c.Key, "\r\n\t ") {
		return Config{}, errors.New("invalid machine configuration: no usable key")
	}
	for name := range settings {
		if !slices.Contains([]string{"url", "key", "mode", "state_dir", "skip", "updates"}, strings.ToLower(name)) {
			c.Unknown = append(c.Unknown, name)
		}
	}
	slices.Sort(c.Unknown)
	// A misspelt part must not be sent while its owner believes it is not.
	for _, part := range c.Skip {
		if !slices.Contains(parts, part) {
			return Config{}, fmt.Errorf("unknown part %q in skip, use %s", part, strings.Join(parts, ", "))
		}
	}
	c.URL = strings.TrimRight(c.URL, "/")
	u, err := url.Parse(c.URL)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return Config{}, errors.New("invalid measurement URL")
	}
	loopback := u.Hostname() == "localhost" || u.Hostname() == "127.0.0.1" || u.Hostname() == "::1"
	if u.Scheme != "https" && !(u.Scheme == "http" && loopback) {
		return Config{}, errors.New("HTTPS required outside loopback")
	}
	system := file == "/etc/waakr-machine/config.json" || file == "/etc/pingpong-machine/config.json"
	if c.Mode == "" {
		c.Mode = "user"
		if system {
			c.Mode = "system"
		}
	}
	if c.Mode != "system" && c.Mode != "user" {
		return Config{}, errors.New("invalid agent mode")
	}
	if c.StateDir == "" {
		name := "waakr-machine"
		if file == "/etc/pingpong-machine/config.json" || file == filepath.Join(home, ".config/pingpong-machine/config.json") || file == os.Getenv("PINGPONG_MACHINE_CONFIG") {
			name = "pingpong-machine"
		}
		if system {
			c.StateDir = filepath.Join("/var/lib", name)
		} else if home != "" {
			c.StateDir = filepath.Join(home, ".local/state", name)
		}
	}
	if !filepath.IsAbs(c.StateDir) || filepath.Clean(c.StateDir) == "/" {
		return Config{}, errors.New("an absolute state_dir is required")
	}
	c.File = file
	return c, nil
}

func (c Config) source() string {
	// This local marker is never sent with a report.
	return fmt.Sprintf("%x", sha256.Sum256([]byte(c.URL+"\x00"+c.Key+"\x00"+c.Mode)))
}

func (c Config) Lock() (*os.File, error) {
	if err := os.MkdirAll(c.StateDir, 0750); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(c.StateDir, "machine.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, errors.New("another machine agent holds the state lock")
	}
	return f, nil
}

// Preserve keys written by other versions of the agent.
type State map[string]json.RawMessage

func LoadState(dir string) (State, error) {
	b, err := os.ReadFile(filepath.Join(dir, "state.json"))
	if errors.Is(err, os.ErrNotExist) {
		return State{}, nil
	}
	if err != nil {
		return nil, err
	}
	var s State
	if strings.TrimSpace(string(b)) == "[]" {
		return State{}, nil
	}
	if json.Unmarshal(b, &s) != nil || s == nil {
		return nil, errors.New("unreadable state.json, refusing to reset the package cursor")
	}
	return s, nil
}
func get[T any](s State, k string) (v T) {
	if len(s[k]) > 0 {
		if err := json.Unmarshal(s[k], &v); err != nil {
			var zero T
			return zero
		}
	}
	return v
}
func (s State) set(k string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	s[k] = b
}
func (s State) Save(dir string) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "state.json")
	mode := os.FileMode(0600)
	if info, e := os.Stat(path); e == nil {
		mode = info.Mode().Perm()
	}
	return writeFile(path, data, mode)
}
func writeFile(path string, data []byte, mode os.FileMode) error {
	parent := filepath.Dir(path)
	f, err := os.CreateTemp(parent, ".waakr-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = f.Chmod(mode); err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	d, err := os.Open(parent)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}
