// Package pkglifecycle holds the lifecycle mechanics shared by the adapter and
// plugin runtimes: environment copying, runner guard hints, package and data
// directory disposal, session-wait polling, and the install/autostart
// orchestration skeleton.
//
// It deliberately contains no start/stop/uninstall state machines. Those differ
// between adapters and plugins (runner key handling, bootstrap tokens, runtime
// validation, uninstall row deletion) and stay in each runtime.
package pkglifecycle

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
)

// CopyEnv copies the package-declared environment and drops the guard-port
// hint. RELAYBOT_GUARD_PORTS is a startup hint for the runner, never child
// configuration, so it must not reach the process.
func CopyEnv(source map[string]string, guardKey string) map[string]string {
	env := make(map[string]string, len(source)+8)
	for name, value := range source {
		if strings.EqualFold(name, guardKey) {
			continue
		}
		env[name] = value
	}
	return env
}

// BuildGuard describes the stale instances of one package for the runner.
// packageDir is the installed version directory (<packages>/<id>/<version>);
// the guard root is its parent (<packages>/<id>). private lists package-relative
// executables shipped alongside the entry; relative paths that escape
// packageDir are ignored. A nil private is valid and yields an entry-only guard.
func BuildGuard(entry string, private []string, packageDir string, ports []string) *pluginrunner.GuardSpec {
	paths := []string{entry}
	names := []string{filepath.Base(entry)}
	for _, entry := range private {
		relative := filepath.Clean(filepath.FromSlash(entry))
		if relative == "." || relative == ".." ||
			strings.HasPrefix(relative, ".."+string(filepath.Separator)) ||
			filepath.IsAbs(relative) {
			continue
		}
		candidate := filepath.Join(packageDir, relative)
		paths = append(paths, candidate)
		names = append(names, filepath.Base(candidate))
	}
	return &pluginrunner.GuardSpec{
		Paths: paths,
		Root:  filepath.Dir(packageDir),
		Names: names,
		Ports: ports,
	}
}

// RemovePackageDir deletes an installed package tree. An empty packages root or
// a missing directory is a no-op.
func RemovePackageDir(packages, id string) error {
	if packages == "" {
		return nil
	}
	path := filepath.Join(packages, id)
	if _, err := os.Stat(path); os.IsNotExist(err) {
		return nil
	}
	return os.RemoveAll(path)
}

// DisposeData applies the uninstall data disposition for one package:
//
//	keep    - leave the data directory in place
//	archive - move it to <data parent>/<archivePrefix>/<id>-<timestamp>
//	other   - delete it
//
// noun names the package kind in error text ("adapter" or "plugin"). A missing
// data directory is a no-op.
func DisposeData(dataDir, id, disposition, archivePrefix, noun string) error {
	source := filepath.Join(dataDir, id)
	if _, err := os.Stat(source); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect %s data: %w", noun, err)
	}
	switch disposition {
	case "keep":
		return nil
	case "archive":
		root := filepath.Join(filepath.Dir(dataDir), archivePrefix)
		if err := os.MkdirAll(root, 0o700); err != nil {
			return fmt.Errorf("create archive directory: %w", err)
		}
		target := filepath.Join(root, id+"-"+time.Now().Format("20060102-150405"))
		if err := os.Rename(source, target); err != nil {
			return fmt.Errorf("archive %s data: %w", noun, err)
		}
		return nil
	default:
		if err := os.RemoveAll(source); err != nil {
			return fmt.Errorf("delete %s data: %w", noun, err)
		}
		return nil
	}
}

// WaitSessionGone polls online until it reports the session gone, the wait
// budget expires (timeoutErr is returned), or ctx is cancelled. The caller
// supplies the wait budget so it can apply its own default.
func WaitSessionGone(ctx context.Context, online func() bool, wait, poll time.Duration, timeoutErr func() error) error {
	deadline := time.Now().Add(wait)
	for {
		if !online() {
			return nil
		}
		if time.Now().After(deadline) {
			return timeoutErr()
		}
		timer := time.NewTimer(poll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// InstallPackage is the shared install skeleton: it serialises installation,
// rejects a missing package root, runs the kind-specific extract/verify step,
// records the result and logs it. install must wrap extraction errors exactly
// as before; save may be nil when no store is configured.
func InstallPackage[T any](ctx context.Context, mu *sync.Mutex, packages, noun string,
	logger *slog.Logger, install func() (T, error), save func(context.Context, T) error,
	id func(T) string, version func(T) string) (T, error) {
	mu.Lock()
	defer mu.Unlock()
	var zero T
	if packages == "" {
		return zero, fmt.Errorf("%w: %s package directory is not configured", channel.ErrUnavailable, noun)
	}
	item, err := install()
	if err != nil {
		return zero, err
	}
	if save != nil {
		if err := save(ctx, item); err != nil {
			return zero, err
		}
	}
	logger.Info(noun+" package installed", noun, id(item), "version", version(item))
	return item, nil
}

// StartAutostart launches every installed package marked autostart. It runs in
// the background at host startup; a failure for one package is logged and does
// not stop the others.
func StartAutostart[T any](ctx context.Context, noun string, logger *slog.Logger,
	configured func() bool, list func(context.Context) ([]T, error),
	autostart func(T) bool, id func(T) string, start func(context.Context, string) error) {
	if !configured() {
		return
	}
	items, err := list(ctx)
	if err != nil {
		logger.Warn("list installed "+noun+"s", "error", err)
		return
	}
	for _, item := range items {
		if !autostart(item) {
			continue
		}
		if err := start(ctx, id(item)); err != nil {
			logger.Warn("autostart "+noun, noun, id(item), "error", err)
		}
	}
}
