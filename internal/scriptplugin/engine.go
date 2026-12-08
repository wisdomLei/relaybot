// Package scriptplugin runs installed JavaScript plugin packages inside the
// plugin runner. The script registers with the host over the same extension
// protocol as a plugin process, so the host sees one ordinary plugin session.
//
// The Engine/Program split keeps the JavaScript implementation behind two small
// interfaces. A future WASM engine can implement the same contract without
// changing the runner or the package manifest.
package scriptplugin

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/hostlimits"
	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

// ErrTimeout marks an invocation interrupted because it exceeded its limit.
// ErrStopped marks calls made after the program was closed.
var (
	ErrTimeout = errors.New("script invocation timed out")
	ErrStopped = errors.New("script plugin is stopped")
)

// Host is the subset of host services the sandbox may reach. The plugin
// session implements it through the extension client.
type Host interface {
	CallHost(ctx context.Context, capability string, payload any) (json.RawMessage, error)
	DownloadBlob(ctx context.Context, blobID string) ([]byte, string, error)
	UploadBlob(ctx context.Context, mediaType string, data []byte) (string, error)
	Log(level, message string)
}

// ProgramOptions configures one loaded script program.
type ProgramOptions struct {
	Host              Host
	Limits            pluginpkg.Limits
	Permissions       pluginpkg.Permissions
	Logger            *slog.Logger
	DataDir           string
	StorageQuotaBytes int64
	QueueDepth        int
	// HTTPClient overrides the outbound client. Tests use it to reach an
	// httptest server; production leaves it nil.
	HTTPClient *http.Client
}

// Engine loads a script source and returns a runnable Program.
type Engine interface {
	Name() string
	Load(source []byte, options ProgramOptions) (Program, error)
}

// Program is one loaded script. Implementations must be safe to call from the
// host's command loop; this runtime serialises calls internally.
type Program interface {
	Invoke(ctx context.Context, invocation protocol.Invocation) (protocol.InvocationResult, error)
	CallTool(ctx context.Context, name string, arguments json.RawMessage) (protocol.ToolResult, error)
	Configure(ctx context.Context, settings json.RawMessage) error
	Config() json.RawMessage
	Close(ctx context.Context) error
}

// JSEngine is the default engine name. It is also the only engine this
// milestone implements.
const JSEngine = "js"

// DefaultEngine returns the JavaScript engine.
func DefaultEngine() Engine { return jsEngine{} }

const (
	defaultTimeout = hostlimits.InvocationTimeoutMsDefault * time.Millisecond
	minTimeout     = hostlimits.InvocationTimeoutMsMin * time.Millisecond
	// maxTimeout bounds a manifest's timeoutMs. It is deliberately shorter than
	// the host's 2-minute delivery TTL: an invocation that overruns its own
	// budget must fail while the host still has time to answer. Packages above
	// this are rejected at install, so the clamp is only a safety net.
	maxTimeout           = hostlimits.InvocationTimeoutMsMax * time.Millisecond
	defaultResponseBytes = hostlimits.InvocationResponseBytesDefault
	// maxResponseBytes is the hard ceiling for a manifest override. A package
	// cannot ask the runner to buffer an unbounded response in memory.
	maxResponseBytes     = hostlimits.InvocationResponseBytesMax
	defaultStorageQuota  = hostlimits.StorageQuotaBytes
	defaultQueueDepth    = hostlimits.InvocationQueueDepthDefault
	maxQueuedInvocations = hostlimits.InvocationQueueDepthMax
	maxStorageKeyBytes   = hostlimits.StorageKeyMaxBytes
	maxRequestTimeout    = hostlimits.HTTPTimeoutMsMax * time.Millisecond
)

func clampTimeout(limits pluginpkg.Limits) time.Duration {
	if limits.TimeoutMs <= 0 {
		return defaultTimeout
	}
	value := time.Duration(limits.TimeoutMs) * time.Millisecond
	if value < minTimeout {
		return minTimeout
	}
	if value > maxTimeout {
		return maxTimeout
	}
	return value
}

func responseLimit(limits pluginpkg.Limits) int {
	if limits.MaxResponseBytes <= 0 {
		return defaultResponseBytes
	}
	if limits.MaxResponseBytes > maxResponseBytes {
		return maxResponseBytes
	}
	return limits.MaxResponseBytes
}

func queueDepth(depth int) int {
	if depth <= 0 {
		return defaultQueueDepth
	}
	if depth > maxQueuedInvocations {
		return maxQueuedInvocations
	}
	return depth
}
