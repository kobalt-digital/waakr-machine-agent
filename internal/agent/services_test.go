package agent

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
)

var wholeMachine = Config{Mode: "system"}

func unitBlock(id, load, active, sub, kind string) string {
	return "Type=" + kind + "\nId=" + id + ".service\nLoadState=" + load + "\nActiveState=" + active + "\nSubState=" + sub +
		"\nStateChangeTimestamp=Thu 2026-12-31 03:00:03 UTC\nActiveEnterTimestamp=Thu 2026-12-31 03:00:01 UTC\nInactiveEnterTimestamp=Thu 2026-12-31 03:00:02 UTC\n"
}

func TestServicesSaysWhichKnownServicesRun(t *testing.T) {
	got := parseServices(strings.Join([]string{
		unitBlock("nginx", "loaded", "active", "running", "forking"),
		unitBlock("mysql", "loaded", "failed", "failed", "notify"),
		unitBlock("redis-server", "loaded", "activating", "auto-restart", "notify"),
		unitBlock("postgresql", "loaded", "active", "exited", "oneshot"),
		unitBlock("postgresql@17-main", "loaded", "active", "running", "forking"),
		unitBlock("nginx", "loaded", "active", "running", "forking"),
		unitBlock("caddy", "not-found", "inactive", "dead", ""),
		unitBlock("apache2", "masked", "inactive", "dead", ""),
		unitBlock("billing-for-anna", "loaded", "active", "running", "simple"),
		strings.ReplaceAll(unitBlock("docker", "loaded", "inactive", "dead", "notify"), "InactiveEnterTimestamp=Thu 2026-12-31 03:00:02 UTC", "InactiveEnterTimestamp="),
	}, "\n"))
	at := func(second int64) *int64 { return ptr(1798686000 + second) }
	expected := []Service{
		{"docker", "inactive", "dead", nil},
		{"mysql", "failed", "failed", at(2)},
		{"nginx", "active", "running", at(1)},
		{"postgresql@17-main", "active", "running", at(1)},
		{"redis-server", "activating", "auto-restart", at(3)},
	}
	if !reflect.DeepEqual(got, expected) {
		t.Fatalf("%+v", got)
	}
}

func TestOnlyKnownNamesAreAskedFor(t *testing.T) {
	root := t.TempDir()
	put(t, filepath.Join(root, "run/systemd/system/keep"), "")
	for _, file := range []string{
		"etc/systemd/system/nginx.service", "etc/systemd/system/billing-for-anna.service",
		"usr/lib/systemd/system/postgresql@.service", "usr/lib/systemd/system/php8.4-fpm.service", "usr/lib/systemd/system/ea-php83-php-fpm.service",
		"usr/lib/systemd/system/php-shop-fpm.service", "usr/lib/systemd/system/ssh.service",
		"run/systemd/generator/postgresql.service.wants/postgresql@17-main.service",
	} {
		put(t, filepath.Join(root, file), "")
	}
	asked := []string{}
	ask := func(_ context.Context, args ...string) (string, error) {
		asked = args[slices.Index(args, "--")+1:]
		return unitBlock("nginx", "loaded", "active", "running", "forking"), nil
	}
	if got := services(t.Context(), wholeMachine, root, ask); len(got) != 1 {
		t.Fatal(got)
	}
	expected := []string{"ea-php83-php-fpm.service", "nginx.service", "php8.4-fpm.service", "postgresql@17-main.service", "ssh.service", "php*-fpm.service", "postgresql@*.service"}
	if !slices.Equal(asked, expected) {
		t.Fatal(asked)
	}
	put(t, filepath.Join(root, "etc/systemd/system/sockets.target.wants/ssh.socket"), "")
	services(t.Context(), wholeMachine, root, ask)
	if slices.Contains(asked, "ssh.service") {
		t.Fatal("a socket starts it, so stopped is no news")
	}
}

func TestNoAnswerIsNotAnEmptyList(t *testing.T) {
	root := t.TempDir()
	answer, failure := "", error(nil)
	ask := func(context.Context, ...string) (string, error) { return answer, failure }
	if services(t.Context(), wholeMachine, root, ask) != nil {
		t.Fatal("a machine without systemd has nothing to say")
	}
	put(t, filepath.Join(root, "run/systemd/system/keep"), "")
	if got := services(t.Context(), wholeMachine, root, ask); got == nil || len(got) != 0 {
		t.Fatal("systemd answered, and none of the known services is installed", got)
	}
	put(t, filepath.Join(root, "etc/systemd/system/nginx.service"), "")
	if services(t.Context(), wholeMachine, root, ask) != nil {
		t.Fatal("an installed service that is not in the answer")
	}
	answer, failure = unitBlock("nginx", "loaded", "active", "running", "forking"), errors.New("exit status 1")
	if services(t.Context(), wholeMachine, root, ask) != nil {
		t.Fatal("half an answer")
	}
}

func TestServicesAreOnlyReadWhenTheOwnerWantsThem(t *testing.T) {
	root := t.TempDir()
	put(t, filepath.Join(root, "run/systemd/system/keep"), "")
	ask := func(context.Context, ...string) (string, error) {
		t.Error("asked systemd for what is not sent")
		return "", nil
	}
	for _, c := range []Config{{Mode: "user"}, {Mode: "system", Skip: []string{SkipServices}}} {
		if services(t.Context(), c, root, ask) != nil {
			t.Fatal(c)
		}
	}
}

func TestAReportHasAtMostFiftyServices(t *testing.T) {
	blocks := []string{}
	for version := range 60 {
		blocks = append(blocks, unitBlock("php8."+string(rune('0'+version/10))+string(rune('0'+version%10))+"-fpm", "loaded", "active", "running", "notify"))
	}
	if got := parseServices(strings.Join(blocks, "\n")); len(got) != maxServices {
		t.Fatal(len(got))
	}
}

// Asks the systemd of a machine set apart for it, as the account and with the
// service the installer makes.
func TestServicesOfThisMachine(t *testing.T) {
	expected := os.Getenv("WAAKR_TEST_SERVICES")
	if expected == "" {
		t.Skip("set WAAKR_TEST_SERVICES to unit=state pairs")
	}
	states := []string{}
	for _, service := range services(t.Context(), wholeMachine, "/", systemctl) {
		states = append(states, service.Unit+"="+service.Active)
	}
	for pair := range strings.SplitSeq(expected, ",") {
		if !slices.Contains(states, pair) {
			t.Errorf("no %s in %v", pair, states)
		}
	}
}
