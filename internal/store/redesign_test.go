package store

import (
	"context"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
)

func TestQueryReadOnlyRejectsWritesAndMultipleStatements(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)

	if _, err := st.QueryReadOnly(ctx, "DELETE FROM messages", 10); err == nil {
		t.Fatal("write statement must be rejected")
	}
	if _, err := st.QueryReadOnly(ctx, "SELECT 1; SELECT 2", 10); err == nil {
		t.Fatal("multiple statements must be rejected")
	}
	if _, err := st.QueryReadOnly(ctx, "SELECT 'semi;colon' AS value", 10); err != nil {
		t.Fatalf("a quoted semicolon is still one statement: %v", err)
	}
	result, err := st.QueryReadOnly(ctx, "SELECT count(*) AS n FROM messages", 10)
	if err != nil {
		t.Fatalf("read-only select failed: %v", err)
	}
	if len(result.Columns) != 1 || result.Columns[0] != "n" || len(result.Rows) != 1 {
		t.Fatalf("unexpected result: %#v", result)
	}
}

func TestMessageFiltersMatchResolvedNames(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	now := time.Now()
	if _, _, err := st.SaveMessage(ctx, domain.Message{
		ExternalID: "name-filter-1", ConversationID: "10001@chatroom", ConversationName: "产品研发群",
		ChatType: domain.ChatGroup, RoomID: "10001@chatroom",
		SenderID: "wxid_zhang", SenderName: "张三",
		Direction: domain.DirectionInbound, MessageType: "text", Body: "今天发版",
		Timestamp: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SaveMessage(ctx, domain.Message{
		ExternalID: "name-filter-2", ConversationID: "wxid_li", ConversationName: "李四",
		ChatType: domain.ChatPrivate, SenderID: "wxid_li", SenderName: "李四",
		Direction: domain.DirectionInbound, MessageType: "text", Body: "收到",
		Timestamp: now,
	}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name   string
		filter domain.MessageFilter
		want   int
	}{
		{"conversation title", domain.MessageFilter{ConversationID: "研发"}, 1},
		{"conversation id", domain.MessageFilter{ConversationID: "10001@chatroom"}, 1},
		{"sender name", domain.MessageFilter{SenderID: "张三"}, 1},
		{"sender id", domain.MessageFilter{SenderID: "wxid_li"}, 1},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			count, err := st.CountMessages(ctx, testCase.filter)
			if err != nil {
				t.Fatal(err)
			}
			if count != testCase.want {
				t.Fatalf("count = %d, want %d", count, testCase.want)
			}
		})
	}

	if count, err := st.CountMessages(ctx, domain.MessageFilter{Query: "今天"}); err != nil || count != 1 {
		t.Fatalf("body search = %d, %v", count, err)
	}
}

// A plugin asks for one conversation by its stored identity. Another
// conversation in the same channel whose display name contains that identity
// must not leak rows into the result, while the panel box keeps matching
// display names.
func TestExactConversationFilterIgnoresDisplayNames(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	now := time.Now()
	save := func(externalID, conversationID, conversationName string) {
		t.Helper()
		if _, _, err := st.SaveMessage(ctx, domain.Message{
			ChannelID: "wechat:default", ExternalID: externalID,
			ConversationID: conversationID, ConversationName: conversationName,
			ChatType: domain.ChatGroup, RoomID: conversationID,
			SenderID: "wechat:default/wxid_alice", SenderName: "Alice",
			Direction: domain.DirectionInbound, MessageType: "text",
			Body: "hello " + externalID, Timestamp: now,
		}); err != nil {
			t.Fatalf("save %s: %v", externalID, err)
		}
	}
	// The display names are substrings of each other, and the second one also
	// contains the first conversation's full identity.
	save("m-alpha", "wechat:default/alpha", "alpha")
	save("m-beta", "wechat:default/alpha-beta", "wechat:default/alpha 通知群")

	// The panel keeps the display-name behaviour for both a bare name and an
	// identity that happens to appear inside another display name.
	for _, filter := range []domain.MessageFilter{
		{ConversationID: "alpha"},
		{ConversationID: "wechat:default/alpha"},
	} {
		count, err := st.CountMessages(ctx, filter)
		if err != nil {
			t.Fatal(err)
		}
		if count != 2 {
			t.Fatalf("display-name filter %q count = %d, want 2", filter.ConversationID, count)
		}
	}

	exact := domain.MessageFilter{ConversationID: "wechat:default/alpha", ConversationIDExact: true}
	messages, err := st.SearchMessages(ctx, exact)
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 1 || messages[0].ConversationID != "wechat:default/alpha" {
		t.Fatalf("exact filter returned %d messages: %#v", len(messages), messages)
	}
	if count, err := st.CountMessages(ctx, exact); err != nil || count != 1 {
		t.Fatalf("exact count = %d, %v, want 1", count, err)
	}
	ascending, err := st.ListMessagesAscending(ctx, exact)
	if err != nil {
		t.Fatal(err)
	}
	if len(ascending) != 1 || ascending[0].ConversationID != "wechat:default/alpha" {
		t.Fatalf("exact ascending filter returned %d messages", len(ascending))
	}
}
