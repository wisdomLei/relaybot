package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/channelhub"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/dispatch"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/store"
)

type fakeSender struct {
	id       channel.ChannelID
	sent     []channel.Outbound
	recalled []channel.RecallRequest
}

func (s *fakeSender) ID() channel.ChannelID { return s.id }

func (s *fakeSender) Capabilities() channel.Capabilities {
	return channel.Capabilities{
		Send: channel.SendCapabilities{
			Text:    channel.Capability{Support: channel.Supported},
			Mention: channel.Capability{Support: channel.Supported},
		},
		Session: channel.SessionCapabilities{
			RecallOwn: channel.Capability{Support: channel.Supported},
		},
	}
}

func (s *fakeSender) Recall(_ context.Context, request channel.RecallRequest) error {
	s.recalled = append(s.recalled, request)
	return nil
}

func (s *fakeSender) Send(_ context.Context, outbound channel.Outbound) (channel.Receipt, error) {
	s.sent = append(s.sent, outbound)
	return channel.Receipt{
		Messages: []channel.MessageRef{{ChannelID: s.id, ID: "sent-1"}},
		Outcome:  channel.OutcomeSucceeded,
	}, nil
}

type fakePlugin struct {
	id          string
	manifest    protocol.Manifest
	invocations []protocol.Invocation
	reply       *protocol.Outbound
	toolResult  protocol.ToolResult
	toolErr     error
	toolCalls   []string
	settings    []json.RawMessage
	shutdowns   int
	shutdownErr error
	onShutdown  func()
}

func (p *fakePlugin) ExtensionID() string               { return p.id }
func (p *fakePlugin) SessionID() string                 { return "session-" + p.id }
func (p *fakePlugin) Kind() protocol.Kind               { return protocol.KindPlugin }
func (p *fakePlugin) PluginManifest() protocol.Manifest { return p.manifest }

func (p *fakePlugin) PushConfig(_ context.Context, settings json.RawMessage) error {
	p.settings = append(p.settings, settings)
	return nil
}

func (p *fakePlugin) Shutdown(_ context.Context, _ string) error {
	p.shutdowns++
	if p.onShutdown != nil {
		p.onShutdown()
	}
	return p.shutdownErr
}

func (p *fakePlugin) Invoke(_ context.Context, invocation protocol.Invocation) (protocol.InvocationResult, error) {
	p.invocations = append(p.invocations, invocation)
	if p.reply != nil {
		return protocol.InvocationResult{Reply: p.reply}, nil
	}
	return protocol.InvocationResult{}, nil
}

func (p *fakePlugin) RunTool(_ context.Context, name string, _ json.RawMessage) (protocol.ToolResult, error) {
	p.toolCalls = append(p.toolCalls, name)
	return p.toolResult, p.toolErr
}

func newTestRuntime(t *testing.T) (*Runtime, *fakeSender, *channelstatus.Registry) {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "test.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	hub, err := channelhub.New()
	if err != nil {
		t.Fatalf("hub: %v", err)
	}
	sender := &fakeSender{id: "wechat:default"}
	if err := hub.Register(sender); err != nil {
		t.Fatalf("register sender: %v", err)
	}
	status := channelstatus.New()
	table := dispatch.NewTable()
	runtime := New(st, table, hub, status, nil, nil, t.TempDir(), slog.New(slog.NewTextHandler(io.Discard, nil)))
	// PluginRegistered starts the stored-settings push on its own goroutine.
	// Wait for it before the store closes (cleanups run last-in, first-out), or
	// the push's query can still be in flight while the temp directory is
	// removed, which fails on Linux with "directory not empty".
	t.Cleanup(runtime.WaitBackground)
	return runtime, sender, status
}

