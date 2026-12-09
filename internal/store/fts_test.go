package store

import (
	"context"
	"fmt"
	"path/filepath"
	"sort"
	"strconv"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
)

func saveTestMessage(t *testing.T, st *Store, key, body, aiText string, at time.Time) int64 {
	t.Helper()
	id, _, err := st.SaveMessage(context.Background(), domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     key,
		ConversationID: "wechat:default/group-1",
		ChatType:       domain.ChatGroup,
		RoomID:         "wechat:default/group-1",
		SenderID:       "wechat:default/wxid_alice",
		SenderName:     "Alice",
		Direction:      domain.DirectionInbound,
		MessageType:    "text",
		Body:           body,
		AIText:         aiText,
		Timestamp:      at,
	})
	if err != nil {
		t.Fatalf("save %s: %v", key, err)
	}
	return id
}

func messageIDs(messages []domain.Message) []int64 {
	ids := make([]int64, 0, len(messages))
	for _, message := range messages {
		ids = append(ids, message.ID)
	}
	return ids
}

func equalIDs(left, right []int64) bool {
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

// The trigram tokenizer is compiled into modernc.org/sqlite; this test has no
// build tag so the ubuntu, windows and macos CI jobs all prove FTS5 works.
func TestTrigramFTSAvailable(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	if !st.ftsReadyNow() {
		t.Fatal("an empty database should be FTS-ready")
	}
	id := saveTestMessage(t, st, "fts-probe", "今天我们讨论周会纪要和排期", "", time.Now())
	var matched int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH ?`, `"周会纪要"`).Scan(&matched); err != nil {
		t.Fatalf("trigram MATCH: %v", err)
	}
	if matched != 1 {
		t.Fatalf("MATCH count = %d, want 1", matched)
	}
	messages, err := st.SearchMessages(ctx, domain.MessageFilter{Query: "周会纪要"})
	if err != nil {
		t.Fatal(err)
	}
	if !equalIDs(messageIDs(messages), []int64{id}) {
		t.Fatalf("search ids = %v, want [%d]", messageIDs(messages), id)
	}
}

func TestKeysetPaginationWithEqualTimestamps(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	at := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	var inserted []int64
	for index := 0; index < 7; index++ {
		inserted = append(inserted, saveTestMessage(t, st, fmt.Sprintf("same-ts-%d", index),
			fmt.Sprintf("同一时间戳 %d", index), "", at))
	}

	readAll := func(ascending bool) []int64 {
		var got []int64
		var cursor *domain.MessageCursor
		for page := 0; page < 10; page++ {
			filter := domain.MessageFilter{Limit: 2, Cursor: cursor}
			var messages []domain.Message
			var err error
			if ascending {
				messages, err = st.ListMessagesAscending(ctx, filter)
			} else {
				messages, err = st.SearchMessages(ctx, filter)
			}
			if err != nil {
				t.Fatal(err)
			}
			got = append(got, messageIDs(messages)...)
			if len(messages) < 2 {
				break
			}
			last := messages[len(messages)-1]
			cursor = &domain.MessageCursor{Timestamp: last.Timestamp, ID: last.ID}
		}
		return got
	}

	desc := readAll(false)
	wantDesc := append([]int64(nil), inserted...)
	sort.Slice(wantDesc, func(i, j int) bool { return wantDesc[i] > wantDesc[j] })
	if !equalIDs(desc, wantDesc) {
		t.Fatalf("desc pages = %v, want %v", desc, wantDesc)
	}
	asc := readAll(true)
	if !equalIDs(asc, inserted) {
		t.Fatalf("asc pages = %v, want %v", asc, inserted)
	}
}

func TestMessageFilterArraysAndExclusions(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	base := time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC)
	save := func(key, messageType, sender string, recalled bool, offset time.Duration) int64 {
		t.Helper()
		id, _, err := st.SaveMessage(ctx, domain.Message{
			ChannelID: "wechat:default", ExternalID: key,
			ConversationID: "wechat:default/group-1", ChatType: domain.ChatGroup,
			RoomID: "wechat:default/group-1", SenderID: sender, SenderName: sender,
			Direction: domain.DirectionInbound, MessageType: messageType,
			Body: key, Recalled: recalled, RecalledAt: base, Timestamp: base.Add(offset),
		})
		if err != nil {
			t.Fatalf("save %s: %v", key, err)
		}
		return id
	}
	textAlice := save("text-alice", "text", "wechat:default/wxid_alice", false, 0)
	imageBob := save("image-bob", "image", "wechat:default/wxid_bob", false, time.Second)
	systemAlice := save("system-alice", "system", "wechat:default/wxid_alice", false, 2*time.Second)
	recalledBob := save("recalled-bob", "text", "wechat:default/wxid_bob", true, 3*time.Second)

	cases := []struct {
		name   string
		filter domain.MessageFilter
		want   []int64
	}{
		{"types OR", domain.MessageFilter{Types: []string{"text", "image"}},
			[]int64{recalledBob, imageBob, textAlice}},
		{"sender OR", domain.MessageFilter{SenderIDs: []string{"wechat:default/wxid_bob"}},
			[]int64{recalledBob, imageBob}},
		{"exclude recalled", domain.MessageFilter{ExcludeRecalled: true},
			[]int64{systemAlice, imageBob, textAlice}},
		{"exclude system", domain.MessageFilter{ExcludeSystem: true},
			[]int64{recalledBob, imageBob, textAlice}},
		{"combined", domain.MessageFilter{
			Types: []string{"text"}, SenderIDs: []string{"wechat:default/wxid_bob"},
			ExcludeRecalled: true, ExcludeSystem: true,
		}, nil},
		{"types and exclusion", domain.MessageFilter{
			Types: []string{"text", "image"}, ExcludeRecalled: true, ExcludeSystem: true,
		}, []int64{imageBob, textAlice}},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			messages, err := st.SearchMessages(ctx, testCase.filter)
			if err != nil {
				t.Fatal(err)
			}
			if !equalIDs(messageIDs(messages), testCase.want) {
				t.Fatalf("ids = %v, want %v", messageIDs(messages), testCase.want)
			}
			count, err := st.CountMessages(ctx, testCase.filter)
			if err != nil {
				t.Fatal(err)
			}
			if count != len(testCase.want) {
				t.Fatalf("count = %d, want %d", count, len(testCase.want))
			}
		})
	}
}

func TestQuerySemanticsAndLiteralCharacters(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	base := time.Date(2026, 12, 9, 12, 0, 0, 0, time.UTC)
	first := saveTestMessage(t, st, "q1", "今天我们讨论周会纪要和排期", "", base)
	raw := `<msg><img aeskey="secret"/></msg>`
	id, _, err := st.SaveMessage(ctx, domain.Message{
		ChannelID: "wechat:default", ExternalID: "q2",
		ConversationID: "wechat:default/group-1", ChatType: domain.ChatGroup,
		RoomID: "wechat:default/group-1", SenderID: "wechat:default/wxid_bob",
		Direction: domain.DirectionInbound, MessageType: "image",
		Body: raw, AIText: "周会纪要可读摘要", Timestamp: base.Add(time.Second),
	})
	if err != nil {
		t.Fatal(err)
	}
	third := saveTestMessage(t, st, "q3", `Weekly Report 100% done_now "quoted" C:\work\a_b`, "", base.Add(2*time.Second))

	cases := []struct {
		name  string
		query string
		want  []int64
	}{
		{"chinese trigram substring", "会纪要", []int64{id, first}},
		{"chinese two runes LIKE", "周会", []int64{id, first}},
		{"ai_text two runes LIKE", "摘要", []int64{id}},
		{"ascii case insensitive", "weekly", []int64{third}},
		{"ascii upper case", "WEEKLY REPORT", []int64{third}},
		{"percent is literal", "100% done", []int64{third}},
		{"underscore is literal", "a_b", []int64{third}},
		{"backslash is literal", `C:\work`, []int64{third}},
		{"double quote is literal", `"quoted"`, []int64{third}},
		{"single percent rune LIKE", "%", []int64{third}},
		{"single underscore rune LIKE", "_", []int64{third}},
		{"single backslash rune LIKE", `\`, []int64{third}},
		{"inner space phrase", "Report 100%", []int64{third}},
		{"no match", "不存在的词组", nil},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			messages, err := st.SearchMessages(ctx, domain.MessageFilter{Query: testCase.query})
			if err != nil {
				t.Fatalf("search %q: %v", testCase.query, err)
			}
			if !equalIDs(messageIDs(messages), testCase.want) {
				t.Fatalf("query %q ids = %v, want %v", testCase.query, messageIDs(messages), testCase.want)
			}
			count, err := st.CountMessages(ctx, domain.MessageFilter{Query: testCase.query})
			if err != nil {
				t.Fatal(err)
			}
			if count != len(testCase.want) {
				t.Fatalf("query %q count = %d, want %d", testCase.query, count, len(testCase.want))
			}
		})
	}
}

// prepareBackfillDatabase creates a database with history whose FTS state and
// index look like a first start after upgrade: no settings rows and an empty
// trigram index.
func prepareBackfillDatabase(t *testing.T, rows int) (string, []int64) {
	t.Helper()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "relaybot.db")
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 9, 13, 0, 0, 0, time.UTC)
	ids := make([]int64, 0, rows)
	for index := 0; index < rows; index++ {
		ids = append(ids, saveTestMessage(t, st, fmt.Sprintf("backfill-%d", index),
			fmt.Sprintf("历史消息 周会纪要 第%d条", index), "", base.Add(time.Duration(index)*time.Second)))
	}
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO messages_fts(messages_fts) VALUES('delete-all')`); err != nil {
		t.Fatalf("clear fts: %v", err)
	}
	if _, err := st.DB().ExecContext(ctx, `DELETE FROM settings WHERE key IN (?, ?)`, ftsStateKey, ftsLastIDKey); err != nil {
		t.Fatalf("clear fts state: %v", err)
	}
	if err := st.Close(); err != nil {
		t.Fatal(err)
	}
	return path, ids
}

