package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/domain"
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

// The scoped access check is exact, so the stored query must be exact too: a
// second conversation in the same channel whose display name contains the
// granted identity must not appear in the result.
func TestScopedHistoryDoesNotLeakByDisplayName(t *testing.T) {
	runtime, _ := scopeFixture(t)
	ctx := context.Background()
	now := time.Now()
	for _, message := range []domain.Message{
		{
			ChannelID: "wechat:default", ExternalID: "allowed-1",
			ConversationID: "wechat:default/allowed", ConversationName: "allowed",
			ChatType: domain.ChatGroup, RoomID: "wechat:default/allowed",
			SenderID: "wechat:default/wxid_alice", SenderName: "Alice",
			Direction: domain.DirectionInbound, MessageType: "text",
			Body: "inside", Timestamp: now,
		},
		{
			ChannelID: "wechat:default", ExternalID: "mirror-1",
			ConversationID:   "wechat:default/allowed-mirror",
			ConversationName: "wechat:default/allowed 通知群",
			ChatType:         domain.ChatGroup, RoomID: "wechat:default/allowed-mirror",
			SenderID: "wechat:default/wxid_bob", SenderName: "Bob",
			Direction: domain.DirectionInbound, MessageType: "text",
			Body: "outside", Timestamp: now,
		},
	} {
		if _, _, err := runtime.store.SaveMessage(ctx, message); err != nil {
			t.Fatalf("save %s: %v", message.ExternalID, err)
		}
	}

	plugin := runtime.sessions["reader"]
	payload, err := runtime.Call(ctx, plugin, "history.query",
		json.RawMessage(`{"channelId":"wechat:default","conversationId":"wechat:default/allowed"}`))
	if err != nil {
		t.Fatalf("history.query: %v", err)
	}
	var result struct {
		Messages []historyMessage `json:"messages"`
	}
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(result.Messages) != 1 {
		t.Fatalf("messages = %d, want 1: %#v", len(result.Messages), result.Messages)
	}
	if result.Messages[0].ConversationID != "wechat:default/allowed" ||
		result.Messages[0].Body != "inside" {
		t.Fatalf("unexpected message: %#v", result.Messages[0])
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
