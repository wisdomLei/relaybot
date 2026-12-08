package extserver

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/channelhub"
)

// Session is one registered extension process. A session owns a command queue
// and the set of channel senders its manifest declared.
type Session struct {
	id        string
	adapterID string
	token     string
	manifest  protocol.Manifest
	remote    string
	server    *Server

	commands chan protocol.Frame
	senders  map[channel.ChannelID]*Sender
	accounts map[channel.ChannelID]channel.Account

	mu           sync.Mutex
	pending      map[string]chan protocol.Frame
	seenAt       time.Time
	registeredAt time.Time
	streaming    bool

	closed    chan struct{}
	closeOnce sync.Once
}

// PluginSession is the host-side view of a registered plugin. The plugin
// runtime stores these and uses them to deliver dispatch views and tool calls.
// Methods are safe to call after the session closes; they return ErrUnavailable.
type PluginSession interface {
	ExtensionID() string
	// SessionID is the host-side session identity. media.read uses it to build
	// a signed download URL for the plugin's own session endpoint.
	SessionID() string
	Kind() protocol.Kind
	PluginManifest() protocol.Manifest
	Invoke(ctx context.Context, invocation protocol.Invocation) (protocol.InvocationResult, error)
	RunTool(ctx context.Context, name string, arguments json.RawMessage) (protocol.ToolResult, error)
	// PushConfig sends the current settings document to the plugin and waits
	// for its acknowledgement.
	PushConfig(ctx context.Context, settings json.RawMessage) error
	// Shutdown asks the plugin to exit. The client does not answer a shutdown
	// frame, so the host only knows it worked when the session disappears.
	Shutdown(ctx context.Context, reason string) error
}

func (s *Session) ExtensionID() string { return s.adapterID }

func (s *Session) SessionID() string { return s.id }

func (s *Session) Kind() protocol.Kind { return s.manifest.Kind }

func (s *Session) PluginManifest() protocol.Manifest { return s.manifest }

func (s *Session) Invoke(ctx context.Context, invocation protocol.Invocation) (protocol.InvocationResult, error) {
	frame, err := protocol.NewInvokeFrame(randomID("inv_", 12), invocation)
	if err != nil {
		return protocol.InvocationResult{}, err
	}
	result, err := s.call(ctx, frame)
	if err != nil {
		return protocol.InvocationResult{}, err
	}
	var payload protocol.InvocationResult
	if len(result.Payload) > 0 {
		if err := result.DecodePayload(&payload); err != nil {
			return protocol.InvocationResult{}, err
		}
	}
	return payload, nil
}

func (s *Session) RunTool(ctx context.Context, name string, arguments json.RawMessage) (protocol.ToolResult, error) {
	frame, err := protocol.NewToolCallFrame(randomID("call_", 12), name, arguments)
	if err != nil {
		return protocol.ToolResult{}, err
	}
	result, err := s.call(ctx, frame)
	if err != nil {
		return protocol.ToolResult{}, err
	}
	var payload protocol.ToolResult
	if len(result.Payload) > 0 {
		if err := result.DecodePayload(&payload); err != nil {
			return protocol.ToolResult{}, err
		}
	}
	return payload, nil
}

func (s *Session) PushConfig(ctx context.Context, settings json.RawMessage) error {
	if len(settings) == 0 {
		settings = json.RawMessage(`{}`)
	}
	frame, err := protocol.NewConfigFrame(randomID("cfg_", 12), settings)
	if err != nil {
		return err
	}
	_, err = s.call(ctx, frame)
	return err
}

// Shutdown enqueues a shutdown frame. A compliant client closes its stream and
// exits without posting a result, so this only confirms the frame was queued;
// callers that need a stopped process must wait for the session to disappear.
func (s *Session) Shutdown(ctx context.Context, reason string) error {
	frame, err := protocol.NewShutdownFrame(randomID("shut_", 12), reason)
	if err != nil {
		return err
	}
	select {
	case s.commands <- frame:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-s.closed:
		return fmt.Errorf("%w: extension session is closed", channel.ErrUnavailable)
	}
}

func (s *Session) tokenMatches(token string) bool {
	return subtle.ConstantTimeCompare([]byte(token), []byte(s.token)) == 1
}

func (s *Session) touch() {
	s.mu.Lock()
	s.seenAt = time.Now()
	s.mu.Unlock()
}

func (s *Session) lastSeen() time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.seenAt
}

func (s *Session) claimStream() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streaming {
		return false
	}
	s.streaming = true
	return true
}

