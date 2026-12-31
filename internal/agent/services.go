package agent

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Service is one systemd service and whether it runs.
type Service struct {
	Unit   string `json:"unit"`
	Active string `json:"active_state"`
	Sub    string `json:"sub_state"`
	Since  *int64 `json:"since"`
}

const maxServices = 50

// Only services from this list are reported. The name of any other unit can
// say what a server is used for, so it never leaves the machine.
var knownServices = []string{
	// Web servers and proxies.
	"nginx", "openresty", "apache2", "httpd", "caddy", "lighttpd", "lsws", "lshttpd", "haproxy", "varnish", "traefik",
	// Databases.
	"mysql", "mysqld", "mariadb", "postgresql", "mongod", "mongodb", "clickhouse-server",
	// Caches and search.
	"redis", "redis-server", "valkey", "valkey-server", "keydb-server", "memcached",
	"elasticsearch", "opensearch", "meilisearch", "typesense-server",
	// Queues and what keeps other programs running.
	"rabbitmq-server", "beanstalkd", "nats-server", "supervisor", "supervisord", "docker", "containerd",
	// Mail.
	"postfix", "postfix@-", "exim4", "exim", "dovecot", "opendkim", "rspamd",
	// Access and schedules.
	"ssh", "sshd", "cron", "crond", "fail2ban", "crowdsec",
}

// One service per PHP version, and per version or cluster of PostgreSQL.
var versionedService = regexp.MustCompile(`^((ea-|plesk-)?php[0-9.]*(-php)?-fpm|postgresql-[0-9.]+|postgresql@[0-9.]+-[A-Za-z0-9_.-]+)$`)

// An instance can run without a file of its own, so systemd is asked for
// these as well.
var servicePatterns = []string{"php*-fpm.service", "postgresql@*.service"}

var serviceProperties = "--property=Id,LoadState,ActiveState,SubState,Type,ActiveEnterTimestamp,InactiveEnterTimestamp,StateChangeTimestamp"

var serviceStates = []string{"active", "reloading", "activating", "inactive", "failed", "deactivating"}

func isKnownService(name string) bool {
	return slices.Contains(knownServices, name) || versionedService.MatchString(name)
}

// installedServices finds the known services that have a unit file or that
// another unit asks for. A service that is stopped and disabled is only in
// systemd's memory when it is asked for by name.
func installedServices(root string) []string {
	var names []string
	socket := false
	for _, dir := range []string{"etc/systemd/system", "run/systemd/system", "run/systemd/generator", "run/systemd/generator.late", "usr/local/lib/systemd/system", "usr/lib/systemd/system", "lib/systemd/system"} {
		dir = filepath.Join(root, dir)
		wanted, _ := filepath.Glob(filepath.Join(dir, "*.wants"))
		for _, folder := range append([]string{dir}, wanted...) {
			entries, _ := os.ReadDir(folder)
			for _, entry := range entries {
				file := entry.Name()
				if folder != dir && (file == "ssh.socket" || file == "sshd.socket") {
					socket = true
				}
				if name, ok := strings.CutSuffix(file, ".service"); ok && isKnownService(name) {
					names = append(names, name)
				}
			}
		}
	}
	slices.Sort(names)
	names = slices.Compact(names)
	if socket {
		// The socket starts it at the first connection. Until then stopped is
		// how it should be.
		names = slices.DeleteFunc(names, func(name string) bool { return name == "ssh" || name == "sshd" })
	}
	return names
}

func systemctl(ctx context.Context, args ...string) (string, error) {
	path := "/usr/bin/systemctl"
	if !exists(path) {
		path = "/bin/systemctl"
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, path, args...)
	// The dates below are only readable in this language and timezone.
	cmd.Env = []string{"LC_ALL=C", "TZ=UTC", "PATH=/usr/bin:/bin"}
	cmd.WaitDelay = time.Second
	output, err := cmd.Output()
	return string(output), err
}

// services reports which of the known services run. It returns nil when the
// owner leaves them out, or when systemd is not there or gives no answer: an
// empty list would say that every service is gone. An installation for one
// account says nothing about the services of the machine.
func services(ctx context.Context, c Config, root string, ask func(context.Context, ...string) (string, error)) []Service {
	if c.Mode != "system" || c.skips(SkipServices) || !exists(filepath.Join(root, "run/systemd/system")) {
		return nil
	}
	installed := installedServices(root)
	args := []string{"show", "--no-pager", serviceProperties, "--"}
	for _, name := range installed {
		args = append(args, name+".service")
	}
	output, err := ask(ctx, append(args, servicePatterns...)...)
	if err != nil || strings.TrimSpace(output) == "" && len(installed) > 0 {
		return nil
	}
	return parseServices(output)
}

func parseServices(output string) []Service {
	found := []Service{}
	for block := range strings.SplitSeq(strings.TrimSpace(output), "\n\n") {
		unit := map[string]string{}
		for line := range strings.SplitSeq(block, "\n") {
			key, value, _ := strings.Cut(line, "=")
			unit[key] = value
		}
		// The Id is the real name behind an alias, which need not be a known one.
		name := strings.TrimSuffix(unit["Id"], ".service")
		if unit["LoadState"] != "loaded" || !isKnownService(name) || !slices.Contains(serviceStates, unit["ActiveState"]) {
			continue
		}
		// Debian starts the instances of PostgreSQL and Postfix through a unit
		// that ends at once and stays "active", whatever its instances do.
		if unit["Type"] == "oneshot" || slices.ContainsFunc(found, func(s Service) bool { return s.Unit == name }) {
			continue
		}
		since := unit["StateChangeTimestamp"]
		switch unit["ActiveState"] {
		case "active", "reloading":
			since = unit["ActiveEnterTimestamp"]
		case "inactive", "failed":
			since = unit["InactiveEnterTimestamp"]
		}
		service := Service{Unit: name, Active: unit["ActiveState"], Sub: limit(unit["SubState"], 32)}
		if at, err := time.Parse("Mon 2006-01-02 15:04:05 MST", since); err == nil {
			service.Since = ptr(at.Unix())
		}
		found = append(found, service)
	}
	slices.SortFunc(found, func(a, b Service) int { return strings.Compare(a.Unit, b.Unit) })
	return found[:min(len(found), maxServices)]
}
