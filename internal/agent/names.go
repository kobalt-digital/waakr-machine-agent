package agent

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

var (
	php            = regexp.MustCompile("^php([0-9]+([.][0-9]+)?)?$")
	python         = regexp.MustCompile("^python([0-9]+([.][0-9]+)?)?$")
	fpmPool        = regexp.MustCompile(`^php-fpm[^:]*: pool (\S+)`)
	fpmMaster      = regexp.MustCompile("^php-fpm[^:]*: master")
	artisanCommand = regexp.MustCompile("^[a-zA-Z0-9_.:-]+$")
)

func limit(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	return strings.TrimSpace(string(r[:min(len(r), n)]))
}
func clean(s string) string {
	return limit(strings.Map(func(r rune) rune {
		switch {
		case r < 32 || r == 127:
			return -1
		case r == '/':
			return '-'
		}
		return r
	}, s), 64)
}

// program is the part of the kernel's name for a process that names the
// program. A process can change that name, and Node, npm and PM2 put a
// script, a folder or an argument behind it.
func program(comm string) string {
	comm = strings.TrimSpace(comm)
	if end := strings.IndexAny(comm, " \t/"); end >= 0 {
		comm = comm[:end]
	}
	return clean(strings.TrimSuffix(comm, ":"))
}

func normalized(comm, cmd string) string {
	name := program(comm)
	line := strings.TrimSpace(strings.ReplaceAll(cmd, "\x00", " "))
	var args []string
	if strings.ContainsRune(cmd, 0) {
		// An empty argument can be an option value. Preserve argv positions.
		args = strings.Split(strings.TrimSuffix(cmd, "\x00"), "\x00")
	} else {
		args = strings.Fields(cmd)
	}
	binary := ""
	if len(args) != 0 {
		binary = filepath.Base(args[0])
		args = args[1:]
	}
	if strings.HasPrefix(name, "php-fpm") || strings.HasPrefix(line, "php-fpm") || strings.HasPrefix(binary, "php-fpm") {
		if m := fpmPool.FindStringSubmatch(line); m != nil && clean(m[1]) != "" {
			return clean("php-fpm: " + m[1])
		}
		if fpmMaster.MatchString(line) {
			return "php-fpm: master"
		}
		return "php-fpm"
	}
	if php.MatchString(binary) {
		for i := 0; i < len(args); i++ {
			a := args[i]
			if slices.Contains([]string{"-r", "-B", "-R", "-F", "-E"}, a) {
				break
			}
			if a == "-d" || a == "-c" || a == "-z" {
				i++
				continue
			}
			if strings.HasPrefix(a, "-") {
				continue
			}
			if filepath.Base(a) == "artisan" && i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") && artisanCommand.MatchString(args[i+1]) {
				return clean("php artisan " + args[i+1])
			}
			break
		}
	}
	if binary == "node" {
		return scriptName("node", "node", args, "ci", []string{"-r", "--require", "--import", "--loader", "--env-file", "--conditions", "-C", "--title"}, []string{"--enable-source-maps", "--expose-gc", "--inspect", "--inspect-brk", "--no-deprecation", "--no-warnings", "--preserve-symlinks", "--trace-deprecation", "--trace-uncaught", "--trace-warnings", "--watch"})
	}
	if python.MatchString(binary) {
		if name == "" {
			name = "python"
		}
		return scriptName("python", name, args, "bBdEiIOPqsSuvx", []string{"-Q", "-W", "-X", "--check-hash-based-pycs"}, nil)
	}
	if name == "" {
		return "unknown"
	}
	return name
}

// Only expose the script basename. In particular, never mistake an inline
// program, an option value or a connection string for a script. What follows
// an option this does not know can be its value, so then the name stays that
// of the program. letters are the short options without a value.
func scriptName(prefix, fallback string, args []string, letters string, withValue, withoutValue []string) string {
	options := true
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "-" {
			return fallback
		}
		if options && strings.HasPrefix(a, "-") {
			if a == "--" {
				options = false
				continue
			}
			if slices.Contains(withValue, a) {
				i++
				continue
			}
			if strings.HasPrefix(a, "--") {
				key, _, hasValue := strings.Cut(a, "=")
				if slices.Contains([]string{"--eval", "--print", "--command"}, key) || !hasValue && !slices.Contains(withoutValue, key) {
					return fallback
				}
			} else if !(len(a) > 2 && slices.Contains(withValue, a[:2])) && strings.Trim(a[1:], letters) != "" {
				return fallback
			}
			continue
		}
		base := filepath.Base(a)
		if base == "" || base == "." || base == ".." || strings.ContainsAny(base, "=@?#") || strings.Contains(a, "://") {
			return fallback
		}
		return clean(prefix + " " + base)
	}
	return fallback
}