func TestDeliverTriggerAndObserver(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	trigger := &fakePlugin{id: "echo", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "echo", Trigger: "echo",
	}}
	observer := &fakePlugin{id: "logger", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "logger", Events: []string{"message.created"},
	}}
	runtime.PluginRegistered(trigger)
	runtime.PluginRegistered(observer)

	reply := &protocol.Outbound{
		Segments: []protocol.Segment{{Type: "text", Text: "pong"}},
	}
	trigger.reply = reply

	quote := &channel.Quote{Sender: channel.Actor{ChannelID: "wechat:default", ID: "wechat:default/wxid_bot"}}
	runtime.Deliver(context.Background(), dispatch.Delivery{
		ChannelID: "wechat:default",
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "wechat:default/room", ChatType: channel.ChatGroup,
		},
		MessageID:       42,
		ExternalID:      "m1",
		Sender:          channel.Actor{ChannelID: "wechat:default", ID: "wechat:default/u1", Name: "U"},
		Body:            "echo hello",
		Mentions:        []channel.Actor{{ChannelID: "wechat:default", ID: "wechat:default/wxid_bot"}},
		Quote:           quote,
		Trigger:         "echo",
		Args:            "hello",
		TriggeredPlugin: "echo",
		WakeReason:      "mention",
		ReceivedAt:      time.Now(),
	})

	if len(trigger.invocations) != 1 {
		t.Fatalf("trigger invocations = %d, want 1", len(trigger.invocations))
	}
	got := trigger.invocations[0]
	if got.Kind != protocol.InvokeTrigger || got.Args != "hello" || got.Trigger != "echo" {
		t.Fatalf("trigger invocation = %+v", got)
	}
	if got.MessageID != 42 || got.Quote == nil || got.Quote.Sender.ID != "wechat:default/wxid_bot" {
		t.Fatalf("invocation lost message id or quote: %+v", got)
	}
	if len(observer.invocations) != 1 {
		t.Fatalf("observer invocations = %d, want 1", len(observer.invocations))
	}
	if observer.invocations[0].Kind != protocol.InvokeObserver || observer.invocations[0].Trigger != "" {
		t.Fatalf("observer invocation = %+v", observer.invocations[0])
	}
}

func TestDeliverRespectsPluginAccess(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	plugin := &fakePlugin{id: "echo", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "echo", Trigger: "echo",
		Access: &protocol.AccessContribution{Mode: protocol.AccessWhitelist},
	}}
	runtime.PluginRegistered(plugin)

	delivery := dispatch.Delivery{
		ChannelID: "wechat:default",
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "wechat:default/room", ChatType: channel.ChatGroup,
		},
		ExternalID: "m1", Body: "echo hello", Trigger: "echo", Args: "hello",
		TriggeredPlugin: "echo", ReceivedAt: time.Now(),
	}
	ctx := context.Background()

	// Whitelist with no scopes allows nobody.
	runtime.Deliver(ctx, delivery)
	if len(plugin.invocations) != 0 {
		t.Fatalf("empty whitelist delivered %d invocations", len(plugin.invocations))
	}

	if err := runtime.store.AddPluginAccessScope(ctx, "echo", "wechat:default/room"); err != nil {
		t.Fatal(err)
	}
	runtime.Deliver(ctx, delivery)
	if len(plugin.invocations) != 1 {
		t.Fatalf("whitelisted conversation delivered %d invocations", len(plugin.invocations))
	}

	// Switching to blacklist makes the same listed conversation ineligible.
	if err := runtime.store.SetPluginAccessMode(ctx, "echo", "blacklist"); err != nil {
		t.Fatal(err)
	}
	runtime.Deliver(ctx, delivery)
	if len(plugin.invocations) != 1 {
		t.Fatalf("blacklisted conversation delivered %d invocations", len(plugin.invocations))
	}
}

