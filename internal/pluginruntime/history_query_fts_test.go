package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/sdk/channel"
)

type historyPage struct {
	Messages []struct {
		MessageID int64  `json:"messageId"`
		Body      string `json:"body"`
	} `json:"messages"`
	HasMore    *bool `json:"hasMore"`
	NextCursor *struct {
		Timestamp time.Time `json:"timestamp"`
		MessageID int64     `json:"messageId"`
	} `json:"nextCursor"`
}

func historyBaseQuery() map[string]any {
	return map[string]any{
		"channelId":      "wechat:default",
		"conversationId": "wechat:default/group-1",
	}
}

func callHistoryRaw(t *testing.T, runtime *Runtime, plugin *fakePlugin, query map[string]any) ([]byte, error) {
	t.Helper()
	payload, err := json.Marshal(query)
	if err != nil {
		t.Fatal(err)
	}
	return runtime.Call(context.Background(), plugin, "history.query", payload)
}

func decodeHistoryPage(t *testing.T, raw []byte) historyPage {
	t.Helper()
	var page historyPage
	if err := json.Unmarshal(raw, &page); err != nil {
		t.Fatalf("decode history page: %v", err)
	}
	return page
}

func mustHistoryPage(t *testing.T, runtime *Runtime, plugin *fakePlugin, query map[string]any) historyPage {
	t.Helper()
	raw, err := callHistoryRaw(t, runtime, plugin, query)
	if err != nil {
		t.Fatalf("history.query: %v", err)
	}
	return decodeHistoryPage(t, raw)
}

func seedHistory(t *testing.T, runtime *Runtime, count int, base time.Time) []int64 {
	t.Helper()
	ids := make([]int64, 0, count)
	for index := 0; index < count; index++ {
		id, inserted, err := runtime.store.SaveMessage(context.Background(), domain.Message{
			ChannelID: "wechat:default", ExternalID: fmt.Sprintf("page-%d", index),
			ConversationID: "wechat:default/group-1", ChatType: domain.ChatGroup,
			RoomID: "wechat:default/group-1", SenderID: "wechat:default/wxid_alice",
			SenderName: "Alice", Direction: domain.DirectionInbound, MessageType: "text",
			Body: fmt.Sprintf("第%d条", index), Timestamp: base.Add(time.Duration(index) * time.Second),
		})
		if err != nil || !inserted {
			t.Fatalf("seed %d: inserted=%v err=%v", index, inserted, err)
		}
		ids = append(ids, id)
	}
	return ids
}

func pageIDs(page historyPage) []int64 {
	ids := make([]int64, 0, len(page.Messages))
	for _, message := range page.Messages {
		ids = append(ids, message.MessageID)
	}
	return ids
}

func equalInt64s(left, right []int64) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}

func TestHistoryQueryKeysetPagination(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	base := time.Date(2026, 12, 9, 9, 0, 0, 0, time.UTC)
	ids := seedHistory(t, runtime, 5, base)

	readPages := func(order string) []int64 {
		var got []int64
		var cursor map[string]any
		for page := 0; page < 6; page++ {
			query := historyBaseQuery()
			query["order"] = order
			query["limit"] = 2
			if cursor != nil {
				query["cursor"] = cursor
			}
			result := mustHistoryPage(t, runtime, plugin, query)
			got = append(got, pageIDs(result)...)
			if result.HasMore == nil || !*result.HasMore {
				if result.NextCursor != nil {
					t.Fatalf("%s last page returned nextCursor", order)
				}
				break
			}
			if result.NextCursor == nil {
				t.Fatalf("%s page with hasMore=true has no nextCursor", order)
			}
			cursor = map[string]any{
				"timestamp": result.NextCursor.Timestamp,
				"messageId": result.NextCursor.MessageID,
			}
		}
		return got
	}

	desc := readPages("desc")
	wantDesc := []int64{ids[4], ids[3], ids[2], ids[1], ids[0]}
	if !equalInt64s(desc, wantDesc) {
		t.Fatalf("desc pages = %v, want %v", desc, wantDesc)
	}
	asc := readPages("asc")
	if !equalInt64s(asc, ids) {
		t.Fatalf("asc pages = %v, want %v", asc, ids)
	}
}