func (s *Session) releaseStream() {
	s.mu.Lock()
	s.streaming = false
	s.mu.Unlock()
}

func (s *Session) senderList() []channelhub.Sender {
	result := make([]channelhub.Sender, 0, len(s.senders))
	for _, sender := range s.senders {
		result = append(result, sender)
	}
	return result
}

// close ends the session exactly once. Pending commands fail because their
// callers select on the closed channel; the host is told which channels
// disappeared so a registry can remove them.
func (s *Session) close() {
	s.closeOnce.Do(func() {
		close(s.closed)
		s.mu.Lock()
		s.pending = make(map[string]chan protocol.Frame)
		s.mu.Unlock()

		s.server.mu.Lock()
		if s.server.sessions[s.id] == s {
			delete(s.server.sessions, s.id)
		}
		if s.server.byAdapter[s.adapterID] == s {
			delete(s.server.byAdapter, s.adapterID)
		}
		s.server.mu.Unlock()

		if s.server.cfg.OnChannelRemoved != nil {
			for _, sender := range s.senderList() {
				s.server.cfg.OnChannelRemoved(sender)
			}
		}
		if s.manifest.Kind == protocol.KindPlugin && s.server.cfg.OnPluginRemoved != nil {
			s.server.cfg.OnPluginRemoved(s)
		}
	})
}

// call queues one command and waits for its result frame. A closed session or
// an expired context fails with ErrUnavailable / ctx.Err().
func (s *Session) call(ctx context.Context, frame protocol.Frame) (protocol.Frame, error) {
	result := make(chan protocol.Frame, 1)
	s.mu.Lock()
	select {
	case <-s.closed:
		s.mu.Unlock()
		return protocol.Frame{}, fmt.Errorf("%w: extension session is closed", channel.ErrUnavailable)
	default:
	}
	s.pending[frame.ID] = result
	s.mu.Unlock()

	defer func() {
		s.mu.Lock()
		delete(s.pending, frame.ID)
		s.mu.Unlock()
	}()

	select {
	case s.commands <- frame:
	case <-ctx.Done():
		return protocol.Frame{}, ctx.Err()
	case <-s.closed:
		return protocol.Frame{}, fmt.Errorf("%w: extension session is closed", channel.ErrUnavailable)
	}

	select {
	case resultFrame := <-result:
		if err := resultFrame.ResultError(); err != nil {
			return resultFrame, err
		}
		return resultFrame, nil
	case <-ctx.Done():
		return protocol.Frame{}, ctx.Err()
	case <-s.closed:
		return protocol.Frame{}, fmt.Errorf("%w: extension session is closed", channel.ErrUnavailable)
	}
}

func (s *Session) deliverResult(frame protocol.Frame) bool {
	if frame.ID == "" {
		return false
	}
	s.mu.Lock()
	pending, ok := s.pending[frame.ID]
	if ok {
		delete(s.pending, frame.ID)
	}
	s.mu.Unlock()
	if !ok {
		return false
	}
	select {
	case pending <- frame:
	default:
		// The waiter is gone (context cancelled); dropping is safe.
	}
	return true
}

func (s *Session) acceptsEvent(event channel.Event) error {
	if s.manifest.Kind != protocol.KindAdapter {
		return fmt.Errorf("only adapter sessions may submit events")
	}
	if event.Type == "" || event.ID == "" {
		return fmt.Errorf("event has no id or type")
	}
	if event.Type == channel.EventAccountStatus && event.Account == nil {
		return fmt.Errorf("account.status event has no account status")
	}
	if event.Type == channel.EventMessageCreated && event.Message == nil {
		return fmt.Errorf("message.created event has no message")
	}
	if event.Type == channel.EventMessageRecalled {
		if event.Recall == nil || event.Recall.Message.ID == "" {
			return fmt.Errorf("message.recalled event has no target message")
		}
		if event.Recall.Message.ChannelID != "" && event.Recall.Message.ChannelID != event.ChannelID {
			return fmt.Errorf("message.recalled target belongs to another channel")
		}
	}
	declared := false
	for _, name := range s.manifest.Events {
		if name == string(event.Type) {
			declared = true
			break
		}
	}
	if !declared {
		return fmt.Errorf("event type %q was not declared", event.Type)
	}
	if s.manifest.Kind == protocol.KindAdapter {
		if _, ok := s.senders[event.ChannelID]; !ok {
			return fmt.Errorf("event channel %q is not registered by this extension", event.ChannelID)
		}
	}
	return nil
}