// A plugin that never asked for a host service is usable straight away, and
// every call it makes is refused because it has no grant.
func TestHostServicesDenyThenGrant(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	plugin := &fakePlugin{id: "reader", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "reader",
	}}
	runtime.PluginRegistered(plugin)

	_, err := runtime.Call(context.Background(), plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default"}`))
	if !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("denied call error = %v, want permission", err)
	}
	if !strings.Contains(err.Error(), "history.query") {
		t.Fatalf("denied call error = %v, want the missing capability named", err)
	}

	// A capability the plugin declared becomes pending, not granted, so the
	// call stays refused until an administrator decides.
	if err := runtime.store.SyncPluginCapabilities(context.Background(), "reader",
		[]string{"history.query"}); err != nil {
		t.Fatalf("sync capabilities: %v", err)
	}
	if _, err := runtime.Call(context.Background(), plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default"}`)); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("pending call error = %v, want permission", err)
	}

	if err := runtime.store.SetPluginCapability(context.Background(), "reader", "history.query", true); err != nil {
		t.Fatalf("grant: %v", err)
	}
	payload, err := runtime.Call(context.Background(), plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default","conversationId":"wechat:default/group-1"}`))
	if err != nil {
		t.Fatalf("granted call: %v", err)
	}
	var result struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(result.Messages) != 0 {
		t.Fatalf("messages = %d, want 0", len(result.Messages))
	}
}

func TestDeliverRecallOnlyToSubscribers(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	createdOnly := &fakePlugin{id: "created", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "created", Events: []string{"message.created"},
	}}
	recallOnly := &fakePlugin{id: "recalls", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "recalls", Events: []string{"message.recalled"},
	}}
	runtime.PluginRegistered(createdOnly)
	runtime.PluginRegistered(recallOnly)

	runtime.DeliverRecall(context.Background(), dispatch.RecallDelivery{
		ChannelID: "wechat:default",
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "wechat:default/room", ChatType: channel.ChatGroup,
		},
		MessageID:  42,
		ExternalID: "m1",
		Sender:     channel.Actor{ChannelID: "wechat:default", ID: "wechat:default/u1", Name: "用户"},
		Operator:   channel.Actor{ChannelID: "wechat:default", ID: "wechat:default/admin", Name: "管理员"},
		Reason:     "撤回",
		OccurredAt: time.Now(),
	})
	if len(createdOnly.invocations) != 0 {
		t.Fatalf("message.created observer received recall: %+v", createdOnly.invocations)
	}
	if len(recallOnly.invocations) != 1 {
		t.Fatalf("recall invocations = %d, want 1", len(recallOnly.invocations))
	}
	got := recallOnly.invocations[0]
	if got.Kind != protocol.InvokeRecall || got.MessageID != 42 || got.Message.ID != "m1" {
		t.Fatalf("recall invocation = %+v", got)
	}
	if got.Body != "" || len(got.Segments) != 0 {
		t.Fatalf("recall invocation leaked content: %+v", got)
	}
	if got.Recall == nil || got.Recall.Operator.ID != "wechat:default/admin" ||
		got.Recall.Sender.ID != "wechat:default/u1" || got.Recall.Reason != "撤回" {
		t.Fatalf("recall payload = %+v", got.Recall)
	}
	snapshots := runtime.Snapshots()
	for _, snapshot := range snapshots {
		if snapshot.ID == "recalls" && (len(snapshot.Events) != 1 || snapshot.Events[0] != "message.recalled") {
			t.Fatalf("snapshot events = %+v", snapshot.Events)
		}
	}
}