// bulkSeed inserts rows without SaveMessage's per-row transaction so the
// 2000-row limit test stays cheap. The FTS triggers run for every row.
func bulkSeed(t *testing.T, runtime *Runtime, count int) {
	t.Helper()
	tx, err := runtime.store.DB().Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback() }()
	statement, err := tx.Prepare(`
		INSERT INTO messages(channel_id, external_id, conversation_id, chat_type,
			direction, kind, message_type, body, sender_id, timestamp, created_at)
		VALUES (?, ?, ?, 'group', 'inbound', 'chat', 'text', ?, 'wechat:default/wxid_alice', ?, ?)`)
	if err != nil {
		t.Fatal(err)
	}
	defer statement.Close()
	base := time.Now().Add(-time.Duration(count) * time.Second).UTC()
	for index := 0; index < count; index++ {
		stamp := base.Add(time.Duration(index) * time.Second).Format(time.RFC3339Nano)
		if _, err := statement.Exec("wechat:default", fmt.Sprintf("bulk-%d", index),
			"wechat:default/group-1", fmt.Sprintf("bulk body %d", index), stamp, stamp); err != nil {
			t.Fatalf("bulk insert %d: %v", index, err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestHistoryQueryLimitDefaultAndCap(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	const total = 2005
	bulkSeed(t, runtime, total)

	first := mustHistoryPage(t, runtime, plugin, historyBaseQuery())
	if len(first.Messages) != 100 {
		t.Fatalf("default limit returned %d messages, want 100", len(first.Messages))
	}
	if first.HasMore == nil || !*first.HasMore || first.NextCursor == nil {
		t.Fatalf("default page hasMore=%v nextCursor=%v", first.HasMore, first.NextCursor)
	}

	query := historyBaseQuery()
	query["limit"] = 5000
	capped := mustHistoryPage(t, runtime, plugin, query)
	if len(capped.Messages) != 2000 {
		t.Fatalf("capped page returned %d messages, want 2000", len(capped.Messages))
	}
	if capped.HasMore == nil || !*capped.HasMore || capped.NextCursor == nil {
		t.Fatalf("page at the 2000 cap must advertise more rows: hasMore=%v nextCursor=%v",
			capped.HasMore, capped.NextCursor)
	}

	query["cursor"] = map[string]any{
		"timestamp": capped.NextCursor.Timestamp,
		"messageId": capped.NextCursor.MessageID,
	}
	rest := mustHistoryPage(t, runtime, plugin, query)
	if len(rest.Messages) != total-2000 {
		t.Fatalf("remainder = %d messages, want %d", len(rest.Messages), total-2000)
	}
	if rest.HasMore == nil || *rest.HasMore || rest.NextCursor != nil {
		t.Fatalf("last page hasMore=%v nextCursor=%v", rest.HasMore, rest.NextCursor)
	}
	seen := make(map[int64]bool, total)
	for _, id := range append(pageIDs(capped), pageIDs(rest)...) {
		if seen[id] {
			t.Fatalf("message %d returned twice across pages", id)
		}
		seen[id] = true
	}
	if len(seen) != total {
		t.Fatalf("pages covered %d rows, want %d", len(seen), total)
	}
}

func TestHistoryQueryPageByteBudget(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	big := strings.Repeat("a", 2*1024*1024)
	segments := fmt.Sprintf(`[{"type":"text","text":%q}]`, big)
	base := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var ids []int64
	for index := 0; index < 3; index++ {
		id, _, err := runtime.store.SaveMessage(context.Background(), domain.Message{
			ChannelID: "wechat:default", ExternalID: fmt.Sprintf("big-%d", index),
			ConversationID: "wechat:default/group-1", ChatType: domain.ChatGroup,
			RoomID: "wechat:default/group-1", SenderID: "wechat:default/wxid_alice",
			Direction: domain.DirectionInbound, MessageType: "text",
			Body: fmt.Sprintf("big %d", index), SegmentsJSON: segments,
			Timestamp: base.Add(time.Duration(index) * time.Second),
		})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	query := historyBaseQuery()
	query["limit"] = 10
	page := mustHistoryPage(t, runtime, plugin, query)
	if len(page.Messages) != 1 {
		t.Fatalf("byte budget page = %d messages, want 1", len(page.Messages))
	}
	if page.Messages[0].MessageID != ids[2] {
		t.Fatalf("first page message = %d, want newest %d", page.Messages[0].MessageID, ids[2])
	}
	if page.HasMore == nil || !*page.HasMore || page.NextCursor == nil {
		t.Fatalf("truncated page hasMore=%v nextCursor=%v", page.HasMore, page.NextCursor)
	}
	if page.NextCursor.MessageID != ids[2] {
		t.Fatalf("nextCursor = %d, want %d", page.NextCursor.MessageID, ids[2])
	}
	query["cursor"] = map[string]any{
		"timestamp": page.NextCursor.Timestamp,
		"messageId": page.NextCursor.MessageID,
	}
	second := mustHistoryPage(t, runtime, plugin, query)
	if len(second.Messages) != 1 || second.Messages[0].MessageID != ids[1] {
		t.Fatalf("second budget page = %v, want one row %d", pageIDs(second), ids[1])
	}
}

func TestHistoryQueryCursorValidation(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	base := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	seedHistory(t, runtime, 2, base)

	cases := []struct {
		name   string
		cursor any
		wantOK bool
	}{
		{"timestamp only", map[string]any{"timestamp": base}, false},
		{"messageId only", map[string]any{"messageId": 1}, false},
		{"both", map[string]any{"timestamp": base, "messageId": 1}, true},
		{"empty object", map[string]any{}, true},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			query := historyBaseQuery()
			query["cursor"] = testCase.cursor
			_, err := callHistoryRaw(t, runtime, plugin, query)
			if testCase.wantOK && err != nil {
				t.Fatalf("cursor %v: %v", testCase.cursor, err)
			}
			if !testCase.wantOK && !errors.Is(err, channel.ErrInvalid) {
				t.Fatalf("cursor %v error = %v, want invalid", testCase.cursor, err)
			}
		})
	}
}

func TestHistoryQueryValidationAndSenderPrefix(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	seedHistory(t, runtime, 1, base)

	long := strings.Repeat("长", 129)
	query := historyBaseQuery()
	query["query"] = long
	if _, err := callHistoryRaw(t, runtime, plugin, query); !errors.Is(err, channel.ErrInvalid) {
		t.Fatalf("129-rune query error = %v, want invalid", err)
	}
	query["query"] = strings.Repeat("长", 128)
	if _, err := callHistoryRaw(t, runtime, plugin, query); err != nil {
		t.Fatalf("128-rune query: %v", err)
	}

	tooManyTypes := make([]string, 33)
	for index := range tooManyTypes {
		tooManyTypes[index] = fmt.Sprintf("type-%d", index)
	}
	query = historyBaseQuery()
	query["types"] = tooManyTypes
	if _, err := callHistoryRaw(t, runtime, plugin, query); !errors.Is(err, channel.ErrInvalid) {
		t.Fatalf("33 types error = %v, want invalid", err)
	}
	repeatedTypes := make([]string, 40)
	for index := range repeatedTypes {
		repeatedTypes[index] = "text"
	}
	query["types"] = repeatedTypes
	if _, err := callHistoryRaw(t, runtime, plugin, query); err != nil {
		t.Fatalf("duplicate types should collapse before the cap: %v", err)
	}

	tooManySenders := make([]string, 65)
	for index := range tooManySenders {
		tooManySenders[index] = fmt.Sprintf("wxid_%d", index)
	}
	query = historyBaseQuery()
	query["senderIds"] = tooManySenders
	if _, err := callHistoryRaw(t, runtime, plugin, query); !errors.Is(err, channel.ErrInvalid) {
		t.Fatalf("65 senderIds error = %v, want invalid", err)
	}

	query = historyBaseQuery()
	query["senderIds"] = []string{"wxid_alice"}
	page := mustHistoryPage(t, runtime, plugin, query)
	if len(page.Messages) != 1 {
		t.Fatalf("bare sender id matched %d messages, want 1", len(page.Messages))
	}
	query["senderIds"] = []string{"wechat:default/wxid_alice"}
	if page := mustHistoryPage(t, runtime, plugin, query); len(page.Messages) != 1 {
		t.Fatalf("stored sender id matched %d messages, want 1", len(page.Messages))
	}
	query["senderIds"] = []string{"Alice"}
	if page := mustHistoryPage(t, runtime, plugin, query); len(page.Messages) != 0 {
		t.Fatalf("senderIds must not match a display name: %d messages", len(page.Messages))
	}
}

func TestHistoryQueryTrimsQueryText(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	base := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)
	if _, _, err := runtime.store.SaveMessage(context.Background(), domain.Message{
		ChannelID: "wechat:default", ExternalID: "trim-query",
		ConversationID: "wechat:default/group-1", ChatType: domain.ChatGroup,
		RoomID: "wechat:default/group-1", SenderID: "wechat:default/wxid_alice",
		Direction: domain.DirectionInbound, MessageType: "text",
		Body: "hello world", Timestamp: base,
	}); err != nil {
		t.Fatal(err)
	}
	query := historyBaseQuery()
	query["query"] = "  hello  "
	page := mustHistoryPage(t, runtime, plugin, query)
	if len(page.Messages) != 1 {
		t.Fatalf("trimmed query matched %d messages, want 1", len(page.Messages))
	}
}

// The direct messageId lookup keeps its old shape: new parameters are ignored
// and no paging fields are returned.
func TestHistoryQueryMessageIDModeUnchanged(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	base := time.Date(2026, 12, 9, 14, 0, 0, 0, time.UTC)
	ids := seedHistory(t, runtime, 1, base)

	types := make([]string, 40)
	for index := range types {
		types[index] = fmt.Sprintf("type-%d", index)
	}
	payload, err := json.Marshal(map[string]any{
		"channelId":       "wechat:default",
		"conversationId":  "wechat:default/group-1",
		"messageId":       ids[0],
		"query":           strings.Repeat("x", 200),
		"types":           types,
		"cursor":          map[string]any{"timestamp": base},
		"excludeSystem":   true,
		"excludeRecalled": true,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := runtime.Call(context.Background(), plugin, "history.query", payload)
	if err != nil {
		t.Fatalf("messageId mode must ignore new filters: %v", err)
	}
	page := decodeHistoryPage(t, raw)
	if len(page.Messages) != 1 || page.Messages[0].MessageID != ids[0] {
		t.Fatalf("messageId mode messages = %v", pageIDs(page))
	}
	if page.HasMore != nil || page.NextCursor != nil {
		t.Fatalf("messageId mode returned paging fields: hasMore=%v nextCursor=%v",
			page.HasMore, page.NextCursor)
	}
}
