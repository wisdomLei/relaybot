package pluginhost

import (
	"context"
	"log/slog"
	"time"

	"relaybot/internal/channelops"
	"relaybot/internal/pluginabi"
	"relaybot/internal/store"
)

// Runtime starts one legacy plugin client. The supervisor owns lifecycle,
// policy and scheduling; the runtime owns the wire contract, the plugin process
// and the reverse host service. adapters/golemplugin implements this with the
// vendor SDK.
type Runtime interface {
	Start(ctx context.Context, options StartOptions) (Client, error)
}

// StartOptions carries everything a runtime needs to launch one plugin.
type StartOptions struct {
	PluginID     string
	Executable   string
	InstallDir   string
	DataRoot     string
	LockPath     string
	MemoryLimit  uint64
	Config       []byte
	Env          []string
	StartTimeout time.Duration
	Store        *store.Store
	Backend      channelops.Backend
	Router       CapabilityRouter
	Quotes       *channelops.QuoteGate
	Logger       *slog.Logger
}

// CapabilityRouter dispatches cross-plugin capability calls.
type CapabilityRouter interface {
	CallFrom(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error)
}

// Client is one running plugin instance as seen by the platform.
type Client interface {
	Descriptor() pluginabi.Descriptor
	Load(ctx context.Context) error
	Start(ctx context.Context) error
	Stop(ctx context.Context) error
	Unload(ctx context.Context) error
	Close() error
	Exited() bool
	PID() string
	HandleCapability(ctx context.Context, request pluginabi.CapabilityRequest) (pluginabi.CapabilityResult, error)
	HandleCommand(ctx context.Context, invocation pluginabi.Invocation) error
}
