// Command relaybot is the single user-visible executable for the host product.
// On Windows the default mode is the desktop shell, which starts the same
// executable with --mode=host and --mode=runner. On other platforms the default
// mode is the host process, ready to be supervised by systemd or an interactive
// terminal.
//
// Platform adapters and plugins are separate packages; they register over
// relaybot.ext/v1 and are never linked into this binary.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/wisdomLei/relaybot/internal/app"
	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/ctl"
	"github.com/wisdomLei/relaybot/internal/demo"
)

func main() {
	// Read-only subcommands must run before flag.Parse, which stops at the
	// first non-flag argument.
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "limits":
			runSubcommand("limits", runLimits, os.Args[2:])
			return
		case "spec":
			runSubcommand("spec", runSpec, os.Args[2:])
			return
		case "demo-seed":
			// Demo-only data seeding. It never runs as part of the normal host.
			runSubcommand("demo-seed", runDemoSeed, os.Args[2:])
			return
		case "ctl":
			// `relaybot ctl` drives plugin lifecycle through the loopback
			// control API; it is a client of a running host, not a mode.
			os.Exit(ctl.Run(os.Args[2:], os.Stdout, os.Stderr))
		}
	}

	mode := flag.String("mode", "", "process mode: host or runner (default: desktop shell on Windows, host elsewhere)")
	configPath := flag.String("config", "", "path to relaybot.json (host mode and the Windows desktop shell; relative paths resolve against the install root)")
	demoBehavior := flag.String("demo-behavior", "", "demo process behavior (empty registers; sleep stays unregistered)")
	demoManifestVersion := flag.String("demo-manifest-version", "", "demo process: report a different manifest version (install-conflict preview)")
	flag.Parse()

	var err error
	switch strings.ToLower(strings.TrimSpace(*mode)) {
	case "":
		// The release entry point. Windows shows the tray shell; elsewhere the
		// host runs in the foreground so a systemd unit or terminal can own it.
		err = runDefault(*configPath)
	case "host":
		err = runHost(*configPath)
	case "runner":
		err = app.RunRunner(context.Background())
	case "demo-process":
		// A seeded demo adapter/plugin package starts this executable in demo
		// mode. It is not a user-visible mode.
		err = demo.RunProcess(context.Background(), demo.ProcessOptions{
			Behavior:        *demoBehavior,
			ManifestVersion: *demoManifestVersion,
		})
	default:
		err = fmt.Errorf("unknown --mode %q (use host or runner)", *mode)
	}
	if err != nil {
		slog.Error("relaybot exited", "error", err, "mode", *mode)
		if errors.Is(err, app.ErrInvalidConfig) {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// runSubcommand runs one read-only subcommand and exits non-zero on failure.
// Asking for help is not a failure.
func runSubcommand(name string, run func([]string) error, args []string) {
	if err := run(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return
		}
		fmt.Fprintf(os.Stderr, "relaybot %s: %v\n", name, err)
		os.Exit(1)
	}
}

func runHost(configPath string) error {
	cfg, err := config.LoadWith(config.LoadOptions{ConfigPath: configPath})
	if err != nil {
		return err
	}
	return app.RunHost(context.Background(), cfg)
}
