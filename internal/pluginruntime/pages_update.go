package pluginruntime

import (
	"context"
	"fmt"
	"time"

	"github.com/wisdomLei/relaybot/internal/extserver"
	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

const (
	// pagesUpdatesPerHour bounds a plugin's runtime page churn. It is a memory
	// budget, not a security boundary: the host still validates every update.
	pagesUpdatesPerHour = 30
	pagesUpdateWindow   = time.Hour
)

// UpdatePages implements the host side of POST /v1/pages. It validates the
// whole batch, enforces the per-plugin hourly limit, and replaces the plugin's
// page table atomically. Any failure leaves the previous table intact.
func (r *Runtime) UpdatePages(ctx context.Context, session extserver.PluginSession,
	pages []protocol.PageDescriptor) ([]protocol.PageDescriptor, error) {
	if session == nil || session.Kind() != protocol.KindPlugin {
		return nil, fmt.Errorf("%w: only plugin sessions may update pages", channel.ErrUnsupported)
	}
	pluginID := session.ExtensionID()
	if err := protocol.ValidatePages(pages); err != nil {
		return nil, fmt.Errorf("%w: %v", channel.ErrInvalid, err)
	}
	if !r.allowPageUpdate(pluginID) {
		r.logger.Warn("plugin pages update rate limited", "plugin", pluginID, "limit", pagesUpdatesPerHour)
		return nil, fmt.Errorf("%w: plugin pages may change at most %d times per hour",
			channel.ErrRateLimited, pagesUpdatesPerHour)
	}
	if r.store != nil {
		if err := r.store.ReplacePluginPages(ctx, pluginID, session.PluginManifest().Version, pages); err != nil {
			return nil, err
		}
	}
	if pages == nil {
		pages = []protocol.PageDescriptor{}
	}
	return pages, nil
}

// allowPageUpdate records one update attempt and reports whether it fits the
// sliding one-hour window.
func (r *Runtime) allowPageUpdate(pluginID string) bool {
	now := r.now()
	r.limitMu.Lock()
	defer r.limitMu.Unlock()
	window := r.pageUpdates[pluginID]
	cutoff := now.Add(-pagesUpdateWindow)
	kept := window[:0]
	for _, stamp := range window {
		if stamp.After(cutoff) {
			kept = append(kept, stamp)
		}
	}
	if len(kept) >= pagesUpdatesPerHour {
		r.pageUpdates[pluginID] = kept
		return false
	}
	r.pageUpdates[pluginID] = append(kept, now)
	return true
}
