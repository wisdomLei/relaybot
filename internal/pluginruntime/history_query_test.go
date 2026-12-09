package pluginruntime

import (
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

type historyQueryResult struct {
	Messages []struct {
		MessageID  int64  `json:"messageId"`
		ExternalID string `json:"externalId"`
		Body       string `json:"body"`
	} `json:"messages"`
}

func newHistoryReader(t *testing.T) (*Runtime, *fakePlugin) {
	t.Helper()
	runtime, _, _ := newTestRuntime(t)
	plugin := &fakePlugin{id: "reader", manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: "reader",
	}}
	runtime.PluginRegistered(plugin)
	ctx := context.Background()
	if err := runtime.store.SyncPluginCapabilities(ctx, "reader", []string{"history.query"}); err != nil {
		t.Fatalf("sync capabilities: %v", err)
	}
	if err := runtime.store.SetPluginCapability(ctx, "reader", "history.query", true); err != nil {
		t.Fatalf("grant history.query: %v", err)
	}
	return runtime, plugin
}

func callHistory(t *testing.T, runtime *Runtime, plugin *fakePlugin, query map[string]any) historyQueryResult {
	t.Helper()
	payload, err := json.Marshal(query)
	if err != nil {
		t.Fatal(err)
	}
	result, err := runtime.Call(context.Background(), plugin, "history.query", payload)
	if err != nil {
		t.Fatalf("history.query: %v", err)
	}
	var decoded historyQueryResult
	if err := json.Unmarshal(result, &decoded); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	return decoded
}

// history.query must carry the platform message id separately from the host
// row id, in both list directions and in the single-message lookup.
func TestHistoryQueryReportsExternalID(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	ctx := context.Background()
	base := time.Now().Add(-time.Hour)
	firstID, inserted, err := runtime.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "900001",
		ConversationID: "wechat:default/group-1",
		Body:           "first",
		Timestamp:      base,
	})
	if err != nil || !inserted {
		t.Fatalf("save first: inserted=%v err=%v", inserted, err)
	}
	secondID, inserted, err := runtime.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "900002",
		ConversationID: "wechat:default/group-1",
		Body:           "second",
		Timestamp:      base.Add(time.Minute),
	})
	if err != nil || !inserted {
		t.Fatalf("save second: inserted=%v err=%v", inserted, err)
	}

	asc := callHistory(t, runtime, plugin, map[string]any{
		"channelId":      "wechat:default",
		"conversationId": "wechat:default/group-1",
		"order":          "asc",
	})
	if len(asc.Messages) != 2 {
		t.Fatalf("asc messages = %+v, want 2", asc.Messages)
	}
	if asc.Messages[0].ExternalID != "900001" || asc.Messages[1].ExternalID != "900002" {
		t.Fatalf("asc externalIds = %q, %q", asc.Messages[0].ExternalID, asc.Messages[1].ExternalID)
	}
	if asc.Messages[0].MessageID != firstID || asc.Messages[1].MessageID != secondID {
		t.Fatalf("asc messageIds = %d, %d, want host rows %d, %d",
			asc.Messages[0].MessageID, asc.Messages[1].MessageID, firstID, secondID)
	}
	for _, item := range asc.Messages {
		if strconv.FormatInt(item.MessageID, 10) == item.ExternalID {
			t.Fatalf("messageId %d and externalId %q must be distinct", item.MessageID, item.ExternalID)
		}
	}

	desc := callHistory(t, runtime, plugin, map[string]any{
		"channelId":      "wechat:default",
		"conversationId": "wechat:default/group-1",
		"order":          "desc",
	})
	if len(desc.Messages) != 2 {
		t.Fatalf("desc messages = %+v, want 2", desc.Messages)
	}
	if desc.Messages[0].ExternalID != "900002" || desc.Messages[1].ExternalID != "900001" {
		t.Fatalf("desc externalIds = %q, %q", desc.Messages[0].ExternalID, desc.Messages[1].ExternalID)
	}

	single := callHistory(t, runtime, plugin, map[string]any{
		"channelId":      "wechat:default",
		"conversationId": "wechat:default/group-1",
		"messageId":      firstID,
	})
	if len(single.Messages) != 1 || single.Messages[0].ExternalID != "900001" {
		t.Fatalf("single messages = %+v", single.Messages)
	}
	if single.Messages[0].MessageID != firstID {
		t.Fatalf("single messageId = %d, want %d", single.Messages[0].MessageID, firstID)
	}
}

// A stored row without a platform identity omits the field instead of sending
// an empty string.
func TestHistoryQueryOmitsEmptyExternalID(t *testing.T) {
	runtime, plugin := newHistoryReader(t)
	ctx := context.Background()
	now := time.Now().UTC().Format(time.RFC3339Nano)
	result, err := runtime.store.DB().ExecContext(ctx, `
		INSERT INTO messages(channel_id, external_id, conversation_id, chat_type, direction, body, timestamp, created_at)
		VALUES (?, '', ?, 'private', 'inbound', ?, ?, ?)`,
		"wechat:default", "wechat:default/group-1", "no platform id", now, now)
	if err != nil {
		t.Fatalf("insert row without external id: %v", err)
	}
	messageID, err := result.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(map[string]any{
		"channelId":      "wechat:default",
		"conversationId": "wechat:default/group-1",
		"messageId":      messageID,
	})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := runtime.Call(ctx, plugin, "history.query", payload)
	if err != nil {
		t.Fatalf("history.query: %v", err)
	}
	if strings.Contains(string(raw), `"externalId"`) {
		t.Fatalf("row without platform id must omit externalId: %s", raw)
	}
	var decoded historyQueryResult
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("decode history: %v", err)
	}
	if len(decoded.Messages) != 1 || decoded.Messages[0].MessageID != messageID {
		t.Fatalf("messages = %+v, want row %d", decoded.Messages, messageID)
	}
}
