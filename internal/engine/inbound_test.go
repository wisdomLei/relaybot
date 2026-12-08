package engine

import (
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

func TestInboundFromEventPreservesEngineFields(t *testing.T) {
	event := channel.Event{
		ID: "99", ChannelID: "wechat:default", Type: channel.EventMessageCreated,
		OccurredAt: time.Unix(1700000000, 0),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup, Name: "测试群",
		},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_a", Name: "张三"},
		Message: &channel.Message{
			Ref:      channel.MessageRef{ChannelID: "wechat:default", ID: "99"},
			Kind:     channel.MessageKindChat,
			Segments: channel.TextSegments("你好"),
			Mentions: []channel.Actor{
				{ChannelID: "wechat:default", ID: "wxid_bot"},
			},
			Quote: &channel.Quote{
				Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_bot"},
				Text:   "原文",
			},
			Passthrough: &channel.Passthrough{Format: "wechat.raw", Data: []byte(`{"type":1}`)},
		},
	}
	incoming, ok := inboundFromEvent(event)
	if !ok {
		t.Fatal("event was not converted")
	}
	if incoming.ChannelID != "wechat:default" || incoming.EventID != "99" || incoming.ExternalID != "99" ||
		incoming.RoomID != "room@chatroom" || incoming.RoomName != "测试群" {
		t.Fatalf("inbound = %#v", incoming)
	}
	if incoming.Kind != channel.MessageKindChat || incoming.MessageType != "text" {
		t.Fatalf("kind = %#v", incoming)
	}
	if incoming.Quote == nil || incoming.Quote.Sender.ID != "wxid_bot" || incoming.Quote.Text != "原文" {
		t.Fatalf("quote = %#v", incoming.Quote)
	}
	if incoming.Passthrough == nil || string(incoming.Passthrough.Data) != `{"type":1}` {
		t.Fatalf("passthrough = %#v", incoming.Passthrough)
	}
	if len(incoming.Mentions) != 1 || incoming.Mentions[0].ID != "wxid_bot" {
		t.Fatalf("mentions = %#v", incoming.Mentions)
	}
}

func TestInboundFromEventIgnoresNonMessages(t *testing.T) {
	if _, ok := inboundFromEvent(channel.Event{Type: channel.EventUnknown}); ok {
		t.Fatal("unknown event was converted to a message")
	}
}
