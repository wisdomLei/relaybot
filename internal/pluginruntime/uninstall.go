package pluginruntime

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/extserver"
	"github.com/wisdomLei/relaybot/internal/pkglifecycle"
)

// Uninstall data dispositions. Uninstall never touches messages, conversations,
// contacts or audit history; it only removes this plugin's host rows and data
// directory.
const (
	UninstallKeep    = "keep"
	UninstallArchive = "archive"
	UninstallDelete  = "delete"
)

const (
	pluginShutdownWait = 5 * time.Second
	pluginRemovalPoll  = 100 * time.Millisecond
)

// pluginIDPattern mirrors the manifest id rule. The panel passes the id as a
// path value, so it is revalidated before it becomes a filesystem path.
var pluginIDPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{1,63}$`)

// UninstallPlugin stops a live plugin, disposes its data directory and removes
// its host rows. The plugin process is external: if it does not exit after a
// shutdown frame, the uninstall is aborted instead of deleting data underneath
// a running process.
func (r *Runtime) UninstallPlugin(ctx context.Context, pluginID, disposition string) error {
	if !pluginIDPattern.MatchString(pluginID) {
		return fmt.Errorf("%w: invalid plugin id %q", channel.ErrInvalid, pluginID)
	}
	switch disposition {
	case UninstallKeep, UninstallArchive, UninstallDelete:
	default:
		return fmt.Errorf("%w: unknown data disposition %q", channel.ErrInvalid, disposition)
	}

	r.mu.RLock()
	session, online := r.sessions[pluginID]
	r.mu.RUnlock()
	if online {
		if err := session.Shutdown(ctx, "plugin uninstalled"); err != nil {
			return fmt.Errorf("ask plugin to stop: %w", err)
		}
		if err := r.waitPluginGone(ctx, pluginID); err != nil {
			return err
		}
	}

	if err := pkglifecycle.DisposeData(r.data, pluginID, disposition,
		"plugin-archive", "plugin"); err != nil {
		return err
	}
	if err := pkglifecycle.RemovePackageDir(r.packages, pluginID); err != nil {
		return err
	}
	if r.store != nil {
		if err := r.store.DeletePluginState(ctx, pluginID); err != nil {
			return fmt.Errorf("delete plugin state: %w", err)
		}
	}
	r.logger.Info("plugin uninstalled", "plugin", pluginID, "data", disposition)
	return nil
}

func (r *Runtime) waitPluginGone(ctx context.Context, pluginID string) error {
	wait := r.shutdownWait
	if wait <= 0 {
		wait = pluginShutdownWait
	}
	return pkglifecycle.WaitSessionGone(ctx, func() bool {
		r.mu.RLock()
		defer r.mu.RUnlock()
		_, online := r.sessions[pluginID]
		return online
	}, wait, pluginRemovalPoll, func() error {
		return fmt.Errorf("%w: plugin %q is still online; stop its process and retry",
			channel.ErrUnavailable, pluginID)
	})
}

// PluginSessionFor exposes the live session for lifecycle control. The panel
// uses the runner for managed plugins; this is only for external processes.
func (r *Runtime) PluginSessionFor(pluginID string) (extserver.PluginSession, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	session, ok := r.sessions[pluginID]
	return session, ok
}