func TestMessageRecallUsesStoredReceipt(t *testing.T) {
	runtime, sender, _ := newTestRuntime(t)
	ctx := context.Background()
	plugin := &fakePlugin{id: "timer", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "timer",
		Permissions: []string{"message.recall"},
	}}
	runtime.PluginRegistered(plugin)
	if err := runtime.store.SetPluginCapability(ctx, "timer", "message.recall", true); err != nil {
		t.Fatalf("grant recall: %v", err)
	}

	outboundID, _, err := runtime.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "sent-1",
		ConversationID: "wechat:default/room",
		ChatType:       domain.ChatGroup,
		Direction:      domain.DirectionOutbound,
		RestoreData:    `{"new_id":42,"client_id":"9001"}`,
		Timestamp:      time.Now(),
	})
	if err != nil {
		t.Fatalf("save outbound: %v", err)
	}

	payload, err := runtime.Call(ctx, plugin, "message.recall",
		json.RawMessage(`{"channelId":"wechat:default","messageId":`+jsonInt(outboundID)+`}`))
	if err != nil {
		t.Fatalf("recall: %v", err)
	}
	var result struct {
		Recalled bool `json:"recalled"`
	}
	if err := json.Unmarshal(payload, &result); err != nil || !result.Recalled {
		t.Fatalf("recall result = %s err = %v", payload, err)
	}
	if len(sender.recalled) != 1 {
		t.Fatalf("adapter recalls = %d, want 1", len(sender.recalled))
	}
	recall := sender.recalled[0]
	if recall.Target.ID != "room" || recall.Message.ID != "sent-1" {
		t.Fatalf("recall request = %+v, want native target and external id", recall)
	}
	if string(recall.Message.RestoreData) != `{"new_id":42,"client_id":"9001"}` {
		t.Fatalf("restore data = %s", recall.Message.RestoreData)
	}

	// A plugin may not recall an inbound message.
	inboundID, _, err := runtime.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "in-1",
		ConversationID: "wechat:default/room",
		ChatType:       domain.ChatGroup,
		Direction:      domain.DirectionInbound,
		Timestamp:      time.Now(),
	})
	if err != nil {
		t.Fatalf("save inbound: %v", err)
	}
	if _, err := runtime.Call(ctx, plugin, "message.recall",
		json.RawMessage(`{"channelId":"wechat:default","messageId":`+jsonInt(inboundID)+`}`)); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("inbound recall error = %v, want permission", err)
	}
	if len(sender.recalled) != 1 {
		t.Fatalf("inbound recall reached the adapter: %+v", sender.recalled)
	}
}

func jsonInt(value int64) string {
	return strconv.FormatInt(value, 10)
}

// A receipt may carry restore data at receipt level only; the host attaches it
// to the first platform message so a later recall can still use it.
func TestPersistReceiptKeepsRestoreData(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	ctx := context.Background()
	target := channel.Conversation{
		ChannelID: "wechat:default", ID: "wechat:default/room", ChatType: channel.ChatGroup,
	}
	runtime.persistReceipt(ctx, target, channel.TextOutbound(target, "hi"), channel.Receipt{
		Messages: []channel.MessageRef{
			{ChannelID: "wechat:default", ID: "sent-1"},
			{ChannelID: "wechat:default", ID: "sent-2"},
		},
		Outcome:     channel.OutcomeSucceeded,
		RestoreData: json.RawMessage(`{"new_id":7,"client_id":"7001"}`),
	})
	messages, err := runtime.store.SearchMessages(ctx, domain.MessageFilter{
		ChannelID: "wechat:default", ConversationID: "wechat:default/room",
	})
	if err != nil {
		t.Fatalf("search messages: %v", err)
	}
	if len(messages) != 2 {
		t.Fatalf("stored messages = %d, want 2", len(messages))
	}
	byExternal := make(map[string]domain.Message, len(messages))
	for _, message := range messages {
		byExternal[message.ExternalID] = message
	}
	if got := byExternal["sent-1"].RestoreData; got != `{"new_id":7,"client_id":"7001"}` {
		t.Fatalf("primary restore data = %q", got)
	}
	if got := byExternal["sent-2"].RestoreData; got != "" {
		t.Fatalf("secondary restore data = %q, want empty", got)
	}
}

