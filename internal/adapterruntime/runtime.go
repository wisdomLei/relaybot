// Package adapterruntime is the host-side lifecycle for installed adapter
// packages. Installation only validates, extracts and records a package; the
// shared local runner launches the process on explicit request or autostart.
package adapterruntime

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/channel"
	"github.com/wisdomLei/relaybot/internal/adapterpkg"
	"github.com/wisdomLei/relaybot/internal/extserver"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
	"github.com/wisdomLei/relaybot/internal/store"
)

const (
	adapterShutdownWait = 5 * time.Second
	adapterRemovalPoll  = 100 * time.Millisecond
	runnerKeyPrefix     = "adapter-"
	runnerKeyMaxLength  = 80
)

// Uninstall data dispositions. They match the plugin uninstall choices.
const (
	UninstallKeep    = "keep"
	UninstallArchive = "archive"
	UninstallDelete  = "delete"
)

// adapterIDPattern mirrors the manifest id rule. The panel passes the id as a
// path value, so it is revalidated before it becomes a filesystem path.
var adapterIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)

// Runtime owns adapter installation records and process lifecycle. Session
// lookup is read-only: it lets Stop/Uninstall ask a registered adapter to exit
// gracefully before the runner terminates the process.
type Runtime struct {
	logger *slog.Logger
	store  *store.Store

	installMu     sync.Mutex
	packages      string // <data>/packages/adapters
	data          string // <data>/adapters
	runner        *pluginrunner.Client
	hostURL       string
	extensionURL  string // host:port for the extension protocol
	tokenFilePath string // bootstrap token file, never the token value
	listenURL     string // http://<listen> for new adapters
	sessionFor    func(adapterID string) (extserver.PluginSession, bool)
	shutdownWait  time.Duration
}

func New(st *store.Store, logger *slog.Logger) *Runtime {
	if logger == nil {
		logger = slog.Default()
	}
	return &Runtime{
		logger:       logger.With("component", "adapters"),
		store:        st,
		shutdownWait: adapterShutdownWait,
	}
}

// SetInstaller wires the adapter package directory, private data directory,
// local runner and the host URL adapters should register against. A nil runner
// leaves installation records usable but disables start/stop/restart.
func (r *Runtime) SetInstaller(packagesDir, dataDir string, runner *pluginrunner.Client, hostURL string) {
	r.installMu.Lock()
	defer r.installMu.Unlock()
	r.packages = packagesDir
	r.data = dataDir
	r.runner = runner
	r.hostURL = strings.TrimRight(hostURL, "/")
}

// SetHostRuntime injects the host-side registration details adapters need.
// listenAddr is the bound panel/extension address (host:port); tokenFile is the
// bootstrap token file path. The token value itself is deliberately never
// passed through an environment variable or logged.
func (r *Runtime) SetHostRuntime(listenAddr, tokenFile string) {
	r.installMu.Lock()
	defer r.installMu.Unlock()
	listenAddr = strings.TrimSpace(listenAddr)
	r.extensionURL = hostPortOf(listenAddr)
	r.tokenFilePath = strings.TrimSpace(tokenFile)
	if r.extensionURL != "" {
		r.listenURL = "http://" + r.extensionURL
	}
}

// SetSessionLookup injects the live extension session lookup. It is optional:
// without it stop/uninstall fall back to the runner only.
func (r *Runtime) SetSessionLookup(lookup func(string) (extserver.PluginSession, bool)) {
	r.sessionFor = lookup
}

func (r *Runtime) RunnerConfigured() bool {
	if r == nil || r.runner == nil {
		return false
	}
	return r.runner.Configured() && r.hostURL != ""
}

// PreviewPackage reads adapter.json and hashes without extracting or executing.
func (r *Runtime) PreviewPackage(zipPath string) (adapterpkg.Preview, error) {
	return adapterpkg.PreviewPackage(zipPath)
}

