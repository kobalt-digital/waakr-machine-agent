package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/kobalt-digital/waakr-agent/machine/internal/agent"
	"github.com/kobalt-digital/waakr-agent/machine/internal/update"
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
		return agent.Configure(os.Getenv("WAAKR_MACHINE_CONFIG"), os.Getenv("WAAKR_INSTALL_MODE"), os.Getenv("WAAKR_KEY"), os.Getenv("WAAKR_URL"), cmd == "rotate-key")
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
	case "confirm-restore":
		return agent.ConfirmRestore(c, os.Getenv("WAAKR_CONFIRMED_SLOT"))
	case "handover":
		return agent.MarkHandover(c, os.Getenv("WAAKR_CONFIRMED_SLOT"))
	case "run", "tick":
		return agent.NewRunner().Run(ctx, c, cmd == "tick")
	case "self-update", "rollback":
		m, err := update.Installed(os.Args[0])
		if err != nil {
			return err
		}
		if cmd == "rollback" {
			return m.Rollback(ctx)
		}
		return m.Upgrade(ctx, func(version string, at time.Time) bool { return agent.Healthy(c, version, at) })
	default:
		usage()
	}
	return nil
}
func usage() {
	fmt.Fprintln(os.Stderr, "Usage: waakr-machine run|tick|doctor|version|self-update|rollback")
	os.Exit(2)
}