func TestCapabilitiesStayPendingUntilDecided(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	ctx := context.Background()
	plugin := &fakePlugin{id: "reader", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "reader", Trigger: "read",
		Permissions: []string{"history.query", "message.send"},
	}}
	runtime.PluginRegistered(plugin)

	rows, err := runtime.store.ListPluginCapabilities(ctx, "reader")
	if err != nil {
		t.Fatalf("list capabilities: %v", err)
	}
	if len(rows) != 2 {
		t.Fatalf("capability rows = %+v, want 2", rows)
	}
	for _, row := range rows {
		if row.Decided() || row.Granted {
			t.Fatalf("first registration must be pending: %+v", row)
		}
	}

	// Pending means nothing is delivered and every call is refused.
	delivery := dispatch.Delivery{
		ChannelID: "wechat:default",
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "wechat:default/room", ChatType: channel.ChatGroup,
		},
		ExternalID: "m1", Body: "read now", Trigger: "read", Args: "now",
		TriggeredPlugin: "reader", ReceivedAt: time.Now(),
	}
	runtime.Deliver(ctx, delivery)
	if len(plugin.invocations) != 0 {
		t.Fatalf("pending plugin received %d invocations", len(plugin.invocations))
	}
	if _, err := runtime.Call(ctx, plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default"}`)); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("pending call error = %v, want permission", err)
	}

	// Deciding takes effect at once: no reconnect, no restart.
	for _, capability := range []string{"history.query", "message.send"} {
		if err := runtime.store.SetPluginCapability(ctx, "reader", capability, true); err != nil {
			t.Fatalf("decide %s: %v", capability, err)
		}
	}
	runtime.Deliver(ctx, delivery)
	if len(plugin.invocations) != 1 {
		t.Fatalf("authorized plugin invocations = %d, want 1", len(plugin.invocations))
	}
	if _, err := runtime.Call(ctx, plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default","conversationId":"wechat:default/group-1"}`)); err != nil {
		t.Fatalf("authorized call: %v", err)
	}

	// Revoking denies the same call again. It is a decision, not a new
	// request, so the plugin stays usable and only loses the host service.
	if _, err := runtime.store.RevokePluginCapabilities(ctx, "reader"); err != nil {
		t.Fatalf("revoke: %v", err)
	}
	if _, err := runtime.Call(ctx, plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default"}`)); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("revoked call error = %v, want permission", err)
	}
	rows, err = runtime.store.ListPluginCapabilities(ctx, "reader")
	if err != nil {
		t.Fatalf("list capabilities: %v", err)
	}
	for _, row := range rows {
		if row.Granted || !row.Decided() {
			t.Fatalf("revoke_all left %+v", row)
		}
	}
}

func TestReregistrationKeepsDecisionsAndMarksNewRequestsPending(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	ctx := context.Background()
	plugin := &fakePlugin{id: "reader", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "reader",
		Permissions: []string{"history.query", "tools.list"},
	}}
	runtime.PluginRegistered(plugin)
	if err := runtime.store.SetPluginCapability(ctx, "reader", "history.query", true); err != nil {
		t.Fatalf("grant history.query: %v", err)
	}
	if err := runtime.store.SetPluginCapability(ctx, "reader", "tools.list", false); err != nil {
		t.Fatalf("deny tools.list: %v", err)
	}

	// The plugin restarts with one service dropped and one added.
	plugin.manifest.Permissions = []string{"history.query", "channels.list"}
	runtime.PluginRegistered(plugin)

	rows, err := runtime.store.ListPluginCapabilities(ctx, "reader")
	if err != nil {
		t.Fatalf("list capabilities: %v", err)
	}
	byName := make(map[string]store.PluginCapability, len(rows))
	for _, row := range rows {
		byName[row.Capability] = row
	}
	if len(rows) != 2 {
		t.Fatalf("capabilities = %+v, want 2", rows)
	}
	if history, ok := byName["history.query"]; !ok || !history.Granted || !history.Decided() {
		t.Fatalf("existing decision was reset: %+v", byName["history.query"])
	}
	if _, ok := byName["tools.list"]; ok {
		t.Fatal("a service the plugin stopped declaring must be dropped")
	}
	if channels, ok := byName["channels.list"]; !ok || channels.Decided() {
		t.Fatalf("new request must be pending: %+v", byName["channels.list"])
	}
	if pending, err := runtime.store.PluginHasPendingCapabilities(ctx, "reader"); err != nil || !pending {
		t.Fatalf("pending = %v err = %v, want true", pending, err)
	}

	// The surviving grant does not let the plugin act while a new request is
	// still open: an undecided plugin is refused entirely.
	if _, err := runtime.Call(ctx, plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default"}`)); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("call with an open request = %v, want permission", err)
	}
}