// InstallPackage extracts a validated adapter package and records it.
// Installation never starts the process.
func (r *Runtime) InstallPackage(ctx context.Context, zipPath string) (store.AdapterInstallation, error) {
	r.installMu.Lock()
	defer r.installMu.Unlock()
	if r.packages == "" {
		return store.AdapterInstallation{}, fmt.Errorf("%w: adapter package directory is not configured", channel.ErrUnavailable)
	}
	pkg, err := adapterpkg.Install(zipPath, r.packages)
	if err != nil {
		return store.AdapterInstallation{}, fmt.Errorf("%w: %v", channel.ErrInvalid, err)
	}
	if err := adapterpkg.VerifyExecutable(pkg.Entry, pkg.ExecutableHash); err != nil {
		return store.AdapterInstallation{}, fmt.Errorf("%w: %v", channel.ErrInvalid, err)
	}
	item := store.AdapterInstallation{
		AdapterID: pkg.ID, Version: pkg.Version, DisplayName: pkg.DisplayName,
		Entry: pkg.Entry, Args: pkg.Args, Env: pkg.Env, Autostart: pkg.Autostart,
		Manifest: pkg.Manifest, PackageHash: pkg.PackageHash,
		ExecutableHash: pkg.ExecutableHash,
		PlatformOS:     pkg.Platform.OS, PlatformArch: pkg.Platform.Arch,
		Private: pkg.Private,
	}
	if r.store != nil {
		if err := r.store.SaveAdapterInstallation(ctx, item); err != nil {
			return store.AdapterInstallation{}, err
		}
	}
	r.logger.Info("adapter package installed", "adapter", pkg.ID, "version", pkg.Version)
	return item, nil
}

// StartInstalled asks the runner to launch an installed adapter. The runner key
// is "adapter-<id>"; the process receives only host-owned environment keys plus
// the adapter's own env from adapter.json.
func (r *Runtime) StartInstalled(ctx context.Context, adapterID string) error {
	key, err := adapterRunnerKey(adapterID)
	if err != nil {
		return err
	}
	if !r.RunnerConfigured() {
		return fmt.Errorf("%w: adapter runner is not configured", channel.ErrUnavailable)
	}
	if r.store == nil {
		return fmt.Errorf("%w: adapter installation store is not configured", channel.ErrUnavailable)
	}
	if r.packages == "" || r.data == "" {
		return fmt.Errorf("%w: adapter package or data directory is not configured", channel.ErrUnavailable)
	}
	item, found, err := r.store.AdapterInstallation(ctx, adapterID)
	if err != nil {
		return err
	}
	if !found {
		return fmt.Errorf("%w: adapter %q is not installed", channel.ErrNotFound, adapterID)
	}
	if err := adapterpkg.VerifyExecutable(item.Entry, item.ExecutableHash); err != nil {
		return fmt.Errorf("%w: %v", channel.ErrPermission, err)
	}
	// The package root is <packages>/<id>/<version>, not the entry's directory:
	// an entry like bin/adapter.exe must still run with the package root as its
	// working directory and RELAYBOT_ADAPTER_PACKAGE_DIR.
	packageDir := filepath.Join(r.packages, adapterID, item.Version)
	if !containsPath(packageDir, item.Entry) {
		return fmt.Errorf("%w: adapter entry %q is outside its package directory",
			channel.ErrInvalid, item.Entry)
	}
	dataDir := filepath.Join(r.data, adapterID)
	if err := os.MkdirAll(dataDir, 0o700); err != nil {
		return fmt.Errorf("create adapter data directory: %w", err)
	}
	env := make(map[string]string, len(item.Env)+7)
	for name, value := range item.Env {
		// RELAYBOT_GUARD_PORTS is a startup guard hint for the runner, not
		// child configuration.
		if strings.EqualFold(name, pluginrunner.GuardEnvKey) {
			continue
		}
		env[name] = value
	}
	// These keys are host-owned: a package cannot point its process at another
	// host, impersonate another adapter, or escape its package/data directory.
	// The legacy extension keys are what existing adapters already read; the
	// adapter-specific keys are the clearer contract for new packages.
	if r.extensionURL != "" {
		env["RELAYBOT_EXT_URL"] = r.extensionURL
	}
	if r.tokenFilePath != "" {
		// A path, not the token value: the runner process environment and logs
		// must never carry the credential itself.
		env["RELAYBOT_EXT_TOKEN_FILE"] = r.tokenFilePath
	}
	env["RELAYBOT_DATA_DIR"] = dataDir
	env["RELAYBOT_ADAPTER_ID"] = adapterID
	env["RELAYBOT_ADAPTER_PACKAGE_DIR"] = packageDir
	env["RELAYBOT_ADAPTER_DATA_DIR"] = dataDir
	env["RELAYBOT_HOST_URL"] = r.adapterHostURL()
	_, err = r.runner.Start(ctx, pluginrunner.StartRequest{
		PluginID: key,
		Entry:    item.Entry,
		Args:     item.Args,
		Env:      env,
		// Run from the package directory so adapters that resolve private
		// runtimes or relative data paths stay inside the installed package.
		WorkDir: packageDir,
		// An empty Runtime means the default process runtime. Adapter packages
		// always launch their public entry as a child executable.
		Guard: adapterGuard(item, packageDir),
	})
	return err
}

