package engine

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relaybot/channel"
	"relaybot/internal/channelstatus"
	"relaybot/internal/config"
	"relaybot/internal/domain"
	"relaybot/internal/store"
)

type testEnv struct {
	engine *Engine
	store  *store.Store
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	eng := New(config.Config{DataDir: t.TempDir()}, st, logger)
	return &testEnv{engine: eng, store: st}
}

func eventMessage(id, body string) channel.Event {
	return channel.Event{
		ID:         id,
		ChannelID:  "wechat:default",
		Type:       channel.EventMessageCreated,
		OccurredAt: time.Now(),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup,
		},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_user", Name: "张三"},
		Message: &channel.Message{
			Ref:      channel.MessageRef{ChannelID: "wechat:default", ID: id},
			Kind:     channel.MessageKindChat,
			Segments: channel.TextSegments(body),
		},
	}
}

func waitForMessage(t *testing.T, st *store.Store, externalID string) domain.Message {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		messages, err := st.SearchMessages(context.Background(), domain.MessageFilter{Limit: 10})
		if err != nil {
			t.Fatal(err)
		}
		for _, item := range messages {
			if item.ExternalID == externalID {
				return item
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("message %q was not persisted", externalID)
	return domain.Message{}
}

func TestEngineSinkStoresEventMessage(t *testing.T) {
	env := newTestEnv(t)
	if err := (engineSink{engine: env.engine, ctx: context.Background()}).Submit(
		context.Background(), eventMessage("99", "普通群消息")); err != nil {
		t.Fatal(err)
	}
	message := waitForMessage(t, env.store, "99")
	if message.Body != "普通群消息" || message.Direction != domain.DirectionInbound {
		t.Fatalf("stored message = %+v", message)
	}
}

func TestSubmitEventScopesExternalChannelIdentity(t *testing.T) {
	env := newTestEnv(t)
	event := eventMessage("evt-scope", "你好")
	event.ChannelID = "qq:bot"
	event.Conversation = channel.Conversation{
		ChannelID: "qq:bot", ID: "room@chatroom", ChatType: channel.ChatGroup,
	}
	event.Sender = channel.Actor{ChannelID: "qq:bot", ID: "wxid_user", Name: "张三"}
	event.Message.Ref = channel.MessageRef{ChannelID: "qq:bot", ID: "evt-scope"}

	if err := env.engine.SubmitEvent(event); err != nil {
		t.Fatal(err)
	}
	message := waitForMessage(t, env.store, "evt-scope")
	if message.SenderID != "qq:bot/wxid_user" || message.RoomID != "qq:bot/room@chatroom" ||
		message.ConversationID != "qq:bot/room@chatroom" {
		t.Fatalf("stored identity = %+v", message)
	}
	if _, found, err := env.store.GetConversation(context.Background(), "room@chatroom"); err != nil || found {
		t.Fatalf("external channel leaked into the legacy conversation key: found=%v err=%v", found, err)
	}
}

func TestAccountStatusUpdatesRegistry(t *testing.T) {
	env := newTestEnv(t)
	statuses := channelstatus.New()
	env.engine.SetChannelStatus(statuses)

	if err := env.engine.SubmitEvent(channel.Event{
		ID:         "evt_status",
		ChannelID:  "wechat:default",
		Type:       channel.EventAccountStatus,
		OccurredAt: time.Now(),
		Account: &channel.AccountStatus{
			Account: channel.Account{ID: "wxid_bot", Name: "机器人"},
			State:   channel.AccountOffline,
			Reason:  "Core 未登录",
		},
	}); err != nil {
		t.Fatal(err)
	}
	status, ok := statuses.Get("wechat:default")
	if !ok || status.State != channel.AccountOffline || status.Reason != "Core 未登录" {
		t.Fatalf("registry status = %#v, ok=%v", status, ok)
	}
}

type promoteBlobStore struct {
	promoted string
}

func (s *promoteBlobStore) Put(context.Context, []byte, channel.BlobMeta) (channel.Blob, error) {
	return channel.Blob{}, errors.New("unused")
}

func (s *promoteBlobStore) Open(context.Context, string) (io.ReadCloser, error) {
	return nil, errors.New("unused")
}

func (s *promoteBlobStore) Promote(_ context.Context, id string) (channel.Blob, error) {
	s.promoted = id
	return channel.Blob{ID: "blob_permanent", Size: 9, MIME: "image/png"}, nil
}

func TestIngestPromotesStagedBlobBeforeSaving(t *testing.T) {
	env := newTestEnv(t)
	blobs := &promoteBlobStore{}
	env.engine.SetBlobStore(blobs)
	incoming := Inbound{
		ChannelID: "wechat:default", ExternalID: "m-media",
		Kind: channel.MessageKindChat, MessageType: "image",
		ChatType: "group", RoomID: "room@chatroom", SenderID: "wxid_a",
		Body: "[图片]", Timestamp: time.Now(),
		Segments: []channel.Segment{
			{Type: channel.SegmentText, Text: "[图片]"},
			{Type: channel.SegmentImage, Media: &channel.Media{
				Source: channel.MediaSourceBlob, BlobID: "blob_staged",
			}},
		},
	}
	if _, _, err := env.engine.ingest(context.Background(), incoming); err != nil {
		t.Fatal(err)
	}
	if blobs.promoted != "blob_staged" {
		t.Fatalf("promoted = %q", blobs.promoted)
	}
	messages, err := env.store.SearchMessages(context.Background(), domain.MessageFilter{Limit: 10})
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %#v, %v", messages, err)
	}
	if !strings.Contains(messages[0].SegmentsJSON, "blob_permanent") {
		t.Fatalf("segments = %s", messages[0].SegmentsJSON)
	}
}
