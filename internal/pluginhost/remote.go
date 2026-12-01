package pluginhost

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"relaybot/channel"
	"relaybot/internal/channelops"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
)

// RemoteRunner is the development bridge surface used by the supervisor. It is
// deliberately small so internal/pluginhost does not import the plugin adapter.
type RemoteRunner interface {
	Attached(pluginID string) bool
	InvokeCapability(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest, timeout time.Duration) (pluginabi.CapabilityResult, error)
	InvokeCommand(ctx context.Context, pluginID string, invocation pluginabi.Invocation, timeout time.Duration) error
	Specs() []domain.PluginSpec
}

// AttachRemote installs the development bridge. It may be called once during
// host startup before the message engine starts.
func (s *Supervisor) AttachRemote(remote RemoteRunner) {
	s.mu.Lock()
	s.remote = remote
	s.mu.Unlock()
}

func (s *Supervisor) remoteRunner() RemoteRunner {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.remote
}

// RemoteSpecs returns the routes of currently attached development sessions.
func (s *Supervisor) RemoteSpecs() []domain.PluginSpec {
	remote := s.remoteRunner()
	if remote == nil {
		return nil
	}
	return remote.Specs()
}

// LocalConflict reports why a local plugin prevents a development session from
// registering. An empty reason means there is no conflict.
func (s *Supervisor) LocalConflict(ctx context.Context, pluginID string) (string, error) {
	record, found, err := s.store.GetPlugin(ctx, pluginID)
	if err != nil {
		return "", err
	}
	if found && record.Enabled {
		return fmt.Sprintf("plugin %s is enabled on the server; disable it in the panel before starting the dev host", pluginID), nil
	}
	if inst := s.lookup(pluginID); inst != nil {
		inst.mu.Lock()
		running := inst.running && inst.client != nil && !inst.client.Exited()
		inst.mu.Unlock()
		if running {
			return fmt.Sprintf("plugin %s process is running on the server; stop it before starting the dev host", pluginID), nil
		}
	}
	return "", nil
}

// ReserveRemoteCapabilities reserves capability names for a development session.
func (s *Supervisor) ReserveRemoteCapabilities(pluginID string, specs []pluginabi.CapabilitySpec) error {
	return s.registerCapabilities(pluginID, specs)
}

// ReleaseRemoteCapabilities releases capability names owned by a session.
func (s *Supervisor) ReleaseRemoteCapabilities(pluginID string) {
	s.unregisterCapabilities(pluginID)
}

// Quotes exposes the shared quote gate so the development bridge can use the
// same quoting behaviour as local plugin processes.
func (s *Supervisor) Quotes() *channelops.QuoteGate {
	return s.quotes
}

// ArmQuote makes the next text reply of one plugin in one conversation quote
// the triggering message.
func (s *Supervisor) ArmQuote(pluginID, target string, message channel.Message) {
	quote := channelops.Quote{}
	if message.Native != nil {
		quote.NewID, _ = strconv.ParseUint(message.Native.NewID, 10, 64)
		quote.Sender = message.Native.QuoteSenderID
		quote.Content = message.Native.QuoteText
	}
	if quote.NewID == 0 {
		quote.NewID, _ = strconv.ParseUint(message.Ref.ID, 10, 64)
	}
	s.quotes.Arm(pluginID, target, quote)
}

// ClearQuote drops any still-pending quote for one plugin and conversation.
func (s *Supervisor) ClearQuote(pluginID, target string) {
	s.quotes.Clear(pluginID, target)
}

func (s *Supervisor) remoteTimeout(ctx context.Context, pluginID string, request pluginabi.CapabilityRequest) time.Duration {
	if strings.EqualFold(strings.TrimSpace(request.Name), domain.CapabilityAI) {
		return aiTimeout
	}
	record, found, err := s.store.GetPlugin(ctx, pluginID)
	if err == nil && found && record.TimeoutSeconds > 0 {
		return timeoutFor(record.TimeoutSeconds)
	}
	return timeoutFor(0)
}
