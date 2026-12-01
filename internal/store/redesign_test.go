package store

import (
	"context"
	"testing"
	"time"

	"relaybot/internal/domain"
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

func TestEffectivePoliciesInheritTriState(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	if err := st.UpsertPlugin(ctx, domain.Plugin{ID: "demo", Name: "Demo", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	on, off := true, false
	if err := st.SetPluginPolicyOverride(ctx, "demo", "", &on, domain.MentionRequire); err != nil {
		t.Fatal(err)
	}
	// A group row with enabled=NULL and mention=inherit follows both defaults.
	if err := st.SetPluginPolicyOverride(ctx, "demo", "room@chatroom", nil, domain.MentionInherit); err != nil {
		t.Fatal(err)
	}
	policy, found, err := st.GetPluginPolicy(ctx, "demo", "room@chatroom")
	if err != nil || !found {
		t.Fatalf("group policy not found: %v", err)
	}
	if policy.EnabledSet {
		t.Fatal("group row must record that enabled follows the default")
	}
	policies, err := st.EffectivePluginPolicies(ctx, "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	effective := policies["demo"]
	if !effective.Enabled || effective.Mention != domain.MentionRequire {
		t.Fatalf("inherited policy = %#v", effective)
	}

	// Flipping the default flips every inheriting group.
	if err := st.SetPluginPolicyOverride(ctx, "demo", "", &off, domain.MentionNever); err != nil {
		t.Fatal(err)
	}
	policies, err = st.EffectivePluginPolicies(ctx, "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	effective = policies["demo"]
	if effective.Enabled || effective.Mention != domain.MentionNever {
		t.Fatalf("policy after default flip = %#v", effective)
	}

	// An explicit group value wins over the default.
	if err := st.SetPluginPolicyOverride(ctx, "demo", "room@chatroom", &on, domain.MentionRequire); err != nil {
		t.Fatal(err)
	}
	policies, err = st.EffectivePluginPolicies(ctx, "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	effective = policies["demo"]
	if !effective.Enabled || effective.Mention != domain.MentionRequire {
		t.Fatalf("explicit group policy = %#v", effective)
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
