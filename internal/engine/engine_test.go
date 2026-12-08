package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/blobstore"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/store"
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
	if _, _, err := env.engine.ingest(context.Background(), &incoming); err != nil {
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

// TestIngestPromotesQuotedBlobToPermanent covers the quote-media contract: a
// staged blob referenced only by the quoted message's segments is promoted
// alongside the message's own segments before the row is saved, so the
// QuoteJSON blob id survives the staging TTL.
func TestIngestPromotesQuotedBlobToPermanent(t *testing.T) {
	env := newTestEnv(t)
	blobs, err := blobstore.New(filepath.Join(t.TempDir(), "media"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	env.engine.SetBlobStore(blobs)
	ctx := context.Background()
	staged, err := blobs.Put(ctx, []byte("quote-image"), channel.BlobMeta{
		MIME: "application/octet-stream",
		TTL:  time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if staged.ExpiresAt.IsZero() {
		t.Fatal("staged blob is already permanent")
	}
	incoming := Inbound{
		ChannelID: "wechat:default", ExternalID: "m-quote-media",
		Kind: channel.MessageKindChat, MessageType: "text",
		ChatType: "group", RoomID: "room@chatroom", SenderID: "wxid_a",
		Body: "看这张图", Timestamp: time.Now(),
		Segments: channel.TextSegments("看这张图"),
		Quote: &channel.Quote{
			Ref: channel.MessageRef{ChannelID: "wechat:default", ID: "ext-quoted"},
			Segments: []channel.Segment{{
				Type: channel.SegmentImage,
				Media: &channel.Media{
					Source:   channel.MediaSourceBlob,
					BlobID:   staged.ID,
					Encoding: channel.EncodingSilk,
				},
			}},
		},
	}
	if _, _, err := env.engine.ingest(ctx, &incoming); err != nil {
		t.Fatal(err)
	}
	messages, err := env.store.SearchMessages(ctx, domain.MessageFilter{Limit: 10})
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %#v, %v", messages, err)
	}
	if messages[0].QuoteJSON == "" {
		t.Fatal("QuoteJSON is empty")
	}
	var quote channel.Quote
	if err := json.Unmarshal([]byte(messages[0].QuoteJSON), &quote); err != nil {
		t.Fatalf("quote json %q: %v", messages[0].QuoteJSON, err)
	}
	if len(quote.Segments) != 1 || quote.Segments[0].Media == nil {
		t.Fatalf("quote segments = %+v", quote.Segments)
	}
	media := quote.Segments[0].Media
	if media.BlobID != staged.ID || media.Encoding != channel.EncodingSilk {
		t.Fatalf("stored quote media = %+v", media)
	}
	if media.MIME != "audio/silk" {
		t.Fatalf("MIME = %q, want encoding-derived audio/silk", media.MIME)
	}
	permanent, err := blobs.Stat(media.BlobID)
	if err != nil {
		t.Fatal(err)
	}
	if !permanent.ExpiresAt.IsZero() {
		t.Fatalf("quoted blob still expires at %v", permanent.ExpiresAt)
	}
}

// TestIngestPromotesVoiceBlobToPermanent covers the voice archive contract: a
// staged voice blob is promoted before the row is saved, the stored segment
// keeps durationMs/encoding, and the blob no longer expires.
func TestIngestPromotesVoiceBlobToPermanent(t *testing.T) {
	env := newTestEnv(t)
	blobs, err := blobstore.New(filepath.Join(t.TempDir(), "media"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	env.engine.SetBlobStore(blobs)
	ctx := context.Background()
	staged, err := blobs.Put(ctx, []byte("silk-voice"), channel.BlobMeta{
		MIME: "application/octet-stream",
		TTL:  time.Minute,
	})
	if err != nil {
		t.Fatal(err)
	}
	if staged.ExpiresAt.IsZero() {
		t.Fatal("staged blob is already permanent")
	}
	incoming := Inbound{
		ChannelID: "wechat:default", ExternalID: "m-voice",
		Kind: channel.MessageKindChat, MessageType: "voice",
		ChatType: "group", RoomID: "room@chatroom", SenderID: "wxid_a",
		Body: "[语音]", Timestamp: time.Now(),
		Segments: []channel.Segment{{
			Type: channel.SegmentVoice,
			Media: &channel.Media{
				Source:     channel.MediaSourceBlob,
				BlobID:     staged.ID,
				Encoding:   channel.EncodingSilk,
				DurationMs: 1200,
			},
		}},
	}
	if _, _, err := env.engine.ingest(ctx, &incoming); err != nil {
		t.Fatal(err)
	}
	messages, err := env.store.SearchMessages(ctx, domain.MessageFilter{Limit: 10})
	if err != nil || len(messages) != 1 {
		t.Fatalf("messages = %#v, %v", messages, err)
	}
	var segments []channel.Segment
	if err := json.Unmarshal([]byte(messages[0].SegmentsJSON), &segments); err != nil {
		t.Fatalf("segments json %q: %v", messages[0].SegmentsJSON, err)
	}
	if len(segments) != 1 || segments[0].Type != channel.SegmentVoice || segments[0].Media == nil {
		t.Fatalf("segments = %+v", segments)
	}
	media := segments[0].Media
	if media.BlobID != staged.ID || media.Encoding != channel.EncodingSilk || media.DurationMs != 1200 {
		t.Fatalf("stored media = %+v", media)
	}
	if media.MIME != "audio/silk" {
		t.Fatalf("MIME = %q, want encoding-derived audio/silk", media.MIME)
	}
	permanent, err := blobs.Stat(media.BlobID)
	if err != nil {
		t.Fatal(err)
	}
	if !permanent.ExpiresAt.IsZero() {
		t.Fatalf("voice blob still expires at %v", permanent.ExpiresAt)
	}
}
