package extserver

import (
	"context"
	"encoding/json"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func pluginManifest(id, trigger string) protocol.Manifest {
	return protocol.Manifest{
		Protocol: protocol.Version,
		Kind:     protocol.KindPlugin,
		ID:       id,
		Version:  "1.0.0",
		Trigger:  trigger,
		Events:   []string{"message.created"},
		Tools: []protocol.ToolDescriptor{{
			Name:        "lookup",
			Description: "look up",
			InputSchema: json.RawMessage(`{"type":"object"}`),
		}},
	}
}

type pluginHandler struct {
	mu          sync.Mutex
	invocations []protocol.Invocation
	tools       []string
}

func (h *pluginHandler) Invoke(_ context.Context, invocation protocol.Invocation) (protocol.InvocationResult, error) {
	h.mu.Lock()
	h.invocations = append(h.invocations, invocation)
	h.mu.Unlock()
	return protocol.InvocationResult{}, nil
}

func (h *pluginHandler) CallTool(_ context.Context, name string, _ json.RawMessage) (protocol.ToolResult, error) {
	h.mu.Lock()
	h.tools = append(h.tools, name)
	h.mu.Unlock()
	return protocol.ToolResult{Content: []protocol.Segment{{Type: "text", Text: "ok"}}}, nil
}

func TestPluginSessionRegistrationDeliveryAndCalls(t *testing.T) {
	registered := make(chan PluginSession, 4)
	removed := make(chan PluginSession, 4)
	var seen sync.Map
	fixture := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.AcceptPlugin = func(manifest protocol.Manifest) error {
			if manifest.Trigger == "" {
				return nil
			}
			if _, loaded := seen.LoadOrStore(manifest.Trigger, manifest.ID); loaded {
				return errors.New("trigger already registered")
			}
			return nil
		}
		cfg.OnPlugin = func(session PluginSession) { registered <- session }
		cfg.OnPluginRemoved = func(session PluginSession) { removed <- session }
		cfg.Calls = func(_ context.Context, session PluginSession, capability string, _ json.RawMessage) (json.RawMessage, error) {
			if capability != "tools.list" {
				return nil, errors.New("unexpected capability")
			}
			return json.RawMessage(`{"tools":[]}`), nil
		}
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session, err := fixture.client.Register(ctx, pluginManifest("echo", "echo"))
	if err != nil {
		t.Fatalf("register plugin: %v", err)
	}
	handler := &pluginHandler{}
	runDone := make(chan error, 1)
	go func() { runDone <- session.Run(ctx, handler) }()

	var hostSession PluginSession
	select {
	case hostSession = <-registered:
	case <-time.After(3 * time.Second):
		t.Fatal("plugin was not registered with the host")
	}
	if hostSession.ExtensionID() != "echo" {
		t.Fatalf("plugin id = %q", hostSession.ExtensionID())
	}

	// Host -> plugin invoke.
	result, err := hostSession.Invoke(ctx, protocol.Invocation{
		Kind:      protocol.InvokeTrigger,
		ChannelID: "wechat:default",
		Body:      "echo hi",
		Trigger:   "echo",
		Args:      "hi",
	})
	if err != nil {
		t.Fatalf("invoke: %v", err)
	}
	_ = result
	handler.mu.Lock()
	if len(handler.invocations) != 1 || handler.invocations[0].Args != "hi" {
		t.Fatalf("invocations = %+v", handler.invocations)
	}
	handler.mu.Unlock()

	// Host -> plugin tool call.
	toolResult, err := hostSession.RunTool(ctx, "lookup", json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("run tool: %v", err)
	}
	if len(toolResult.Content) != 1 || toolResult.Content[0].Text != "ok" {
		t.Fatalf("tool result = %+v", toolResult)
	}

	// Plugin -> host service.
	payload, err := session.CallHost(ctx, "tools.list", nil)
	if err != nil {
		t.Fatalf("call host: %v", err)
	}
	if string(payload) != `{"tools":[]}` {
		t.Fatalf("host payload = %s", payload)
	}

	// A second plugin with the same trigger is rejected before installation.
	if _, err := fixture.client.Register(ctx, pluginManifest("other", "echo")); err == nil {
		t.Fatal("duplicate trigger registration unexpectedly succeeded")
	}

	if err := session.Unregister(context.Background()); err != nil {
		t.Fatalf("unregister: %v", err)
	}
	select {
	case <-removed:
	case <-time.After(3 * time.Second):
		t.Fatal("plugin removal was not reported")
	}
	cancel()
	<-runDone
}

func TestPluginStreamEndRemovesSessionImmediately(t *testing.T) {
	removed := make(chan PluginSession, 1)
	fixture := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.OnPluginRemoved = func(session PluginSession) { removed <- session }
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session, err := fixture.client.Register(ctx, pluginManifest("closer", ""))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	runDone := make(chan error, 1)
	go func() { runDone <- session.Run(ctx, &pluginHandler{}) }()
	// Let the command stream open before dropping the client.
	time.Sleep(200 * time.Millisecond)
	cancel()
	select {
	case <-removed:
	case <-time.After(2 * time.Second):
		t.Fatal("session stayed registered after its command stream ended")
	}
	<-runDone
}

func TestPluginEventSubmissionRejected(t *testing.T) {
	fixture := newFixture(t, time.Second)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session, err := fixture.client.Register(ctx, pluginManifest("listener", ""))
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	go func() { _ = session.Run(ctx, &pluginHandler{}) }()
	err = session.SubmitEvents(ctx, []channel.Event{{
		ID: "evt", ChannelID: "wechat:default", Type: channel.EventMessageCreated,
	}})
	if err == nil {
		t.Fatal("plugin event submission should be rejected")
	}
}