func TestUnknownHostServiceIsRejectedAtRegistration(t *testing.T) {
	manifest := protocol.Manifest{
		Protocol:    protocol.Version,
		Kind:        protocol.KindPlugin,
		ID:          "reader",
		Version:     "1.0.0",
		Permissions: []string{"history.query", "history.everything"},
	}
	err := manifest.Validate()
	if err == nil {
		t.Fatal("a manifest naming an unknown host service must be rejected")
	}
	if !strings.Contains(err.Error(), "history.everything") {
		t.Fatalf("error = %v, want the unknown name", err)
	}
	manifest.Permissions = []string{"history.query"}
	if err := manifest.Validate(); err != nil {
		t.Fatalf("known host service rejected: %v", err)
	}
}

func TestSettingsArePushedOnRegistrationAndOnDemand(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	ctx := context.Background()
	if err := runtime.store.SavePluginConfig(ctx, "reminder",
		json.RawMessage(`{"minutes":10,"token":"s3cret"}`)); err != nil {
		t.Fatalf("save config: %v", err)
	}
	plugin := &fakePlugin{id: "reminder", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "reminder",
	}}
	runtime.PluginRegistered(plugin)
	// Registration pushes in the background, because the plugin cannot open its
	// command stream before the register response reaches it.
	deadline := time.Now().Add(2 * time.Second)
	for len(plugin.settings) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(plugin.settings) != 1 {
		t.Fatalf("settings pushes on registration = %d, want 1", len(plugin.settings))
	}
	var values map[string]any
	if err := json.Unmarshal(plugin.settings[0], &values); err != nil {
		t.Fatalf("decode pushed settings: %v", err)
	}
	if values["minutes"] != float64(10) || values["token"] != "s3cret" {
		t.Fatalf("pushed settings = %v", values)
	}

	if err := runtime.store.SavePluginConfig(ctx, "reminder",
		json.RawMessage(`{"minutes":20}`)); err != nil {
		t.Fatalf("save config: %v", err)
	}
	if err := runtime.PushConfig(ctx, "reminder"); err != nil {
		t.Fatalf("push config: %v", err)
	}
	if len(plugin.settings) != 2 {
		t.Fatalf("settings pushes = %d, want 2", len(plugin.settings))
	}
	if err := runtime.PushConfig(ctx, "offline"); !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("offline push error = %v, want unavailable", err)
	}
}

func TestToolsListAndCall(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	toolbox := &fakePlugin{id: "toolbox", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "toolbox",
		Tools: []protocol.ToolDescriptor{{Name: "lookup", Description: "find"}},
	}}
	toolbox.toolResult = protocol.ToolResult{
		Content:    []protocol.Segment{{Type: "text", Text: "found"}},
		Structured: json.RawMessage(`{"id":7}`),
	}
	runtime.PluginRegistered(toolbox)

	tools := runtime.ListTools("")
	if len(tools) != 1 || tools[0].Name != "lookup" || tools[0].PluginID != "toolbox" {
		t.Fatalf("tools = %+v", tools)
	}
	if len(runtime.ListTools("toolbox")) != 0 {
		t.Fatal("a plugin should not list its own tools")
	}

	result, err := runtime.CallTool(context.Background(), "plugin:caller", "toolbox.lookup", nil)
	if err != nil {
		t.Fatalf("call tool: %v", err)
	}
	if len(result.Content) != 1 || result.Content[0].Text != "found" {
		t.Fatalf("tool result = %+v", result)
	}
	if len(toolbox.toolCalls) != 1 || toolbox.toolCalls[0] != "lookup" {
		t.Fatalf("tool calls = %+v", toolbox.toolCalls)
	}

	if _, err := runtime.CallTool(context.Background(), "plugin:caller", "missing.lookup", nil); !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("missing plugin error = %v", err)
	}
}

