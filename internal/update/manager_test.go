package update

import (
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

func signedAssets(t *testing.T, private ed25519.PrivateKey, version string, binary []byte) map[string][]byte {
	t.Helper()
	digest := sha256.Sum256(binary)
	raw := fmt.Appendf(nil, "waakr-machine %s\n%x  waakr-machine-linux-amd64\n%x  waakr-machine-linux-arm64\n", version, digest, digest)
	return map[string][]byte{manifestFile: raw, signatureFile: ed25519.Sign(private, raw), "waakr-machine-linux-" + runtime.GOARCH: binary}
}
func keys(t *testing.T) (ed25519.PrivateKey, []byte) {
	t.Helper()
	pub, key, e := ed25519.GenerateKey(nil)
	if e != nil {
		t.Fatal(e)
	}
	data, e := x509.MarshalPKIXPublicKey(pub)
	if e != nil {
		t.Fatal(e)
	}
	return key, pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: data})
}

func TestOnlyAuthenticatedLinuxBuilds(t *testing.T) {
	key, pub := keys(t)
	_, unknown := keys(t)
	assets := signedAssets(t, key, "1.15.0", []byte("not an executable"))
	for _, arch := range []string{"amd64", "arm64"} {
		m, e := verify(assets[manifestFile], assets[signatureFile], pub, arch)
		if e != nil || m.version != "1.15.0" || m.asset != "waakr-machine-linux-"+arch {
			t.Fatal(m, e)
		}
	}
	for _, v := range []struct {
		key, body, sig []byte
		arch           string
	}{
		{pub, assets[manifestFile], assets[signatureFile], "386"},
		{unknown, assets[manifestFile], assets[signatureFile], "amd64"},
		{pub, assets[manifestFile], assets[signatureFile][:63], "amd64"},
		{pub, append(assets[manifestFile], '\n'), assets[signatureFile], "amd64"},
		{nil, assets[manifestFile], assets[signatureFile], "amd64"},
	} {
		if _, e := verify(v.body, v.sig, v.key, v.arch); e == nil {
			t.Fatal("invalid release accepted")
		}
	}
	for _, trusted := range [][]byte{slices.Concat(pub, unknown), slices.Concat(unknown, pub)} {
		if _, e := verify(assets[manifestFile], assets[signatureFile], trusted, "amd64"); e != nil {
			t.Fatal("refused a release one of the keys signed")
		}
	}
	if newer("1.2.3", "1.2.3") || newer("2.0.0-rc", "1.2.3") || !newer("1.10.0", "1.9.9") || newer("1.0.0", "2.0.0") {
		t.Fatal("version comparison")
	}
	for _, target := range []string{"http://github.com/x", "https://github.com.example/x", "https://user@github.com/x", "https://github.com:8000/x"} {
		u, _ := url.Parse(target)
		if allowedURL(u) {
			t.Fatal(target)
		}
	}
	if _, err := readLimited(strings.NewReader("123456"), 5); err == nil {
		t.Fatal("oversized release")
	}
}

func executable(t *testing.T, version string) []byte {
	t.Helper()
	dir := t.TempDir()
	program := filepath.Join(dir, "fixture.go")
	if e := os.WriteFile(program, fmt.Appendf(nil, `package main
import ("fmt"; "os")
func main(){if os.Args[1]=="version"{fmt.Println(%q)}else if os.Args[1]!="doctor"{os.Exit(1)}}`, version), 0600); e != nil {
		t.Fatal(e)
	}
	path := filepath.Join(dir, binaryName)
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-o", path, program)
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH="+runtime.GOARCH)
	if out, e := cmd.CombinedOutput(); e != nil {
		t.Fatal(e, string(out))
	}
	data, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	return data
}

func TestUpdateAndRecovery(t *testing.T) {
	key, pub := keys(t)
	nextKey, nextPub := keys(t)
	root := t.TempDir()
	current, next := executable(t, "1.14.0"), executable(t, "1.15.0")
	assets := signedAssets(t, key, "1.14.0", current)
	var downloadError error
	m := &Manager{root: root, key: slices.Concat(pub, nextPub), check: probe, download: func(_ context.Context, name string, _ int64) ([]byte, error) { return assets[name], downloadError }}
	ctx := t.Context()
	version, e := m.stage(ctx, "")
	if e != nil {
		t.Fatal(e)
	}
	if e = m.point(binaryName, version); e != nil {
		t.Fatal(e)
	}
	expect := func(version string) {
		t.Helper()
		if got, err := m.linked(binaryName); err != nil || got != version {
			t.Fatal("lost active release", got, err)
		}
		if err := probe(ctx, filepath.Join(root, binaryName), version); err != nil {
			t.Fatal(err)
		}
	}
	accepted := func(v string, _ time.Time) bool { return v == "1.15.0" }
	reject := func() {
		t.Helper()
		if err := m.Upgrade(ctx, accepted); err == nil {
			t.Fatal("unsafe update was accepted")
		}
		expect("1.14.0")
	}
	downloadError = syscall.ENOSPC
	reject()
	downloadError = nil
	assets = signedAssets(t, key, "1.13.0", current)
	reject()
	assets = signedAssets(t, key, "1.15.0", current) // signed, but it identifies itself as 1.14
	reject()
	assets = signedAssets(t, key, "1.15.0", []byte("wrong architecture"))
	reject()
	assets = signedAssets(t, key, "1.15.0", next)
	assets["waakr-machine-linux-"+runtime.GOARCH] = next[:len(next)-1]
	reject()
	// Another key signs the next release. Going back still has to work.
	assets = signedAssets(t, nextKey, "1.15.0", next)
	if err := m.Upgrade(ctx, accepted); err != nil {
		t.Fatal(err)
	}
	expect("1.15.0")
	if err := m.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	expect("1.14.0")
	reject() // Never reinstall a rolled back release on the next daily run.
	if err := os.Remove(filepath.Join(root, "rejected")); err != nil {
		t.Fatal(err)
	}
	// A shutdown after swapping pointers leaves a durable marker. An
	// interrupted, unconfirmed update restores the previous signed binary.
	if err := m.point(binaryName, "1.15.0"); err != nil {
		t.Fatal(err)
	}
	if err := save(filepath.Join(root, ".pending"), []byte("1.15.0"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := m.Upgrade(ctx, func(string, time.Time) bool { return false }); err == nil {
		t.Fatal("missed interrupted activation")
	}
	expect("1.14.0")
	if _, err := os.Stat(filepath.Join(root, ".pending")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("stale activation")
	}
	reject()
	lock, err := m.lock()
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	reject()
}

func TestBothReleaseKeysAreTrusted(t *testing.T) {
	blocks := 0
	for block, rest := pem.Decode(publicPEM); block != nil; block, rest = pem.Decode(rest) {
		if _, err := x509.ParsePKIXPublicKey(block.Bytes); err != nil {
			t.Fatal(err)
		}
		blocks++
	}
	if blocks != 2 {
		t.Fatal("expected the key of each repository, got", blocks)
	}
}
