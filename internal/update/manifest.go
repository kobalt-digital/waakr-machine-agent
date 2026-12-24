// Package update stages verified, versioned Linux releases. Only an atomic
// pointer changes while the agent is running. Nothing in this package
// receives a machine key or authenticates against the measurement service.
package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"debug/elf"
	_ "embed"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"
)

//go:embed release.pub
var releasePEM []byte

// Releases up to v1.16.0 were signed in the repository this agent came from.
// An installation has to check such a release before it updates from it or
// goes back to it.
//
//go:embed former.pub
var formerPEM []byte

var publicPEM = slices.Concat(releasePEM, formerPEM)

const (
	baseURL       = "https://github.com/kobalt-digital/waakr-machine-agent/releases/latest/download"
	manifestFile  = "waakr-machine.manifest"
	signatureFile = manifestFile + ".sig"
	binaryName    = "waakr-machine"
	maxBinary     = 32 << 20
)

var versionRE = regexp.MustCompile(`^(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})\.(0|[1-9][0-9]{0,8})$`)
var digestRE = regexp.MustCompile(`^[0-9a-f]{64}$`)

type manifest struct {
	version, asset, checksum string
}

func newer(next, old string) bool {
	if !versionRE.MatchString(next) || !versionRE.MatchString(old) {
		return false
	}
	a, b := strings.Split(next, "."), strings.Split(old, ".")
	for i := range a {
		x, _ := strconv.Atoi(a[i])
		y, _ := strconv.Atoi(b[i])
		if x != y {
			return x > y
		}
	}
	return false
}

// signed reports whether one of the keys signed the manifest.
func signed(raw, sig, keys []byte) bool {
	for block, rest := pem.Decode(keys); block != nil; block, rest = pem.Decode(rest) {
		k, err := x509.ParsePKIXPublicKey(block.Bytes)
		pub, ok := k.(ed25519.PublicKey)
		if block.Type == "PUBLIC KEY" && err == nil && ok && ed25519.Verify(pub, raw, sig) {
			return true
		}
	}
	return false
}

func verify(raw, sig, keys []byte, arch string) (manifest, error) {
	invalid := errors.New("invalid signed machine release")
	if !signed(raw, sig, keys) {
		return manifest{}, invalid
	}
	lines := strings.Split(string(raw), "\n")
	if len(lines) != 4 || lines[3] != "" {
		return manifest{}, invalid
	}
	version, ok := strings.CutPrefix(lines[0], "waakr-machine ")
	if !ok || !versionRE.MatchString(version) {
		return manifest{}, invalid
	}
	var m manifest
	for i, name := range []string{"amd64", "arm64"} {
		digest, asset, ok := strings.Cut(lines[i+1], "  ")
		if !ok || !digestRE.MatchString(digest) || asset != "waakr-machine-linux-"+name {
			return manifest{}, invalid
		}
		if name == arch {
			m = manifest{version, asset, digest}
		}
	}
	if m.asset == "" {
		return manifest{}, invalid
	}
	return m, nil
}

func (m manifest) validate(path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	sum := sha256.New()
	size, err := io.Copy(sum, io.LimitReader(f, maxBinary+1))
	if err != nil || size > maxBinary || m.checksum != hex.EncodeToString(sum.Sum(nil)) {
		return errors.New("release checksum does not match")
	}
	binary, err := elf.NewFile(f)
	if err != nil {
		return errors.New("release is not a Linux executable")
	}
	defer binary.Close()
	arch := map[string]elf.Machine{"amd64": elf.EM_X86_64, "arm64": elf.EM_AARCH64}[runtime.GOARCH]
	if arch == 0 || binary.Machine != arch || binary.Class != elf.ELFCLASS64 || binary.Type != elf.ET_EXEC {
		return errors.New("wrong release architecture")
	}
	for _, part := range binary.Progs {
		if part.Type == elf.PT_INTERP {
			return errors.New("release requires an external loader")
		}
	}
	return nil
}

type download func(context.Context, string, int64) ([]byte, error)

func fetch(ctx context.Context, name string, limit int64) ([]byte, error) {
	client := http.Client{Timeout: 45 * time.Second, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		// GitHub redirects the public release asset to its short lived CDN URL.
		if len(via) > 4 || !allowedURL(req.URL) {
			return errors.New("unexpected release redirect")
		}
		return nil
	}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/"+name, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, errors.New("machine release unavailable")
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("machine release returned HTTP %d", response.StatusCode)
	}
	return readLimited(response.Body, limit)
}

func allowedURL(u *url.URL) bool {
	return u.Scheme == "https" && u.User == nil && u.Port() == "" &&
		(u.Hostname() == "github.com" || strings.HasSuffix(u.Hostname(), ".githubusercontent.com"))
}

func fromDir(dir string) download {
	return func(_ context.Context, name string, limit int64) ([]byte, error) {
		file, err := os.Open(filepath.Join(dir, name))
		if err != nil {
			return nil, err
		}
		defer file.Close()
		return readLimited(file, limit)
	}
}

func readLimited(r io.Reader, n int64) ([]byte, error) {
	b, err := io.ReadAll(io.LimitReader(r, n+1))
	if err != nil || len(b) == 0 || int64(len(b)) > n {
		return nil, errors.New("incomplete or oversized release file")
	}
	return b, nil
}
