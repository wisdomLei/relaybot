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

	"relaybot/internal/app"
	"relaybot/internal/config"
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
		}
	}

	mode := flag.String("mode", "", "process mode: host or runner (default: desktop shell on Windows, host elsewhere)")
	configPath := flag.String("config", "", "path to relaybot.json for host mode (relative paths resolve against the install root)")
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
