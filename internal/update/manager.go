package update

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
)

type Manager struct {
	root     string
	key      []byte
	download download
	check    func(context.Context, string, string) error
}

func Installed(command string) (*Manager, error) {
	if os.Geteuid() == 0 {
		return nil, errors.New("run the updater as the agent user")
	}
	path, err := filepath.Abs(command)
	if err != nil || filepath.Base(path) != binaryName {
		return nil, errors.New("use the installed waakr-machine link")
	}
	manager := &Manager{filepath.Dir(path), publicPEM, fetch, probe}
	current, err := manager.linked(binaryName)
	if err != nil {
		return nil, err
	}
	running, err := os.Executable()
	if err != nil {
		return nil, err
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil || real != running || current == "" {
		return nil, errors.New("updater must be the current installation")
	}
	return manager, nil
}

// Install only activates a first release. Later updates use Upgrade so that
// the existing executable remains available until health is confirmed.
func Install(ctx context.Context, root, dir string) error {
	if os.Geteuid() == 0 || !filepath.IsAbs(root) || !filepath.IsAbs(dir) {
		return errors.New("installation requires agent privileges and absolute paths")
	}
	manager := Manager{root, publicPEM, fromDir(dir), probe}
	lock, err := manager.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	if _, err = os.Lstat(filepath.Join(root, binaryName)); !errors.Is(err, os.ErrNotExist) {
		return errors.New("an installation already exists")
	}
	version, err := manager.stage(ctx, "")
	if err != nil {
		return err
	}
	return manager.point(binaryName, version)
}

func (m *Manager) lock() (*os.File, error) {
	lock, err := os.OpenFile(filepath.Join(m.root, ".update.lock"), os.O_CREATE|os.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, errors.New("another update is in progress")
	}
	return lock, nil
}

func probe(ctx context.Context, binary, version string) error {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	output, err := exec.CommandContext(ctx, binary, "version").Output()
	if err != nil || strings.TrimSpace(string(output)) != version {
		return errors.New("downloaded machine version mismatch")
	}
	if err = exec.CommandContext(ctx, binary, "doctor").Run(); err != nil {
		return errors.New("downloaded machine failed the local configuration check")
	}
	return nil
}

func save(path string, data []byte, mode os.FileMode) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return err
	}
	if _, err = f.Write(data); err == nil {
		err = f.Sync()
	}
	if e := f.Close(); err == nil {
		err = e
	}
	return err
}
func syncDir(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	return f.Sync()
}

func (m *Manager) stage(ctx context.Context, current string) (string, error) {
	body, err := m.download(ctx, manifestFile, 1024)
	if err != nil {
		return "", err
	}
	sig, err := m.download(ctx, signatureFile, 64)
	if err != nil {
		return "", err
	}
	manifest, err := verify(body, sig, m.key, runtime.GOARCH)
	if err != nil {
		return "", err
	}
	if current != "" {
		rejected, readErr := m.linked("rejected")
		if readErr == nil && manifest.version == rejected {
			return "", errors.New("skipping a previously rolled back machine release")
		}
		if readErr != nil && !errors.Is(readErr, os.ErrNotExist) {
			return "", readErr
		}
	}
	if current != "" && !newer(manifest.version, current) {
		if current == manifest.version {
			return current, nil
		}
		return "", errors.New("release is older than the installed version")
	}
	releases := filepath.Join(m.root, "releases")
	if err = os.MkdirAll(releases, 0700); err != nil {
		return "", err
	}
	final := filepath.Join(releases, manifest.version)
	if _, err = os.Lstat(final); err == nil {
		// A power loss after staging must not turn a retry into an overwrite.
		if err = m.validate(ctx, manifest.version); err != nil {
			return "", err
		}
		if err = manifest.validate(filepath.Join(final, binaryName)); err != nil {
			return "", err
		}
		return manifest.version, nil
	}
	tmp, err := os.MkdirTemp(releases, ".staging-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	for name, b := range map[string][]byte{manifestFile: body, signatureFile: sig} {
		if err = save(filepath.Join(tmp, name), b, 0600); err != nil {
			return "", err
		}
	}
	binary := filepath.Join(tmp, binaryName)
	executable, err := m.download(ctx, manifest.asset, maxBinary)
	if err != nil {
		return "", err
	}
	if err = save(binary, executable, 0700); err != nil {
		return "", err
	}
	if err = manifest.validate(binary); err != nil {
		return "", err
	}
	if err = m.check(ctx, binary, manifest.version); err != nil {
		return "", err
	}
	if err = syncDir(tmp); err != nil {
		return "", err
	}
	if err = os.Rename(tmp, final); err != nil {
		return "", err
	}
	return manifest.version, syncDir(releases)
}

