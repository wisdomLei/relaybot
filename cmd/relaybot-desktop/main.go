//go:build windows

// Command relaybot-desktop is the standalone Windows desktop shell. It is a
// temporary test entry point; the release build will fold desktop.Run into
// cmd/relaybot so one executable serves the shell, host and runner.
package main

import (
	"flag"
	"fmt"
	"os"
	"time"

	"relaybot/internal/desktop"
)

func main() {
	// The desktop binary is the shell, not the host. Refuse child modes here
	// instead of recursively launching more shells when Executable points at
	// this same file.
	for _, arg := range os.Args[1:] {
		if arg == "--mode=host" || arg == "--mode=runner" ||
			arg == "-mode=host" || arg == "-mode=runner" {
			fmt.Fprintln(os.Stderr,
				"relaybot-desktop is the shell; host/runner modes are provided by the RelayBot host executable. Use -exe to point at it.")
			os.Exit(2)
		}
	}

	spec := desktop.Spec{}
	flag.StringVar(&spec.Root, "root", "", "install root (default: directory of -exe)")
	flag.StringVar(&spec.Executable, "exe", "", "host executable that supports --mode=host/--mode=runner (default: this executable)")
	flag.BoolVar(&spec.NoTray, "no-tray", false, "disable the notification-area icon")
	flag.BoolVar(&spec.NoBrowser, "no-browser", false, "do not open the panel or bootstrap page")
	flag.BoolVar(&spec.Silent, "silent", false, "do not show native error message boxes")
	startTimeout := flag.Duration("start-timeout", 60*time.Second, "how long to wait for the host to become healthy")
	shutdownTimeout := flag.Duration("shutdown-timeout", 30*time.Second, "how long to wait for graceful shutdown")
	flag.Parse()

	if spec.Executable == "" {
		if value := os.Getenv("RELAYBOT_DESKTOP_EXE"); value != "" {
			spec.Executable = value
		}
	}
	spec.StartTimeout = *startTimeout
	spec.ShutdownTimeout = *shutdownTimeout

	if err := desktop.Run(spec); err != nil {
		fmt.Fprintln(os.Stderr, "relaybot-desktop:", err)
		os.Exit(1)
	}
}
