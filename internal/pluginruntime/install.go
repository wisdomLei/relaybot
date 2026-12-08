package pluginruntime

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/pkglifecycle"
	"github.com/wisdomLei/relaybot/internal/pluginpkg"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
	"github.com/wisdomLei/relaybot/internal/store"
)

// startTokenTTL is short on purpose: the runner issues the token immediately
// before launching the process, and registration should happen within a few
// seconds. A slow start can request a new token.
const startTokenTTL = 2 * time.Minute

// SetInstaller wires the package directory, the local runner and the host URL
// plugins should register against. Passing a nil runner leaves installation
// records usable but disables start/stop/restart.
func (r *Runtime) SetInstaller(packagesDir string, runner *pluginrunner.Client,
	hostURL string, issueToken func(pluginID string, ttl time.Duration) (string, error)) {
	r.installMu.Lock()
	defer r.installMu.Unlock()
	r.packages = packagesDir
	r.runner = runner
	r.hostURL = strings.TrimRight(hostURL, "/")
	r.issueStartToken = issueToken
}

func (r *Runtime) RunnerConfigured() bool {
	if r == nil || r.runner == nil {
		return false
	}
	return r.runner.Configured() && r.hostURL != ""
}

// PreviewPackage reads plugin.json and hashes without extracting or executing.
func (r *Runtime) PreviewPackage(zipPath string) (pluginpkg.Preview, error) {
	return pluginpkg.PreviewPackage(zipPath)
}

// InstallPackage extracts a plugin package and records it. Installation never
// starts the process; the administrator starts it explicitly after reviewing
// the manifest.
func (r *Runtime) InstallPackage(ctx context.Context, zipPath string) (store.PluginInstallation, error) {
	return pkglifecycle.InstallPackage(ctx, &r.installMu, r.packages, "plugin", r.logger,
		func() (store.PluginInstallation, error) {
			pkg, err := pluginpkg.Install(zipPath, r.packages)
			if err != nil {
				return store.PluginInstallation{}, fmt.Errorf("%w: %v", channel.ErrInvalid, err)
			}
			if err := pluginpkg.VerifyExecutable(pkg.Entry, pkg.ExecutableHash); err != nil {
				return store.PluginInstallation{}, fmt.Errorf("%w: %v", channel.ErrInvalid, err)
			}
			return store.PluginInstallation{
				PluginID: pkg.ID, Version: pkg.Version, DisplayName: pkg.DisplayName,
				Entry: pkg.Entry, Args: pkg.Args, Env: pkg.Env, Autostart: pkg.Autostart,
				Manifest: pkg.Manifest, PackageHash: pkg.PackageHash, ExecutableHash: pkg.ExecutableHash,
				Runtime: pkg.Runtime, Engine: pkg.Engine,
				Limits: pkg.Limits, RuntimePermissions: pkg.Permissions,
			}, nil
		},
		func(ctx context.Context, item store.PluginInstallation) error {
			if r.store == nil {
				return nil
			}
			return r.store.SavePluginInstallation(ctx, item)
		},
		func(item store.PluginInstallation) string { return item.PluginID },
		func(item store.PluginInstallation) string { return item.Version },
	)
}

