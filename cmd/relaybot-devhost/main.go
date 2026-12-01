// Command relaybot-devhost runs one plugin on a development machine and connects
// it to a relaybot host through the loopback development bridge.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"relaybot/adapters/golemplugin/devhost"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "relaybot-devhost:", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		server       = flag.String("server", "http://127.0.0.1:18081", "development bridge URL (loopback only)")
		tokenFile    = flag.String("token-file", "", "file containing the development bridge token")
		dir          = flag.String("dir", ".", "plugin directory containing plugin.json")
		manifestPath = flag.String("manifest", "", "plugin manifest path (defaults to <dir>/plugin.json)")
		dataDir      = flag.String("data-dir", ".relaybot-dev", "local data directory for the plugin")
		hostLabel    = flag.String("host-label", "", "label shown in the bridge panel (defaults to the hostname)")
		concurrency  = flag.Int("concurrency", 4, "local worker count and registered concurrency limit")
		timeout      = flag.Duration("timeout", 15*time.Second, "default invoke timeout when the server omits one")
		reconnectMin = flag.Duration("reconnect-min", time.Second, "minimum reconnect delay")
		reconnectMax = flag.Duration("reconnect-max", 30*time.Second, "maximum reconnect delay")
		verbose      = flag.Bool("verbose", false, "enable debug logging")
	)
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(logger)

	token, err := resolveToken(*tokenFile)
	if err != nil {
		return err
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()

	err = devhost.Run(ctx, devhost.Options{
		Dir: *dir, ManifestPath: *manifestPath, ServerURL: *server, Token: token,
		DataRoot: *dataDir, HostLabel: *hostLabel, Timeout: *timeout,
		Concurrency: *concurrency, ReconnectMin: *reconnectMin, ReconnectMax: *reconnectMax,
		Logger: logger,
	})
	if err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

func resolveToken(flagValue string) (string, error) {
	path := strings.TrimSpace(flagValue)
	explicit := path != ""
	if !explicit {
		path = strings.TrimSpace(os.Getenv("RELAYBOT_DEV_TOKEN_FILE"))
	}
	if path == "" {
		path = "dev-bridge.token"
	}
	value, err := os.ReadFile(path)
	if err == nil {
		token := strings.TrimSpace(string(value))
		if token == "" {
			return "", fmt.Errorf("token file %s is empty", path)
		}
		return token, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return "", fmt.Errorf("read token file %s: %w", path, err)
	}
	if explicit {
		return "", fmt.Errorf("token file %s does not exist", path)
	}
	if token := strings.TrimSpace(os.Getenv("RELAYBOT_DEV_TOKEN")); token != "" {
		return token, nil
	}
	return "", fmt.Errorf("dev bridge token not found: pass -token-file, set RELAYBOT_DEV_TOKEN_FILE, or place %s", path)
}
