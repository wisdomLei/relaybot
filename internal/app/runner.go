package app

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/wisdomLei/relaybot/internal/pluginrunner"
)

// ErrInvalidConfig marks a runner startup problem that should exit with a
// distinct status (2) from an unexpected runtime failure.
var ErrInvalidConfig = errors.New("invalid configuration")

// RunRunner supervises installed plugin processes on a loopback-only listener.
// The host never spawns plugin processes itself: it writes an install record
// and asks this runner to start/stop/restart the package.
//
// The runner does not know about permissions, settings or audit; those stay in
// the host.
func RunRunner(parent context.Context) error {
	if parent == nil {
		parent = context.Background()
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelInfo}))
	listen := env("RELAYBOT_RUNNER_LISTEN", "127.0.0.1:8791")
	token := strings.TrimSpace(os.Getenv("RELAYBOT_RUNNER_TOKEN"))
	if token == "" {
		return fmt.Errorf("%w: RELAYBOT_RUNNER_TOKEN is required", ErrInvalidConfig)
	}
	if !loopback(listen) {
		return fmt.Errorf("%w: runner must listen on loopback, got %q", ErrInvalidConfig, listen)
	}
	root := runnerPackageRoot()
	logs := env("RELAYBOT_RUNNER_LOG_DIR", filepath.Join("logs", "plugins"))
	dataRoot := runnerDataRoot(root)

	supervisor := pluginrunner.NewSupervisor(root, logs, token, logger)
	supervisor.SetScriptDataRoot(dataRoot)
	server := &http.Server{
		Addr:              listen,
		Handler:           supervisor.Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctx, stop := signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = server.Shutdown(shutdownCtx)
	}()
	logger.Info("plugin runner listening", "addr", listen, "package_root", root,
		"log_dir", logs, "plugin_data_dir", dataRoot)
	// The runner owns the processes it launched. Terminate them before the
	// process exits so adapters (and the platform cores they spawn) do not
	// become orphans. A hard kill skips this line, but the Job Object the
	// supervisor assigned them to is closed by the OS when the process dies.
	defer supervisor.Shutdown()
	if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// runnerPackageRoot is the package root shared by plugins and adapters. The new
// variable wins; the legacy plugin package variable still works and, when it
// points at the old <data>/plugin-packages directory, is widened to <data>.
func runnerPackageRoot() string {
	if value := strings.TrimSpace(os.Getenv("RELAYBOT_PACKAGE_ROOT")); value != "" {
		return value
	}
	legacy := strings.TrimSpace(os.Getenv("RELAYBOT_PLUGIN_PACKAGES_DIR"))
	if legacy == "" {
		return filepath.Join("data", "packages")
	}
	cleaned := filepath.Clean(legacy)
	// The old default was data/plugin-packages. Its parent is the data
	// directory; a legacy value that already names a package root is kept.
	if filepath.Base(cleaned) == "plugin-packages" || filepath.Base(cleaned) == "plugins" {
		return filepath.Dir(cleaned)
	}
	return cleaned
}

// runnerDataRoot is where the runner keeps per-plugin script storage. It must
// match the host's <data>/plugins/<id> layout so host uninstall removes it.
func runnerDataRoot(packageRoot string) string {
	return env("RELAYBOT_RUNNER_DATA_DIR", filepath.Join(filepath.Dir(packageRoot), "plugins"))
}

func env(name, fallback string) string {
	if value := strings.TrimSpace(os.Getenv(name)); value != "" {
		return value
	}
	return fallback
}

func loopback(address string) bool {
	host, _, err := net.SplitHostPort(address)
	if err != nil {
		return false
	}
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
