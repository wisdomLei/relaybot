package engine

import (
	"testing"
	"time"

	"relaybot/channel"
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
			Segments: channel.TextSegments("你好"),
			Mentions: []channel.Actor{
				{ChannelID: "wechat:default", ID: "wxid_bot"},
			},
			Native: &channel.NativeMessage{
				Key: "99", ID: "12", NewID: "99", Type: "1",
				Raw: `{"type":1}`, ReceiverID: "wxid_bot", ReceiverName: "机器人",
				QuoteSenderID: "wxid_bot", QuoteText: "原文", RoomName: "测试群",
			},
		},
	}
	incoming, ok := inboundFromEvent(event)
	if !ok {
		t.Fatal("event was not converted")
	}
	if incoming.ChannelID != "wechat:default" || incoming.EventID != "99" ||
		incoming.RoomID != "room@chatroom" || incoming.RoomName != "测试群" {
		t.Fatalf("inbound = %#v", incoming)
	}
	if incoming.CoreID != "12" || incoming.CoreNewID != "99" || incoming.MessageType != "1" ||
		incoming.QuoteSenderID != "wxid_bot" || incoming.QuoteText != "原文" {
		t.Fatalf("native fields = %#v", incoming)
	}
	if len(incoming.Remind) != 1 || incoming.Remind[0] != "wxid_bot" {
		t.Fatalf("mentions = %#v", incoming.Remind)
	}
}

func TestInboundFromEventIgnoresNonMessages(t *testing.T) {
	if _, ok := inboundFromEvent(channel.Event{Type: channel.EventUnknown}); ok {
		t.Fatal("unknown event was converted to a message")
	}
}