func (m *Manager) validate(ctx context.Context, version string) error {
	if !versionRE.MatchString(version) {
		return errors.New("invalid installed release")
	}
	dir := filepath.Join(m.root, "releases", version)
	get := fromDir(dir)
	raw, err := get(ctx, manifestFile, 1024)
	if err != nil {
		return err
	}
	sig, err := get(ctx, signatureFile, 64)
	if err != nil {
		return err
	}
	release, err := verify(raw, sig, m.key, runtime.GOARCH)
	if err != nil || release.version != version {
		return errors.New("invalid installed manifest")
	}
	binary := filepath.Join(dir, binaryName)
	if err = release.validate(binary); err != nil {
		return err
	}
	return m.check(ctx, binary, version)
}

func (m *Manager) linked(name string) (string, error) {
	target, err := os.Readlink(filepath.Join(m.root, name))
	if err != nil {
		return "", err
	}
	parts := strings.Split(target, "/")
	if len(parts) != 3 || parts[0] != "releases" || !versionRE.MatchString(parts[1]) || parts[2] != binaryName {
		return "", errors.New("unexpected release link")
	}
	return parts[1], nil
}

func (m *Manager) point(name, version string) error {
	if !versionRE.MatchString(version) {
		return errors.New("invalid release version")
	}
	dir, err := os.MkdirTemp(m.root, ".link-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	tmp := filepath.Join(dir, "pointer")
	if err = os.Symlink(filepath.Join("releases", version, binaryName), tmp); err != nil {
		return err
	}
	if err = os.Rename(tmp, filepath.Join(m.root, name)); err != nil {
		return err
	}
	return syncDir(m.root)
}

// Upgrade is called from a separate daily cron job as the agent user.
// Restart=always follows a changed symlink. Cron-only installs pick up the
// same link on their next tick. There is no second process sending reports.
func (m *Manager) Upgrade(ctx context.Context, healthy func(string, time.Time) bool) error {
	lock, err := m.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	current, err := m.linked(binaryName)
	if err != nil {
		return err
	}
	if err = m.recover(ctx, current, healthy); err != nil {
		return err
	}
	next, err := m.stage(ctx, current)
	if err != nil || current == next {
		return err
	}
	if err = m.validate(ctx, current); err != nil {
		return err
	}
	if err = m.point("previous", current); err != nil {
		return err
	}
	pending := filepath.Join(m.root, ".pending")
	started := time.Now().Truncate(time.Second)
	if err = save(pending, []byte(next), 0600); err != nil {
		return err
	}
	if err = syncDir(m.root); err != nil {
		return err
	}
	if err = m.point(binaryName, next); err != nil {
		return err
	}
	deadline := time.NewTimer(4 * time.Minute)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Second)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
			if healthy(next, started) {
				if err = os.Remove(pending); err != nil {
					return err
				}
				return syncDir(m.root)
			}
		case <-deadline.C:
			if err = m.restore(ctx); err != nil {
				return fmt.Errorf("unconfirmed release, rollback failed: %w", err)
			}
			return errors.New("no confirmed ticks, restored the previous machine version")
		}
	}
}

func (m *Manager) recover(ctx context.Context, current string, healthy func(string, time.Time) bool) error {
	path := filepath.Join(m.root, ".pending")
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if string(raw) == current && !healthy(current, st.ModTime().Truncate(time.Second)) {
		if err = m.restore(ctx); err != nil {
			return err
		}
		return errors.New("recovered an interrupted update, restored the previous version")
	}
	return os.Remove(path)
}

func (m *Manager) Rollback(ctx context.Context) error {
	lock, err := m.lock()
	if err != nil {
		return err
	}
	defer lock.Close()
	return m.restore(ctx)
}

func (m *Manager) restore(ctx context.Context) error {
	previous, err := m.linked("previous")
	if err != nil {
		return err
	}
	if err = m.validate(ctx, previous); err != nil {
		return err
	}
	current, _ := m.linked(binaryName)
	if err = m.point(binaryName, previous); err != nil {
		return err
	}
	// An unattended update must never silently undo an operator rollback.
	if current != "" && current != previous {
		if err = m.point("rejected", current); err != nil {
			return err
		}
	}
	if err = os.Remove(filepath.Join(m.root, ".pending")); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return syncDir(m.root)
}