func TestCallToolValidatesArgumentsAgainstInputSchema(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	toolbox := &fakePlugin{id: "toolbox", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "toolbox",
		Tools: []protocol.ToolDescriptor{{
			Name: "lookup",
			InputSchema: json.RawMessage(`{
				"type":"object",
				"required":["query"],
				"properties":{"query":{"type":"string"}},
				"additionalProperties":false
			}`),
		}},
	}}
	runtime.PluginRegistered(toolbox)

	if _, err := runtime.CallTool(context.Background(), "plugin:caller", "toolbox.lookup",
		json.RawMessage(`{"limit":1}`)); !errors.Is(err, channel.ErrInvalid) {
		t.Fatalf("invalid arguments error = %v, want invalid", err)
	}
	if len(toolbox.toolCalls) != 0 {
		t.Fatalf("plugin received invalid arguments: %+v", toolbox.toolCalls)
	}
	if _, err := runtime.CallTool(context.Background(), "plugin:caller", "toolbox.lookup",
		json.RawMessage(`{"query":"x"}`)); err != nil {
		t.Fatalf("valid arguments: %v", err)
	}
	if len(toolbox.toolCalls) != 1 {
		t.Fatalf("tool calls = %+v", toolbox.toolCalls)
	}
}

// Manifest ids and tool names may contain dots, so "<plugin>.<tool>" cannot be
// split at the first dot. The resolver must find the plugin id that actually
// declares the tool.
func TestCallToolResolvesDottedPluginAndToolNames(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	dottedPlugin := &fakePlugin{id: "tool.box", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "tool.box",
		Tools: []protocol.ToolDescriptor{{Name: "lookup"}},
	}}
	dottedTool := &fakePlugin{id: "toolbox", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "toolbox",
		Tools: []protocol.ToolDescriptor{{Name: "a.b"}},
	}}
	runtime.PluginRegistered(dottedPlugin)
	runtime.PluginRegistered(dottedTool)

	if _, err := runtime.CallTool(context.Background(), "plugin:caller", "tool.box.lookup", nil); err != nil {
		t.Fatalf("dotted plugin id: %v", err)
	}
	if len(dottedPlugin.toolCalls) != 1 || dottedPlugin.toolCalls[0] != "lookup" {
		t.Fatalf("dotted plugin tool calls = %+v", dottedPlugin.toolCalls)
	}
	if _, err := runtime.CallTool(context.Background(), "plugin:caller", "toolbox.a.b", nil); err != nil {
		t.Fatalf("dotted tool name: %v", err)
	}
	if len(dottedTool.toolCalls) != 1 || dottedTool.toolCalls[0] != "a.b" {
		t.Fatalf("dotted tool calls = %+v", dottedTool.toolCalls)
	}
	// A tool the dotted plugin does not declare is a not-found, not an
	// "unknown plugin" error from a first-dot split.
	if _, err := runtime.CallTool(context.Background(), "plugin:caller", "tool.box.missing", nil); !errors.Is(err, channel.ErrNotFound) {
		t.Fatalf("missing tool error = %v, want not found", err)
	}
}

// "a.b.c" is ambiguous: plugin "a.b" with tool "c" and plugin "a" with tool
// "b.c". The plugin that declares the tool wins; the longest declared id wins
// when both do, and resolution follows the plugins that are online.
func TestCallToolPrefersDeclaredToolOverLongestPrefix(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	short := &fakePlugin{id: "a", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "a",
		Tools: []protocol.ToolDescriptor{{Name: "b.c"}},
	}}
	long := &fakePlugin{id: "a.b", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "a.b",
		Tools: []protocol.ToolDescriptor{{Name: "c"}},
	}}
	runtime.PluginRegistered(short)
	runtime.PluginRegistered(long)

	if _, err := runtime.CallTool(context.Background(), "plugin:caller", "a.b.c", nil); err != nil {
		t.Fatalf("call a.b.c: %v", err)
	}
	if len(long.toolCalls) != 1 || long.toolCalls[0] != "c" {
		t.Fatalf("long plugin tool calls = %+v", long.toolCalls)
	}
	if len(short.toolCalls) != 0 {
		t.Fatalf("short plugin was called: %+v", short.toolCalls)
	}

	runtime.PluginRemoved(long)
	if _, err := runtime.CallTool(context.Background(), "plugin:caller", "a.b.c", nil); err != nil {
		t.Fatalf("call a.b.c after removal: %v", err)
	}
	if len(short.toolCalls) != 1 || short.toolCalls[0] != "b.c" {
		t.Fatalf("short plugin tool calls = %+v", short.toolCalls)
	}
}