// adapterGuard tells the runner which leftovers would be a duplicate of this
// adapter: its entry executable, every private executable it ships (the
// platform core such as golem-core), any executable with the same base name
// under the adapter's package directory (an older installed version), and any
// fixed ports the package declares through RELAYBOT_GUARD_PORTS. The runner
// kills a stale match before starting, so two adapters cannot register at the
// same time, and refuses to start when a declared port is still taken.
func adapterGuard(item store.AdapterInstallation, packageDir string) *pluginrunner.GuardSpec {
	paths := []string{item.Entry}
	names := []string{filepath.Base(item.Entry)}
	for _, entry := range item.Private {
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
		Ports: pluginrunner.ParseGuardPorts(item.Env[pluginrunner.GuardEnvKey]),
	}
}

// StopInstalled asks a live adapter session to exit, then has the runner
// terminate whatever remains. A runner-managed adapter that ignores the
// shutdown frame is still stopped.
func (r *Runtime) StopInstalled(ctx context.Context, adapterID string) error {
	if r == nil {
		return fmt.Errorf("%w: adapter runtime is not configured", channel.ErrUnavailable)
	}
	key, err := adapterRunnerKey(adapterID)
	if err != nil {
		return err
	}
	online := r.shutdownSession(ctx, adapterID)
	if r.runner == nil || !r.runner.Configured() {
		if !online {
			return fmt.Errorf("%w: adapter runner is not configured", channel.ErrUnavailable)
		}
		// shutdownSession best-effort waits for the session to disappear. Without
		// a runner there is no fallback, so report a still-live adapter instead of
		// claiming it stopped.
		if r.sessionOnline(adapterID) {
			return fmt.Errorf("%w: adapter %q is still online and the runner is not configured",
				channel.ErrUnavailable, adapterID)
		}
		return nil
	}
	_, err = r.runner.Stop(ctx, key)
	return err
}

func (r *Runtime) RestartInstalled(ctx context.Context, adapterID string) error {
	if err := r.StopInstalled(ctx, adapterID); err != nil {
		return err
	}
	return r.StartInstalled(ctx, adapterID)
}

// SetAutostart records whether the runner should launch this adapter when the
// host starts. Only an installed package has the flag, so an unknown id is
// rejected instead of silently writing nothing.
func (r *Runtime) SetAutostart(ctx context.Context, adapterID string, autostart bool) error {
	if r.store == nil {
		return fmt.Errorf("%w: adapter installation store is not configured", channel.ErrUnavailable)
	}
	if _, found, err := r.store.AdapterInstallation(ctx, adapterID); err != nil {
		return err
	} else if !found {
		return fmt.Errorf("%w: adapter %q is not installed", channel.ErrNotFound, adapterID)
	}
	return r.store.SetAdapterAutostart(ctx, adapterID, autostart)
}