func TestFTSBackfillResumesAndFallsBackToLike(t *testing.T) {
	ctx := context.Background()
	path, ids := prepareBackfillDatabase(t, 5)

	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if st.ftsReadyNow() {
		t.Fatal("history without fts state must not be ready before backfill")
	}
	var state string
	if err := st.DB().QueryRowContext(ctx, `SELECT value FROM settings WHERE key=?`, ftsStateKey).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != ftsStateRun {
		t.Fatalf("fts state = %q, want %q", state, ftsStateRun)
	}

	// Before the backfill, query still returns correct rows through LIKE.
	before, err := st.SearchMessages(ctx, domain.MessageFilter{Query: "周会纪要"})
	if err != nil {
		t.Fatal(err)
	}
	if !equalIDs(messageIDs(before), reverseInt64(ids)) {
		t.Fatalf("LIKE fallback ids = %v, want %v", messageIDs(before), reverseInt64(ids))
	}

	// Simulate a crash after the first two rows were committed: they are
	// indexed and last_id points at the second.
	cut := ids[1]
	if _, err := st.DB().ExecContext(ctx, `
		INSERT INTO messages_fts(rowid, body, ai_text)
		SELECT id, body, ai_text FROM messages WHERE id <= ?`, cut); err != nil {
		t.Fatalf("index first chunk: %v", err)
	}
	if err := st.SetSetting(ctx, ftsLastIDKey, strconv.FormatInt(cut, 10)); err != nil {
		t.Fatal(err)
	}
	// A redelivery can update ai_text on a row the backfill has not reached.
	// The update trigger sees an unindexed rowid; this must stay harmless.
	lastID := ids[len(ids)-1]
	if _, err := st.DB().ExecContext(ctx,
		`UPDATE messages SET ai_text=? WHERE id=?`, "补写内容", lastID); err != nil {
		t.Fatalf("update unindexed ai_text: %v", err)
	}
	if err := st.runFTSBackfill(ctx); err != nil {
		t.Fatalf("resume backfill: %v", err)
	}
	if !st.ftsReadyNow() {
		t.Fatal("backfill did not mark FTS ready")
	}

	// Every historical row is in the index, and FTS5's own consistency check
	// agrees with the content table.
	var indexed int
	if err := st.DB().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM messages_fts WHERE messages_fts MATCH ?`, `"周会纪要"`).Scan(&indexed); err != nil {
		t.Fatal(err)
	}
	if indexed != len(ids) {
		t.Fatalf("indexed rows = %d, want %d", indexed, len(ids))
	}
	if _, err := st.DB().ExecContext(ctx, `INSERT INTO messages_fts(messages_fts) VALUES('integrity-check')`); err != nil {
		t.Fatalf("fts integrity check: %v", err)
	}
	if got := messageIDs(mustSearch(t, st, "补写内容")); !equalIDs(got, []int64{lastID}) {
		t.Fatalf("ai_text updated during backfill = %v, want [%d]", got, lastID)
	}

	ftsIDs := messageIDs(mustSearch(t, st, "周会纪要"))
	st.ftsReady.Store(false)
	likeIDs := messageIDs(mustSearch(t, st, "周会纪要"))
	st.ftsReady.Store(true)
	if !equalIDs(ftsIDs, likeIDs) {
		t.Fatalf("FTS ids %v differ from LIKE ids %v", ftsIDs, likeIDs)
	}
}

func TestFTSBackfillHonoursCancelledContext(t *testing.T) {
	path, _ := prepareBackfillDatabase(t, 3)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := st.runFTSBackfill(ctx); err == nil {
		t.Fatal("cancelled backfill must stop with an error")
	}
	if st.ftsReadyNow() {
		t.Fatal("cancelled backfill must not mark FTS ready")
	}
	var state string
	if err := st.DB().QueryRowContext(context.Background(),
		`SELECT value FROM settings WHERE key=?`, ftsStateKey).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != ftsStateRun {
		t.Fatalf("state after cancellation = %q, want %q", state, ftsStateRun)
	}
	// A later start resumes and finishes.
	if err := st.runFTSBackfill(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !st.ftsReadyNow() {
		t.Fatal("resumed backfill should finish")
	}
}

func TestStartFTSBackfillRunsInBackground(t *testing.T) {
	path, ids := prepareBackfillDatabase(t, 3)
	st, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	st.StartFTSBackfill(context.Background())
	deadline := time.Now().Add(10 * time.Second)
	for !st.ftsReadyNow() {
		if time.Now().After(deadline) {
			t.Fatal("background backfill did not finish")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if got, want := messageIDs(mustSearch(t, st, "周会纪要")), reverseInt64(ids); !equalIDs(got, want) {
		t.Fatalf("background backfill ids = %v, want %v", got, want)
	}
}

func TestBackfillNotNeededWhenDatabaseIsEmpty(t *testing.T) {
	st := testStore(t)
	if !st.ftsReadyNow() {
		t.Fatal("empty database should be ready without a backfill")
	}
	var state string
	if err := st.DB().QueryRowContext(context.Background(),
		`SELECT value FROM settings WHERE key=?`, ftsStateKey).Scan(&state); err != nil {
		t.Fatal(err)
	}
	if state != ftsStateDone {
		t.Fatalf("state = %q, want done", state)
	}
}

func mustSearch(t *testing.T, st *Store, query string) []domain.Message {
	t.Helper()
	messages, err := st.SearchMessages(context.Background(), domain.MessageFilter{Query: query})
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

func reverseInt64(values []int64) []int64 {
	reversed := make([]int64, len(values))
	for index := range values {
		reversed[index] = values[len(values)-1-index]
	}
	return reversed
}