func (s *Server) installSession(manifest protocol.Manifest, remote string) (*Session, *Session) {
	capabilities := channel.Capabilities{}
	if manifest.Capabilities != nil {
		capabilities = manifest.Capabilities.ToChannel()
	}
	session := &Session{
		id:           randomID("ses_", 16),
		adapterID:    manifest.ID,
		token:        randomID("", 32),
		manifest:     manifest,
		remote:       remote,
		server:       s,
		commands:     make(chan protocol.Frame, s.cfg.MaxOutstandingCommands),
		senders:      make(map[channel.ChannelID]*Sender),
		accounts:     make(map[channel.ChannelID]channel.Account),
		pending:      make(map[string]chan protocol.Frame),
		seenAt:       time.Now(),
		registeredAt: time.Now(),
		closed:       make(chan struct{}),
	}
	if manifest.Kind == protocol.KindAdapter {
		for _, descriptor := range manifest.Channels {
			id := channel.ChannelID(descriptor.ID)
			session.senders[id] = &Sender{
				session: session,
				id:      id,
				name:    descriptor.Name,
				caps:    capabilities,
			}
			if descriptor.Account.ID != "" {
				session.accounts[id] = channel.Account{
					ID:     descriptor.Account.ID,
					Name:   descriptor.Account.Name,
					Online: descriptor.Account.Online,
				}
			}
		}
	}

	s.mu.Lock()
	replaced := s.byAdapter[manifest.ID]
	if replaced != nil {
		delete(s.sessions, replaced.id)
		delete(s.byAdapter, replaced.adapterID)
	}
	s.sessions[session.id] = session
	s.byAdapter[session.adapterID] = session
	s.mu.Unlock()
	return session, replaced
}

// ExtensionSession returns the live session registered by one extension id.
// It is a read-only lookup for host lifecycle code; the extension protocol and
// session ownership stay in this package.
func (s *Server) ExtensionSession(id string) (PluginSession, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	session, ok := s.byAdapter[id]
	if !ok || session == nil {
		return nil, false
	}
	return session, true
}

// SenderFor returns the extension-backed sender for a registered channel.
func (s *Server) SenderFor(id channel.ChannelID) (channelhub.Sender, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, session := range s.sessions {
		if sender, ok := session.senders[id]; ok {
			return sender, true
		}
	}
	return nil, false
}

// Sender is a channel.Sender implemented by a remote extension. It advertises
// the capabilities from the manifest and turns each call into one command
// frame, so ChannelHub validates exactly as it does for an in-process adapter.
type Sender struct {
	session *Session
	id      channel.ChannelID
	name    string
	caps    channel.Capabilities
}

func (s *Sender) ID() channel.ChannelID { return s.id }

func (s *Sender) Capabilities() channel.Capabilities { return s.caps }

func (s *Sender) Send(ctx context.Context, request channel.Outbound) (channel.Receipt, error) {
	frame, err := protocol.NewSendFrame(randomID("cmd_", 12), string(s.id), request)
	if err != nil {
		return channel.Receipt{}, err
	}
	result, err := s.session.call(ctx, frame)
	if err != nil {
		return channel.Receipt{}, err
	}
	var payload protocol.ResultPayload
	if err := result.DecodePayload(&payload); err != nil {
		return channel.Receipt{}, err
	}
	if payload.Receipt == nil {
		return channel.Receipt{Outcome: channel.OutcomeSucceeded}, nil
	}
	return protocol.ReceiptFromWire(*payload.Receipt)
}

func (s *Sender) Recall(ctx context.Context, request channel.RecallRequest) error {
	frame, err := protocol.NewRecallFrame(randomID("cmd_", 12), request)
	if err != nil {
		return err
	}
	_, err = s.session.call(ctx, frame)
	return err
}

func (s *Sender) Manage(ctx context.Context, request channel.ManageRequest) (channel.ManageResult, error) {
	frame, err := protocol.NewManageFrame(randomID("cmd_", 12), string(s.id), request)
	if err != nil {
		return channel.ManageResult{}, err
	}
	result, err := s.session.call(ctx, frame)
	if err != nil {
		return channel.ManageResult{}, err
	}
	var payload protocol.ResultPayload
	if err := result.DecodePayload(&payload); err != nil {
		return channel.ManageResult{}, err
	}
	if payload.Manage == nil {
		return channel.ManageResult{}, nil
	}
	return protocol.ManageResultFromWire(*payload.Manage), nil
}