func (r *Runtime) InstalledStatus(ctx context.Context, adapterID string) (pluginrunner.Status, error) {
	key, err := adapterRunnerKey(adapterID)
	if err != nil {
		return pluginrunner.Status{}, err
	}
	if !r.RunnerConfigured() {
		return pluginrunner.Status{}, fmt.Errorf("%w: adapter runner is not configured", channel.ErrUnavailable)
	}
	return r.runner.Status(ctx, key)
}

func (r *Runtime) InstalledLogs(ctx context.Context, adapterID string, tail int) (string, error) {
	key, err := adapterRunnerKey(adapterID)
	if err != nil {
		return "", err
	}
	if !r.RunnerConfigured() {
		return "", fmt.Errorf("%w: adapter runner is not configured", channel.ErrUnavailable)
	}
	return r.runner.Logs(ctx, key, tail)
}

func (r *Runtime) ListInstalled(ctx context.Context) ([]store.AdapterInstallation, error) {
	if r.store == nil {
		return nil, nil
	}
	return r.store.ListAdapterInstallations(ctx)
}

// StartAutostart launches every installed adapter marked autostart. It runs in
// the background at host startup; a failure for one adapter is logged and does
// not stop the others.
func (r *Runtime) StartAutostart(ctx context.Context) {
	if !r.RunnerConfigured() {
		return
	}
	items, err := r.ListInstalled(ctx)
	if err != nil {
		r.logger.Warn("list installed adapters", "error", err)
		return
	}
	for _, item := range items {
		if !item.Autostart {
			continue
		}
		if err := r.StartInstalled(ctx, item.AdapterID); err != nil {
			r.logger.Warn("autostart adapter", "adapter", item.AdapterID, "error", err)
		}
	}
}

// UninstallAdapter stops a live adapter, disposes its private data directory and
// removes its package and host row. If a live adapter does not exit after the
// shutdown frame, the uninstall aborts instead of deleting data underneath it.
func (r *Runtime) UninstallAdapter(ctx context.Context, adapterID, disposition string) error {
	if !adapterIDPattern.MatchString(adapterID) {
		return fmt.Errorf("%w: invalid adapter id %q", channel.ErrInvalid, adapterID)
	}
	switch disposition {
	case UninstallKeep, UninstallArchive, UninstallDelete:
	default:
		return fmt.Errorf("%w: unknown data disposition %q", channel.ErrInvalid, disposition)
	}
	if r.data == "" {
		return fmt.Errorf("%w: adapter data directory is not configured", channel.ErrUnavailable)
	}
	key, err := adapterRunnerKey(adapterID)
	if err != nil {
		return err
	}

	installed, err := r.installationExists(ctx, adapterID)
	if err != nil {
		return err
	}
	online := r.sessionOnline(adapterID)
	if !installed && !online {
		return fmt.Errorf("%w: adapter %q is not installed", channel.ErrNotFound, adapterID)
	}
	if online {
		if err := r.stopSession(ctx, adapterID); err != nil {
			return err
		}
	}
	// A runner-managed process can outlive its session briefly. Stop it before
	// deleting the package or data directory.
	if r.runner != nil && r.runner.Configured() {
		if _, err := r.runner.Stop(ctx, key); err != nil {
			return fmt.Errorf("stop adapter process: %w", err)
		}
	}
	if err := r.uninstallData(adapterID, disposition); err != nil {
		return err
	}
	if err := r.removePackageDir(adapterID); err != nil {
		return err
	}
	if r.store != nil {
		if err := r.store.DeleteAdapterInstallation(ctx, adapterID); err != nil {
			return fmt.Errorf("delete adapter installation: %w", err)
		}
	}
	r.logger.Info("adapter uninstalled", "adapter", adapterID, "data", disposition)
	return nil
}

func (r *Runtime) installationExists(ctx context.Context, adapterID string) (bool, error) {
	if r.store == nil {
		return false, nil
	}
	_, found, err := r.store.AdapterInstallation(ctx, adapterID)
	return found, err
}

// shutdownSession asks the live session to exit and waits a bounded time. The
// returned bool reports whether a session was online when the call started.
func (r *Runtime) shutdownSession(ctx context.Context, adapterID string) bool {
	session, online := r.session(adapterID)
	if !online {
		return false
	}
	shutdownCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	_ = session.Shutdown(shutdownCtx, "adapter stopped")
	cancel()
	_ = r.waitSessionGone(ctx, adapterID)
	return true
}

