package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"relaybot/channel"
	"relaybot/channel/protocol"
)

func scopeFixture(t *testing.T) (*Runtime, *fakeSender) {
	t.Helper()
	runtime, sender, _ := newTestRuntime(t)
	plugin := &fakePlugin{id: "reader", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "reader",
		Permissions: []string{"history.query", "message.send"},
	}}
	runtime.PluginRegistered(plugin)
	for _, capability := range []string{"history.query", "message.send"} {
		if err := runtime.store.SetPluginCapability(context.Background(), "reader", capability, true); err != nil {
			t.Fatalf("grant %s: %v", capability, err)
		}
	}
	if err := runtime.store.SetPluginAccessMode(context.Background(), "reader", "whitelist"); err != nil {
		t.Fatal(err)
	}
	if err := runtime.store.AddPluginAccessScope(context.Background(), "reader", "wechat:default/allowed"); err != nil {
		t.Fatal(err)
	}
	return runtime, sender
}

func TestScopedHistoryRequiresGrantedConversation(t *testing.T) {
	runtime, _ := scopeFixture(t)
	plugin := runtime.sessions["reader"]

	if _, err := runtime.Call(context.Background(), plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default"}`)); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("channel-wide scoped query error = %v, want permission", err)
	}
	if _, err := runtime.Call(context.Background(), plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default","conversationId":"wechat:default/denied"}`)); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("denied conversation error = %v, want permission", err)
	}
	if _, err := runtime.Call(context.Background(), plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default","conversationId":"wechat:default/allowed"}`)); err != nil {
		t.Fatalf("allowed conversation: %v", err)
	}
}

func TestAllDataScopeAllowsCrossChannelQuery(t *testing.T) {
	runtime, _ := scopeFixture(t)
	plugin := runtime.sessions["reader"]
	if err := runtime.store.SetPluginScope(context.Background(), "reader", "data_scope", "all"); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Call(context.Background(), plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default"}`)); err != nil {
		t.Fatalf("all-scope channel query: %v", err)
	}
	if _, err := runtime.Call(context.Background(), plugin, "history.query",
		json.RawMessage(`{}`)); err != nil {
		t.Fatalf("all-scope cross-channel query: %v", err)
	}
}

func TestSendScopeIsEnforced(t *testing.T) {
	runtime, sender := scopeFixture(t)
	plugin := runtime.sessions["reader"]
	payload := func(id string) json.RawMessage {
		raw, _ := json.Marshal(map[string]any{
			"target": map[string]any{
				"channelId": "wechat:default", "id": id, "chatType": "group",
			},
			"segments": []map[string]any{{"type": "text", "text": "hi"}},
		})
		return raw
	}
	if _, err := runtime.Call(context.Background(), plugin, "message.send",
		payload("wechat:default/denied")); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("denied send error = %v, want permission", err)
	}
	if _, err := runtime.Call(context.Background(), plugin, "message.send",
		payload("wechat:default/allowed")); err != nil {
		t.Fatalf("allowed send: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(sender.sent))
	}
	if err := runtime.store.SetPluginScope(context.Background(), "reader", "send_scope", "all"); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Call(context.Background(), plugin, "message.send",
		payload("wechat:default/denied")); err != nil {
		t.Fatalf("all-scope send: %v", err)
	}
	if len(sender.sent) != 2 {
		t.Fatalf("sent = %d, want 2", len(sender.sent))
	}
}
