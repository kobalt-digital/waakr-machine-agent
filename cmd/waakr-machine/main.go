package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/kobalt-digital/waakr-machine-agent/internal/agent"
	"github.com/kobalt-digital/waakr-machine-agent/internal/update"
)

func main() {
	if len(os.Args) != 2 {
		usage()
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	if err := execute(ctx, os.Args[1]); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func execute(ctx context.Context, cmd string) error {
	switch cmd {
	case "version":
		fmt.Println(agent.Version)
		return nil
	case "configure", "rotate-key":
		skip := strings.FieldsFunc(os.Getenv("WAAKR_SKIP"), func(r rune) bool { return r == ',' || r == ' ' })
		return agent.Configure(os.Getenv("WAAKR_MACHINE_CONFIG"), os.Getenv("WAAKR_INSTALL_MODE"), os.Getenv("WAAKR_KEY"), os.Getenv("WAAKR_URL"), skip, os.Getenv("WAAKR_UPDATES") != "off", cmd == "rotate-key")
	case "install-release":
		return update.Install(ctx, os.Getenv("WAAKR_INSTALL_ROOT"), os.Getenv("WAAKR_RELEASE_DIR"))
	}
	c, err := agent.LoadConfig("")
	if err != nil {
		return err
	}
	switch cmd {
	case "doctor":
		return agent.Doctor(c, os.Stdout)
	case "run", "tick":
		return agent.NewRunner().Run(ctx, c, cmd == "tick")
	case "self-update", "update", "rollback":
		// Cron runs self-update. The owner can always run update by hand.
		if cmd == "self-update" && !c.AutomaticUpdates() {
			fmt.Printf("Automatic updates are off in %s. The command update installs a new version.\n", c.File)
			return nil
		}
		m, err := update.Installed(os.Args[0])
		if cmd == "rollback" {
			if err != nil {
				return err
			}
			return m.Rollback(ctx)
		}
		if err == nil {
			err = m.Upgrade(ctx, func(version string, at time.Time) bool { return agent.Healthy(c, version, at) })
		}
		// Root may not update, and must not leave a file the agent cannot read.
		if os.Geteuid() == 0 {
			return err
		}
		if unrecorded := agent.RecordUpdate(c, err); unrecorded != nil {
			fmt.Fprintln(os.Stderr, "Could not record this for doctor:", unrecorded)
		}
		return err
	default:
		usage()
	}
	return nil
}
func usage() {
	fmt.Fprintln(os.Stderr, "Usage: waakr-machine run|tick|doctor|version|update|self-update|rollback")
	os.Exit(2)
}
