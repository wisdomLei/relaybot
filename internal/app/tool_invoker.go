package app

import (
	"context"
	"encoding/json"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/pluginruntime"
	"github.com/wisdomLei/relaybot/internal/store"
)

// adminToolInvoker adapts the plugin runtime to the panel's admin invoke
// endpoint. It keeps the web package free of runtime imports and answers the
// "is this plugin known at all" question from both the live session table and
// the host's installation/access rows, so a typo is reported differently from
// a plugin that is merely stopped.
type adminToolInvoker struct {
	runtime *pluginruntime.Runtime
	store   *store.Store
}

func (i adminToolInvoker) InvokeTool(ctx context.Context, caller, pluginID, toolName string,
	arguments json.RawMessage) (protocol.ToolResult, error) {
	return i.runtime.CallToolFor(ctx, caller, pluginID, toolName, arguments)
}

func (i adminToolInvoker) PluginState(pluginID string) (known, online bool) {
	if pluginID == "" {
		return false, false
	}
	for _, snapshot := range i.runtime.Snapshots() {
		if snapshot.ID == pluginID {
			return true, true
		}
	}
	if i.store == nil {
		return false, false
	}
	ctx := context.Background()
	if _, installed, err := i.store.PluginInstallation(ctx, pluginID); err == nil && installed {
		return true, false
	}
	if _, found, err := i.store.PluginScopeState(ctx, pluginID); err == nil && found {
		return true, false
	}
	return false, false
}
