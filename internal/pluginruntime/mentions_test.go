package pluginruntime

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/dispatch"
	"github.com/wisdomLei/relaybot/internal/domain"
)

// seedGroupMember records one group message so the host's roster
// (room_members) knows the sender, the way a real inbound message does.
func seedGroupMember(t *testing.T, runtime *Runtime, conversationID, senderID string) {
	t.Helper()
	message := domain.Message{
		ChannelID:        "wechat:default",
		ExternalID:       "seed-" + senderID,
		ConversationID:   conversationID,
		ConversationName: conversationID,
		ChatType:         domain.ChatGroup,
		RoomID:           conversationID,
		SenderID:         senderID,
		SenderName:       senderID,
		Direction:        domain.DirectionInbound,
		MessageType:      "text",
		Body:             "hello",
		Timestamp:        time.Now(),
	}
	if _, _, err := runtime.store.SaveMessage(context.Background(), message); err != nil {
		t.Fatalf("seed message: %v", err)
	}
}

func sendWithMentions(t *testing.T, runtime *Runtime, targetID string, mentions []string) {
	t.Helper()
	payload, err := json.Marshal(map[string]any{
		"target": map[string]any{
			"channelId": "wechat:default", "id": targetID, "chatType": "group",
		},
		"segments": []map[string]any{{"type": "text", "text": "hi"}},
		"mentions": mentions,
	})
	if err != nil {
		t.Fatal(err)
	}
	plugin := runtime.sessions["reader"]
	if _, err := runtime.Call(context.Background(), plugin, "message.send", payload); err != nil {
		t.Fatalf("message.send: %v", err)
	}
}

func TestMessageSendKeepsMemberMentionsAndDropsInventedOnes(t *testing.T) {
	runtime, sender := scopeFixture(t)
	seedGroupMember(t, runtime, "wechat:default/allowed", "wechat:default/wxid_alice")

	sendWithMentions(t, runtime, "wechat:default/allowed", []string{
		"wechat:default/wxid_alice",
		"wechat:default/wxid_invented",
	})
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(sender.sent))
	}
	mentions := sender.sent[0].Mentions
	if len(mentions) != 1 || mentions[0] != "wxid_alice" {
		t.Fatalf("mentions = %#v, want [wxid_alice]", mentions)
	}
	events, err := runtime.store.ListAudit(context.Background(), 50)
	if err != nil {
		t.Fatalf("list audit: %v", err)
	}
	found := false
	for _, event := range events {
		if event.Action == "message.send.mentions_dropped" && event.Detail == "wechat:default/wxid_invented" {
			found = true
		}
	}
	if !found {
		t.Fatalf("dropped mention was not audited: %#v", events)
	}
}

func TestMessageSendAcceptsBareMentionID(t *testing.T) {
	runtime, sender := scopeFixture(t)
	seedGroupMember(t, runtime, "wechat:default/allowed", "wechat:default/wxid_alice")

	sendWithMentions(t, runtime, "wechat:default/allowed", []string{"wxid_alice"})
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(sender.sent))
	}
	if mentions := sender.sent[0].Mentions; len(mentions) != 1 || mentions[0] != "wxid_alice" {
		t.Fatalf("mentions = %#v, want [wxid_alice]", mentions)
	}
}

func TestPluginReplyDropsInventedMentions(t *testing.T) {
	runtime, sender := scopeFixture(t)
	seedGroupMember(t, runtime, "wechat:default/allowed", "wechat:default/wxid_alice")

	delivery := dispatch.Delivery{
		ChannelID: "wechat:default",
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "wechat:default/allowed", ChatType: channel.ChatGroup,
		},
	}
	wire := protocol.Outbound{
		Target:   protocol.Conversation{ChannelID: "wechat:default", ID: "wechat:default/allowed"},
		Segments: []protocol.Segment{{Type: "text", Text: "hi"}},
		Mentions: []string{"wechat:default/wxid_alice", "wechat:default/wxid_invented"},
	}
	if err := runtime.sendReply(context.Background(), delivery, "reader", wire); err != nil {
		t.Fatalf("sendReply: %v", err)
	}
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(sender.sent))
	}
	if mentions := sender.sent[0].Mentions; len(mentions) != 1 || mentions[0] != "wxid_alice" {
		t.Fatalf("mentions = %#v, want [wxid_alice]", mentions)
	}
}

func TestMessageSendDropsMentionsInDirectChat(t *testing.T) {
	runtime, sender := scopeFixture(t)
	// A direct chat has no group roster: room_members never records it.
	if err := runtime.store.AddPluginAccessScope(context.Background(), "reader", "wechat:default/wxid_carol"); err != nil {
		t.Fatal(err)
	}
	sendWithMentions(t, runtime, "wechat:default/wxid_carol", []string{"wxid_carol", "wxid_invented"})
	if len(sender.sent) != 1 {
		t.Fatalf("sent = %d, want 1", len(sender.sent))
	}
	if mentions := sender.sent[0].Mentions; len(mentions) != 0 {
		t.Fatalf("mentions = %#v, want none", mentions)
	}
}