// The admin invoke endpoint knows the plugin id and the tool name separately,
// so it must not re-parse a dotted tool name as a plugin prefix. CallToolFor
// reaches the named tool even when a longer plugin id would win the qualified
// form.
func TestCallToolForUsesExplicitPluginAndTool(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	short := &fakePlugin{id: "a", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "a",
		Tools: []protocol.ToolDescriptor{{Name: "b.c"}},
	}}
	long := &fakePlugin{id: "a.b", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "a.b",
		Tools: []protocol.ToolDescriptor{{Name: "c"}},
	}}
	runtime.PluginRegistered(short)
	runtime.PluginRegistered(long)

	if _, err := runtime.CallToolFor(context.Background(), "admin:owner", "a", "b.c", nil); err != nil {
		t.Fatalf("CallToolFor a.b.c: %v", err)
	}
	if len(short.toolCalls) != 1 || short.toolCalls[0] != "b.c" {
		t.Fatalf("explicit plugin tool calls = %+v", short.toolCalls)
	}
	if len(long.toolCalls) != 0 {
		t.Fatalf("longer plugin was called: %+v", long.toolCalls)
	}
	if _, err := runtime.CallToolFor(context.Background(), "admin:owner", "a", "missing", nil); !errors.Is(err, channel.ErrNotFound) {
		t.Fatalf("missing tool error = %v, want not found", err)
	}
	if _, err := runtime.CallToolFor(context.Background(), "admin:owner", "", "c", nil); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("empty plugin id error = %v, want unsupported", err)
	}
}

// The chat-side approval path is gone: /bot keeps status and plugins, and /bot
// pm is no longer a command the owner can use to grant anything.
func TestBotCommandsWithoutChatSideApprovals(t *testing.T) {
	runtime, sender, _ := newTestRuntime(t)
	command := dispatch.BotCommand{
		ChannelID:      "wechat:default",
		ConversationID: "wechat:default/owner",
		ChatType:       channel.ChatPrivate,
		SenderID:       "wechat:default/owner",
		Command:        "pm grant reader history.query",
	}
	runtime.HandleBotCommand(context.Background(), command)
	if len(sender.sent) != 1 {
		t.Fatalf("sent replies = %d, want 1", len(sender.sent))
	}
	if sender.sent[0].Target.ID != "owner" {
		t.Fatalf("reply target = %q, want unscoped owner", sender.sent[0].Target.ID)
	}
	if body := sender.sent[0].Segments[0].Text; !strings.Contains(body, "未知命令") {
		t.Fatalf("pm reply = %q, want an unknown-command answer", body)
	}
	rows, err := runtime.store.ListPluginCapabilities(context.Background(), "reader")
	if err != nil {
		t.Fatalf("list capabilities: %v", err)
	}
	if len(rows) != 0 {
		t.Fatalf("/bot pm granted something: %+v", rows)
	}

	for _, name := range []string{"status", "plugins"} {
		command.Command = name
		runtime.HandleBotCommand(context.Background(), command)
	}
	if len(sender.sent) != 3 {
		t.Fatalf("sent replies = %d, want 3", len(sender.sent))
	}
	if body := sender.sent[1].Segments[0].Text; !strings.Contains(body, "宿主在线") {
		t.Fatalf("status reply = %q", body)
	}
	if body := sender.sent[2].Segments[0].Text; !strings.Contains(body, "在线插件") {
		t.Fatalf("plugins reply = %q", body)
	}
}