// stopSession is the uninstall path: a shutdown error or a session that stays
// online aborts uninstall.
func (r *Runtime) stopSession(ctx context.Context, adapterID string) error {
	session, online := r.session(adapterID)
	if !online {
		return nil
	}
	if err := session.Shutdown(ctx, "adapter uninstalled"); err != nil {
		return fmt.Errorf("ask adapter to stop: %w", err)
	}
	if err := r.waitSessionGone(ctx, adapterID); err != nil {
		return err
	}
	return nil
}

func (r *Runtime) session(adapterID string) (extserver.PluginSession, bool) {
	if r.sessionFor == nil {
		return nil, false
	}
	return r.sessionFor(adapterID)
}

func (r *Runtime) sessionOnline(adapterID string) bool {
	_, online := r.session(adapterID)
	return online
}

func (r *Runtime) waitSessionGone(ctx context.Context, adapterID string) error {
	wait := r.shutdownWait
	if wait <= 0 {
		wait = adapterShutdownWait
	}
	deadline := time.Now().Add(wait)
	for {
		if !r.sessionOnline(adapterID) {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%w: adapter %q is still online; stop its process and retry",
				channel.ErrUnavailable, adapterID)
		}
		timer := time.NewTimer(adapterRemovalPoll)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

func (r *Runtime) uninstallData(adapterID, disposition string) error {
	source := filepath.Join(r.data, adapterID)
	if _, err := os.Stat(source); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return fmt.Errorf("inspect adapter data: %w", err)
	}
	switch disposition {
	case UninstallKeep:
		return nil
	case UninstallArchive:
		root := filepath.Join(filepath.Dir(r.data), "adapter-archive")
		if err := os.MkdirAll(root, 0o700); err != nil {
			return fmt.Errorf("create archive directory: %w", err)
		}
		target := filepath.Join(root, adapterID+"-"+time.Now().Format("20060102-150405"))
		if err := os.Rename(source, target); err != nil {
			return fmt.Errorf("archive adapter data: %w", err)
		}
		return nil
	default:
		if err := os.RemoveAll(source); err != nil {
			return fmt.Errorf("delete adapter data: %w", err)
		}
		return nil
	}
}

func (r *Runtime) removePackageDir(adapterID string) error {
	if r.packages == "" {
		return nil
	}
	path := filepath.Join(r.packages, adapterID)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return os.RemoveAll(path)
}

func (r *Runtime) adapterHostURL() string {
	if r.listenURL != "" {
		return r.listenURL
	}
	return r.hostURL
}

// hostPortOf accepts a listen value with or without a scheme and returns
// host:port. It also accepts a full public URL, so a configured host URL can be
// used as a fallback source.
func hostPortOf(value string) string {
	value = strings.TrimSpace(value)
	if value == "" {
		return ""
	}
	if parsed, err := url.Parse(value); err == nil && parsed.Host != "" {
		return parsed.Host
	}
	return strings.TrimPrefix(strings.TrimPrefix(value, "http://"), "https://")
}

// containsPath reports whether target is inside root. Both paths are compared
// after cleaning, so a package entry cannot point at a sibling directory.
func containsPath(root, target string) bool {
	absRoot, err := filepath.Abs(root)
	if err != nil {
		return false
	}
	absTarget, err := filepath.Abs(target)
	if err != nil {
		return false
	}
	relative, err := filepath.Rel(absRoot, absTarget)
	if err != nil {
		return false
	}
	return relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator))
}

func adapterRunnerKey(adapterID string) (string, error) {
	if !adapterIDPattern.MatchString(adapterID) {
		return "", fmt.Errorf("%w: invalid adapter id %q", channel.ErrInvalid, adapterID)
	}
	key := runnerKeyPrefix + adapterID
	if len(key) > runnerKeyMaxLength {
		return "", fmt.Errorf("%w: adapter runner key is too long", channel.ErrInvalid)
	}
	return key, nil
}
