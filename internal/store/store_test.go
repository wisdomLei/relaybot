package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relaybot/internal/domain"
)

func testStore(t *testing.T) *Store {
	t.Helper()
	store, err := Open(filepath.Join(t.TempDir(), "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func TestRecentContextBeforeExcludesTheTriggerAndLaterMessages(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	base := time.Now()
	save := func(key, body string, at time.Time) int64 {
		t.Helper()
		id, _, err := st.SaveMessage(ctx, domain.Message{
			CoreKey: key, ConversationID: "room@chatroom", ChatType: domain.ChatGroup,
			SenderID: "wxid_user", MessageType: "text", Direction: domain.DirectionInbound,
			Body: body, Timestamp: at,
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	save("k1", "早", base.Add(-time.Minute))
	trigger := save("k2", "现在几点", base)
	save("k3", "顺便问下天气", base.Add(time.Second))

	before, err := st.RecentContextBefore(ctx, "room@chatroom", 10, trigger)
	if err != nil {
		t.Fatal(err)
	}
	if len(before) != 1 || before[0].Text != "早" {
		t.Fatalf("context before the trigger = %#v", before)
	}
	all, err := st.RecentContext(ctx, "room@chatroom", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 3 {
		t.Fatalf("unbounded context = %#v", all)
	}
}

func TestMessageDeduplicationByEachCoreIdentity(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	base := domain.Message{ConversationID: "room@chatroom", ChatType: domain.ChatGroup, Body: "hello"}
	base.CoreKey = "first"
	base.CoreID = "100"
	if _, inserted, err := store.SaveMessage(ctx, base); err != nil || !inserted {
		t.Fatalf("save first message: %v %v", inserted, err)
	}
	base.CoreKey = "second"
	base.CoreID = "101"
	base.CoreNewID = "200"
	if _, inserted, err := store.SaveMessage(ctx, base); err != nil || !inserted {
		t.Fatalf("save second message: %v %v", inserted, err)
	}
	base.CoreKey = ""
	if _, inserted, err := store.SaveMessage(ctx, base); err != nil || inserted {
		t.Fatalf("expected core ID deduplication: %v %v", inserted, err)
	}
	base.CoreID = ""
	base.CoreNewID = "201"
	base.CoreKey = "third"
	if _, inserted, err := store.SaveMessage(ctx, base); err != nil || !inserted {
		t.Fatalf("message without old ID should save: %v %v", inserted, err)
	}
}

func TestMessageByCoreRefFindsQuotedRecordOriginal(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	raw := `{"content":{"value":"<msg><appmsg><type>19</type><recorditem><![CDATA[<recordinfo><title>记录</title></recordinfo>]]></recorditem></appmsg></msg>"}}`
	if _, _, err := st.SaveMessage(ctx, domain.Message{
		CoreKey: "2625428007617914798", CoreID: "1280064253", CoreNewID: "2625428007617914798",
		ConversationID: "wxid_peer", ChatType: domain.ChatPrivate,
		SenderID: "wxid_peer", MessageType: "app", Body: "记录", RawJSON: raw,
	}); err != nil {
		t.Fatal(err)
	}
	message, found, err := st.MessageByCoreRef(ctx, "wxid_peer", "2625428007617914798")
	if err != nil || !found || message.MessageType != "app" || !strings.Contains(message.RawJSON, "recordinfo") {
		t.Fatalf("lookup = %+v, %v, %v", message, found, err)
	}
	if _, found, err := st.MessageByCoreRef(ctx, "other@chatroom", "2625428007617914798"); err != nil || found {
		t.Fatalf("another conversation must not resolve the quote: found=%v err=%v", found, err)
	}
	if _, found, err := st.MessageByCoreRef(ctx, "wxid_peer", ""); err != nil || found {
		t.Fatalf("empty ref must not match: found=%v err=%v", found, err)
	}
}

func TestSaveMessageTreatsZeroCoreIDAsEmpty(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	first := domain.Message{
		CoreKey: "out:room@chatroom:c1", CoreID: "0", CoreNewID: "11",
		ConversationID: "room@chatroom", ChatType: domain.ChatGroup,
		Direction: domain.DirectionOutbound, Body: "第一条回复",
	}
	if _, inserted, err := store.SaveMessage(ctx, first); err != nil || !inserted {
		t.Fatalf("save first outbound: %v %v", inserted, err)
	}
	second := first
	second.CoreKey = "out:room@chatroom:c2"
	second.CoreNewID = "12"
	second.Body = "第二条回复"
	if _, inserted, err := store.SaveMessage(ctx, second); err != nil || !inserted {
		t.Fatalf("a zero receipt id must not swallow later replies: %v %v", inserted, err)
	}
	messages, err := store.ListMessagesAscending(ctx, domain.MessageFilter{ConversationID: "room@chatroom", Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	if len(messages) != 2 {
		t.Fatalf("messages = %d, want both outbound replies", len(messages))
	}
}

func TestListMessagesReturnsAIText(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	at := time.Now().Add(-time.Hour)
	if _, _, err := store.SaveMessage(ctx, domain.Message{
		CoreKey: "with-ai-text", ConversationID: "room@chatroom", ChatType: domain.ChatGroup,
		RoomID: "room@chatroom", SenderID: "wxid_a", SenderName: "张三",
		Direction: domain.DirectionInbound, MessageType: "app",
		Body:      "<msg><appmsg><title>原始</title></appmsg></msg>",
		AIText:    "[聊天记录] 周会纪要（3条）\n1. 周五发版",
		Timestamp: at,
	}); err != nil {
		t.Fatal(err)
	}
	// Query both list paths: the daily memory job uses ascending order, the
	// console search uses descending order.
	for name, query := range map[string]func(context.Context, domain.MessageFilter) ([]domain.Message, error){
		"ascending": store.ListMessagesAscending,
		"search":    store.SearchMessages,
	} {
		messages, err := query(ctx, domain.MessageFilter{ConversationID: "room@chatroom", Limit: 10})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(messages) != 1 {
			t.Fatalf("%s: messages = %d", name, len(messages))
		}
		if messages[0].AIText != "[聊天记录] 周会纪要（3条）\n1. 周五发版" {
			t.Fatalf("%s: ai_text = %q", name, messages[0].AIText)
		}
	}
}

func TestSaveGroupMessagePersistsConversationTitleAndContact(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	message := domain.Message{
		CoreKey: "group-name", ConversationID: "room@chatroom", ConversationName: "测试群",
		ChatType: domain.ChatGroup, RoomID: "room@chatroom",
		SenderID: "wxid_sender", SenderName: "张三", Body: "你好",
	}
	if _, inserted, err := store.SaveMessage(ctx, message); err != nil || !inserted {
		t.Fatalf("save group message: %v %v", inserted, err)
	}
	conversation, found, err := store.GetConversation(ctx, "room@chatroom")
	if err != nil || !found || conversation.Title != "测试群" {
		t.Fatalf("conversation = %+v, %v, %v", conversation, found, err)
	}
	name, kind, found, err := store.Contact(ctx, "room@chatroom")
	if err != nil || !found || name != "测试群" || kind != "group" {
		t.Fatalf("group contact = %q, %q, %v, %v", name, kind, found, err)
	}

	private := domain.Message{
		CoreKey: "private-name", ConversationID: "wxid_friend", ChatType: domain.ChatPrivate,
		SenderID: "wxid_friend", SenderName: "李四", Body: "在吗",
	}
	if _, inserted, err := store.SaveMessage(ctx, private); err != nil || !inserted {
		t.Fatalf("save private message: %v %v", inserted, err)
	}
	name, _, found, _ = store.Contact(ctx, "wxid_friend")
	if !found || name != "李四" {
		t.Fatalf("private contact = %q, %v", name, found)
	}
}

func TestNormalizePascalCaseDescriptor(t *testing.T) {
	raw, err := NormalizeDescriptorJSON([]byte(`{
		"Metadata":{"ID":"ai","Name":"AI","Version":"1.0.0"},
		"Commands":{"Roots":[{"Name":"admin","Aliases":["a"],"Scope":2,
			"Children":[{"Name":"reload","Aliases":["r"]}]}]},
		"Capabilities":[{"Name":"RELAYBOT.KEYWORD.INVOKE.V1"}],
		"HasConfig":true
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(raw, `"id":"ai"`) {
		t.Fatalf("normalized descriptor lost metadata: %s", raw)
	}
	if !strings.Contains(raw, `"name":"relaybot.keyword.invoke.v1"`) ||
		!strings.Contains(raw, `"Roots":[`) || !strings.Contains(raw, `"Children":[`) {
		t.Fatalf("normalized descriptor lost nested fields: %s", raw)
	}
}

func TestGroupNoMentionReturnedWithConversation(t *testing.T) {
	store := testStore(t)
	ctx := context.Background()
	if err := store.SetNoMention(ctx, "room@chatroom", true); err != nil {
		t.Fatal(err)
	}
	groups, err := store.ListGroupConversations(ctx)
	if err != nil || len(groups) != 1 || !groups[0].NoMention {
		t.Fatalf("unexpected groups: %#v %v", groups, err)
	}
}

func TestACLDenyAndAllowLists(t *testing.T) {
	rules := []domain.ACLRule{
		{Effect: "allow", Scope: "group", GroupID: "allowed@chatroom"},
		{Effect: "allow", Scope: "member", GroupID: "allowed@chatroom", Subject: "alice"},
		{Effect: "deny", Scope: "member", GroupID: "allowed@chatroom", Subject: "alice"},
	}
	if AclAllows(rules, nil, domain.ChatGroup, "allowed@chatroom", "alice") {
		t.Fatal("explicit member deny must win")
	}
	if AclAllows(rules, nil, domain.ChatGroup, "allowed@chatroom", "bob") {
		t.Fatal("member allow list must exclude other members")
	}
	if !AclAllows(nil, nil, domain.ChatGroup, "any@chatroom", "alice") {
		t.Fatal("empty lists must allow all")
	}
}

func TestACLGroupScopedMemberListsDoNotLeak(t *testing.T) {
	rules := []domain.ACLRule{
		{Effect: "allow", Scope: "member", GroupID: "one@chatroom", Subject: "alice"},
	}
	if !AclAllows(rules, nil, domain.ChatGroup, "one@chatroom", "alice") {
		t.Fatal("alice should be allowed in the configured group")
	}
	if AclAllows(rules, nil, domain.ChatGroup, "one@chatroom", "bob") {
		t.Fatal("bob should be excluded by the group-local member allow list")
	}
	if !AclAllows(rules, nil, domain.ChatGroup, "two@chatroom", "bob") {
		t.Fatal("another group must not inherit one group's member allow list")
	}
}

func TestACLGroupAllowListAndDenyPrecedence(t *testing.T) {
	rules := []domain.ACLRule{
		{Effect: "allow", Scope: "group", GroupID: "one@chatroom"},
		{Effect: "deny", Scope: "member", GroupID: "one@chatroom", Subject: "bob"},
		{Effect: "allow", Scope: "member", GroupID: "one@chatroom", Subject: "bob"},
		{Effect: "allow", Scope: "role", GroupID: "one@chatroom", Subject: "moderator"},
	}
	if AclAllows(rules, nil, domain.ChatGroup, "two@chatroom", "alice") {
		t.Fatal("group allow list must exclude groups that are not listed")
	}
	if AclAllows(rules, nil, domain.ChatGroup, "one@chatroom", "bob") {
		t.Fatal("explicit deny must beat a matching allow")
	}
	if !AclAllows(rules, []string{"moderator"}, domain.ChatGroup, "one@chatroom", "carol") {
		t.Fatal("matching local role should be allowed")
	}
	if AclAllows(rules, nil, domain.ChatGroup, "one@chatroom", "carol") {
		t.Fatal("member/role allow list should exclude unmatched members")
	}
}

func TestFindContactSelectorsAreExactAndStable(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	if err := store.UpsertContactDetails(ctx, "wxid_b", "小王", "friend", "客户"); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertContactDetails(ctx, "wxid_a", "小王", "friend", "老板"); err != nil {
		t.Fatal(err)
	}
	for selector, expected := range map[string]string{
		"wxid_b":           "wxid_b",
		"username::wxid_a": "wxid_a",
		"nickname::小王":     "wxid_a",
		"remark::老板":       "wxid_a",
	} {
		contact, found, err := store.FindContact(ctx, selector)
		if err != nil || !found || contact.Username != expected {
			t.Fatalf("FindContact(%q) = %#v, %v, %v; want %s", selector, contact, found, err, expected)
		}
	}
	if _, found, err := store.FindContact(ctx, "nickname::小"); err != nil || found {
		t.Fatalf("nickname matching must be exact: found=%v err=%v", found, err)
	}
	for _, selector := range []string{"", "::x", "alias::x", "remark::"} {
		if _, _, err := store.FindContact(ctx, selector); !errors.Is(err, ErrInvalidContactSelector) {
			t.Fatalf("selector %q should be invalid, got %v", selector, err)
		}
	}
}

func TestSearchMessagesJoinsDisplayNames(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	now := time.Now()
	if _, _, err := st.SaveMessage(ctx, domain.Message{
		CoreKey: "m1", ConversationID: "room@chatroom", ChatType: domain.ChatGroup,
		RoomID: "room@chatroom", SenderID: "wxid_b", Direction: domain.DirectionInbound,
		MessageType: "text", Body: "member message", Timestamp: now.Add(time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.SaveMessage(ctx, domain.Message{
		CoreKey: "m2", ConversationID: "room@chatroom", ChatType: domain.ChatGroup,
		RoomID: "room@chatroom", SenderID: "wxid_a", Direction: domain.DirectionInbound,
		MessageType: "text", Body: "contact message", Timestamp: now,
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertContact(ctx, "wxid_a", "小明", "contact"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRoomMember(ctx, "room@chatroom", "wxid_b", "小红"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetConversationTitle(ctx, "room@chatroom", "测试群"); err != nil {
		t.Fatal(err)
	}

	messages, err := st.SearchMessages(ctx, domain.MessageFilter{})
	if err != nil || len(messages) != 2 {
		t.Fatalf("messages = %d, err = %v", len(messages), err)
	}
	if messages[0].SenderName != "小红" || messages[1].SenderName != "小明" {
		t.Fatalf("sender names = %q, %q", messages[0].SenderName, messages[1].SenderName)
	}
	if messages[0].ConversationName != "测试群" {
		t.Fatalf("conversation name = %q", messages[0].ConversationName)
	}
}

func TestRecentContextUsesAITextAndPlaceholders(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	base := time.Now()
	save := func(key, messageType, body, aiText string, at time.Time) {
		t.Helper()
		if _, _, err := st.SaveMessage(ctx, domain.Message{
			CoreKey: key, ConversationID: "room@chatroom", ChatType: domain.ChatGroup,
			SenderID: "wxid_user", MessageType: messageType, Direction: domain.DirectionInbound,
			Body: body, AIText: aiText, Timestamp: at,
		}); err != nil {
			t.Fatal(err)
		}
	}
	// A new media row carries its readable form in ai_text.
	save("k1", "text", "你好", "", base.Add(-4*time.Minute))
	save("k2", "3", `<msg><img aeskey="secret"/></msg>`, "[图片]", base.Add(-3*time.Minute))
	save("k3", "34", "<voicemsg voiceurl=\"x\"/>", "[语音 2.4 秒] 早", base.Add(-2*time.Minute))
	// Legacy media row: ai_text empty, raw XML in body. It gets a type-level
	// placeholder, never its raw body.
	save("k4", "43", "<msg><videomsg/></msg>", "", base.Add(-time.Minute))
	// Type 51 is read/status sync and must never reach the context.
	save("k5", "51", "<sync/>", "", base)

	got, err := st.RecentContext(ctx, "room@chatroom", 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"你好", "[图片]", "[语音 2.4 秒] 早", "[视频]"}
	if len(got) != len(want) {
		t.Fatalf("context = %#v, want %d rows", got, len(want))
	}
	for index, text := range want {
		if got[index].Text != text {
			t.Fatalf("context[%d] = %q, want %q (full %#v)", index, got[index].Text, text, got)
		}
	}
}

func TestRecentContextTextRowFallsBackToBody(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	// A legacy text row has an empty ai_text column and must still be visible.
	if _, _, err := st.SaveMessage(ctx, domain.Message{
		CoreKey: "legacy-text", ConversationID: "wxid_user", ChatType: domain.ChatPrivate,
		SenderID: "wxid_user", MessageType: "text", Direction: domain.DirectionInbound,
		Body: "老消息正文",
	}); err != nil {
		t.Fatal(err)
	}
	got, err := st.RecentContext(ctx, "wxid_user", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Text != "老消息正文" {
		t.Fatalf("legacy text context = %#v", got)
	}
}

func TestMigrateAddsAITextColumnToOldDatabase(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "old.db")
	raw, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.ExecContext(ctx, `
		CREATE TABLE messages (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			core_key TEXT NOT NULL,
			core_id TEXT NOT NULL DEFAULT '',
			core_new_id TEXT NOT NULL DEFAULT '',
			conversation_id TEXT NOT NULL,
			chat_type TEXT NOT NULL,
			room_id TEXT NOT NULL DEFAULT '',
			sender_id TEXT NOT NULL DEFAULT '',
			sender_name TEXT NOT NULL DEFAULT '',
			direction TEXT NOT NULL,
			message_type TEXT NOT NULL DEFAULT 'text',
			body TEXT NOT NULL DEFAULT '',
			raw_json TEXT NOT NULL DEFAULT '',
			timestamp TEXT NOT NULL,
			mentioned INTEGER NOT NULL DEFAULT 0,
			quoted_bot INTEGER NOT NULL DEFAULT 0,
			quote_target TEXT NOT NULL DEFAULT '',
			send_result TEXT NOT NULL DEFAULT '',
			ignored INTEGER NOT NULL DEFAULT 0,
			ignore_reason TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL
		);
		INSERT INTO messages(core_key, conversation_id, chat_type, sender_id, direction,
			message_type, body, timestamp, created_at)
		VALUES ('old-1', 'wxid_user', 'private', 'wxid_user', 'inbound',
			'text', '旧库正文', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');`); err != nil {
		t.Fatal(err)
	}
	if err := raw.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(path)
	if err != nil {
		t.Fatalf("open old database: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	var found bool
	rows, err := st.DB().QueryContext(ctx, "PRAGMA table_info(messages)")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid, notNull, primary int
		var name, kind string
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			t.Fatal(err)
		}
		if name == "ai_text" {
			found = true
			if value, ok := defaultValue.(string); !ok || value != "''" {
				t.Fatalf("ai_text default = %#v, want empty string default", defaultValue)
			}
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatal("migration did not add messages.ai_text")
	}

	var stored string
	if err := st.DB().QueryRowContext(ctx, "SELECT ai_text FROM messages WHERE core_key='old-1'").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != "" {
		t.Fatalf("backfilled ai_text = %q, want empty", stored)
	}

	got, err := st.RecentContext(ctx, "wxid_user", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Text != "旧库正文" {
		t.Fatalf("old-database context = %#v", got)
	}
}

func TestRoomMemberNamePrecedence(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	room := "room@chatroom"
	if err := st.UpsertContactProfile(ctx, "wxid_remark", "真实昵称1", "我的备注", "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRoomMemberProfile(ctx, room, "wxid_remark", "真实昵称1", "群昵称1"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertContactProfile(ctx, "wxid_alias", "真实昵称2", "", "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRoomMemberProfile(ctx, room, "wxid_alias", "真实昵称2", "群昵称2"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertContactProfile(ctx, "wxid_nick", "真实昵称3", "", "member"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRoomMemberProfile(ctx, room, "wxid_nick", "真实昵称3", ""); err != nil {
		t.Fatal(err)
	}

	cases := map[string]string{
		"wxid_remark": "我的备注",
		"wxid_alias":  "群昵称2",
		"wxid_nick":   "真实昵称3",
	}
	for username, want := range cases {
		name, found, err := st.RoomMemberName(ctx, room, username)
		if err != nil || !found || name != want {
			t.Fatalf("%s name = %q found=%v err=%v, want %q", username, name, found, err, want)
		}
	}
}