// StartInstalled asks the runner to launch an installed package. The
// registration token is bound to this plugin id and expires quickly.
func (r *Runtime) StartInstalled(ctx context.Context, pluginID string) error {
	if !r.RunnerConfigured() {
		return fmt.Errorf("%w: plugin runner is not configured", channel.ErrUnavailable)
	}
	item, found, err := r.store.PluginInstallation(ctx, pluginID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: plugin %q is not installed", channel.ErrNotFound, pluginID)
	}
	// A script entry is a regular file, not a child executable, but the same
	// content hash still proves the file the administrator installed was not
	// replaced after installation.
	if err := pluginpkg.VerifyExecutable(item.Entry, item.ExecutableHash); err != nil {
		return fmt.Errorf("%w: %v", channel.ErrPermission, err)
	}
	runtimeName := item.Runtime
	if runtimeName == "" {
		runtimeName = pluginpkg.RuntimeProcess
	}
	switch runtimeName {
	case pluginpkg.RuntimeProcess:
		if item.Engine != "" {
			return fmt.Errorf("%w: process plugin %q declares engine %q",
				channel.ErrInvalid, pluginID, item.Engine)
		}
	case pluginpkg.RuntimeScript:
		if item.Engine == "" {
			return fmt.Errorf("%w: script plugin %q has no engine", channel.ErrInvalid, pluginID)
		}
		if item.Engine != pluginpkg.EngineJS {
			return fmt.Errorf("%w: unsupported script engine %q", channel.ErrInvalid, item.Engine)
		}
	default:
		return fmt.Errorf("%w: unsupported plugin runtime %q", channel.ErrInvalid, runtimeName)
	}
	// The package's own env, minus RELAYBOT_GUARD_PORTS: that key is a startup
	// guard hint for the runner, not child configuration.
	env := pkglifecycle.CopyEnv(item.Env, pluginrunner.GuardEnvKey)
	token := ""
	if r.issueStartToken != nil {
		token, err = r.issueStartToken(pluginID, startTokenTTL)
		if err != nil {
			return err
		}
	}
	// These keys are host-owned: a package cannot point its process at another
	// host, reuse a stale credential, or choose its own storage location.
	env["RELAYBOT_HOST_URL"] = r.hostURL
	env["RELAYBOT_PLUGIN_ID"] = pluginID
	env["RELAYBOT_PLUGIN_DATA_DIR"] = pluginrunner.PluginDataDir(r.data, pluginID)
	if token != "" {
		env["RELAYBOT_BOOTSTRAP_TOKEN"] = token
	}
	var guard *pluginrunner.GuardSpec
	if runtimeName == pluginpkg.RuntimeProcess {
		// A process plugin is single-instance per id: kill an executable left
		// behind by an earlier host/runner generation before launching, and
		// refuse to start when a declared fixed port is still taken. Plugins
		// ship no private executables, so the guard is entry-only.
		guard = pkglifecycle.BuildGuard(item.Entry, nil,
			pluginpkg.PackageDir(r.packages, pluginID, item.Version),
			pluginrunner.ParseGuardPorts(item.Env[pluginrunner.GuardEnvKey]))
	}
	_, err = r.runner.Start(ctx, pluginrunner.StartRequest{
		PluginID: pluginID, Entry: item.Entry, Args: item.Args, Env: env,
		// Run from the package root, not the entry's directory: a bin/<x>.exe
		// entry must still resolve package-root files such as plugin.json
		// relative to its working directory. This mirrors adapterruntime.
		WorkDir: pluginpkg.PackageDir(r.packages, pluginID, item.Version),
		Runtime: runtimeName, Engine: item.Engine,
		Limits: item.Limits, Permissions: item.RuntimePermissions,
		// The runner registers the approved installer manifest unchanged so the
		// host sees exactly the same plugin session as a native plugin.
		Manifest: append([]byte(nil), item.Manifest...),
		Guard:    guard,
	})
	return err
}

// StopInstalled asks the live session to exit and then has the runner terminate
// whatever remains. A plugin that ignores shutdown is still stopped.
func (r *Runtime) StopInstalled(ctx context.Context, pluginID string) error {
	if r == nil || r.runner == nil {
		return fmt.Errorf("%w: plugin runner is not configured", channel.ErrUnavailable)
	}
	r.mu.RLock()
	session, online := r.sessions[pluginID]
	r.mu.RUnlock()
	if online {
		shutdownCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
		_ = session.Shutdown(shutdownCtx, "plugin stopped")
		cancel()
		_ = r.waitPluginGone(ctx, pluginID)
	}
	if !r.runner.Configured() {
		if online {
			return nil
		}
		return fmt.Errorf("%w: plugin runner is not configured", channel.ErrUnavailable)
	}
	_, err := r.runner.Stop(ctx, pluginID)
	return err
}

func (r *Runtime) RestartInstalled(ctx context.Context, pluginID string) error {
	if err := r.StopInstalled(ctx, pluginID); err != nil {
		return err
	}
	return r.StartInstalled(ctx, pluginID)
}

// SetAutostart records whether the runner should launch this plugin when the
// host starts. Only an installed package has the flag.
func (r *Runtime) SetAutostart(ctx context.Context, pluginID string, autostart bool) error {
	if r.store == nil {
		return fmt.Errorf("%w: plugin installation store is not configured", channel.ErrUnavailable)
	}
	if _, found, err := r.store.PluginInstallation(ctx, pluginID); err != nil {
		return err
	} else if !found {
		return fmt.Errorf("%w: plugin %q is not installed", channel.ErrNotFound, pluginID)
	}
	return r.store.SetPluginAutostart(ctx, pluginID, autostart)
}

func (r *Runtime) InstalledStatus(ctx context.Context, pluginID string) (pluginrunner.Status, error) {
	if !r.RunnerConfigured() {
		return pluginrunner.Status{}, fmt.Errorf("%w: plugin runner is not configured", channel.ErrUnavailable)
	}
	return r.runner.Status(ctx, pluginID)
}

func (r *Runtime) InstalledLogs(ctx context.Context, pluginID string, tail int) (string, error) {
	if !r.RunnerConfigured() {
		return "", fmt.Errorf("%w: plugin runner is not configured", channel.ErrUnavailable)
	}
	return r.runner.Logs(ctx, pluginID, tail)
}

func (r *Runtime) ListInstalled(ctx context.Context) ([]store.PluginInstallation, error) {
	if r.store == nil {
		return nil, nil
	}
	return r.store.ListPluginInstallations(ctx)
}

// StartAutostart launches every installed package marked autostart. It runs in
// the background at host startup; a failure for one plugin is logged and does
// not stop the others.
func (r *Runtime) StartAutostart(ctx context.Context) {
	pkglifecycle.StartAutostart(ctx, "plugin", r.logger, r.RunnerConfigured, r.ListInstalled,
		func(item store.PluginInstallation) bool { return item.Autostart },
		func(item store.PluginInstallation) string { return item.PluginID },
		r.StartInstalled)
}
