package engine

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/dispatch"
	"github.com/wisdomLei/relaybot/internal/domain"
)

// These tests cover the delivery view, not just the persisted row. ingest
// enriches an Inbound with promoted/backfilled quote media; dispatch must build
// what it hands to plugins from that same enriched copy, or a plugin sees a
// quote segment with Source=blob but no BlobID and never reads the image.

func deliveryBotStatus() *channelstatus.Registry {
	status := channelstatus.New()
	status.SetAccount("wechat:default", channel.Account{ID: "wxid_bot", Name: "机器人"})
	return status
}

// quotedEvent is a group message that wakes the bot and quotes refID.
func quotedEvent(id, refID string) channel.Event {
	event := eventMessage(id, "@机器人 这张图是什么")
	event.Message.Mentions = []channel.Actor{
		{ChannelID: "wechat:default", ID: "wxid_bot", Name: "机器人"},
	}
	event.Message.Quote = &channel.Quote{
		Ref:    channel.MessageRef{ChannelID: "wechat:default", ID: refID},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_author"},
		// WeChat replies carry only an encrypted CDN reference as text.
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "<msg><img aeskey=abc /></msg>"}},
		Text:     "图片",
	}
	return event
}

func deliverEvent(t *testing.T, env *testEnv, event channel.Event) dispatch.Delivery {
	t.Helper()
	delivered := make(chan dispatch.Delivery, 1)
	env.engine.SetPluginDispatcher(func(_ context.Context, delivery dispatch.Delivery) {
		delivered <- delivery
	})
	if err := env.engine.SubmitEvent(event); err != nil {
		t.Fatal(err)
	}
	select {
	case delivery := <-delivered:
		return delivery
	case <-time.After(3 * time.Second):
		t.Fatal("quoted message was not delivered to plugins")
		return dispatch.Delivery{}
	}
}

func saveStoredImage(t *testing.T, env *testEnv, externalID, conversationID, blobID string, size int64) {
	t.Helper()
	segments, err := json.Marshal([]channel.Segment{{
		Type: channel.SegmentImage,
		Media: &channel.Media{
			Source: channel.MediaSourceBlob,
			BlobID: blobID,
			MIME:   "image/jpeg",
			Size:   size,
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := env.store.SaveMessage(context.Background(), domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     externalID,
		ConversationID: conversationID,
		SegmentsJSON:   string(segments),
		Timestamp:      time.Now(),
	}); err != nil || !inserted {
		t.Fatalf("save original: inserted=%v err=%v", inserted, err)
	}
}

func imageMedia(quote *channel.Quote) *channel.Media {
	if quote == nil {
		return nil
	}
	for _, segment := range quote.Segments {
		if segment.Type == channel.SegmentImage && segment.Media != nil {
			return segment.Media
		}
	}
	return nil
}

// A quoted image that only arrives as text must still reach plugins with the
// blob id backfilled from the stored original. Before the fix the row had the
// media but the delivery view kept the adapter's text-only quote.
func TestDeliveryViewQuoteCarriesBackfilledBlobID(t *testing.T) {
	env := newTestEnv(t)
	env.engine.SetChannelStatus(deliveryBotStatus())
	saveStoredImage(t, env, "3774138888895634699", "wechat:default/room@chatroom", "blob_quote_image", 1106723)

	delivery := deliverEvent(t, env, quotedEvent("78893", "3774138888895634699"))

	media := imageMedia(delivery.Quote)
	if media == nil {
		t.Fatalf("delivery quote has no image segment: %+v", delivery.Quote)
	}
	if media.Source != channel.MediaSourceBlob || media.BlobID != "blob_quote_image" {
		t.Fatalf("delivery quote media = %+v, want the backfilled blob id", media)
	}
}

// At or under the inline limit the quote's blob bytes ride along in Media.Data;
// over it the plugin gets only the blob reference, with no partial data.
func TestDeliveryViewQuoteInlineMediaRespectsLimit(t *testing.T) {
	t.Run("under limit", func(t *testing.T) {
		env := newTestEnv(t)
		env.engine.SetChannelStatus(deliveryBotStatus())
		payload := []byte("quote-image-bytes")
		env.engine.SetBlobStore(&mapBlobStore{data: map[string][]byte{"blob_small": payload}})
		saveStoredImage(t, env, "76661", "wechat:default/room@chatroom", "blob_small", int64(len(payload)))

		delivery := deliverEvent(t, env, quotedEvent("76680", "76661"))

		media := imageMedia(delivery.Quote)
		if media == nil || media.BlobID != "blob_small" {
			t.Fatalf("delivery quote media = %+v, want blob_small", media)
		}
		if !bytes.Equal(media.Data, payload) {
			t.Fatalf("inline data = %q, want %q", media.Data, payload)
		}
		if media.Size != int64(len(payload)) {
			t.Fatalf("inline size = %d, want %d", media.Size, len(payload))
		}
	})

	t.Run("exactly limit", func(t *testing.T) {
		env := newTestEnv(t)
		env.engine.SetChannelStatus(deliveryBotStatus())
		payload := bytes.Repeat([]byte("x"), quoteInlineLimit)
		env.engine.SetBlobStore(&mapBlobStore{data: map[string][]byte{"blob_exact": payload}})
		saveStoredImage(t, env, "76683", "wechat:default/room@chatroom", "blob_exact", quoteInlineLimit)

		delivery := deliverEvent(t, env, quotedEvent("76684", "76683"))

		media := imageMedia(delivery.Quote)
		if media == nil || media.BlobID != "blob_exact" {
			t.Fatalf("delivery quote media = %+v, want blob_exact", media)
		}
		if !bytes.Equal(media.Data, payload) {
			t.Fatalf("at-limit quote inlined %d bytes, want %d", len(media.Data), quoteInlineLimit)
		}
		if media.Size != quoteInlineLimit {
			t.Fatalf("at-limit size = %d, want %d", media.Size, quoteInlineLimit)
		}
	})

	t.Run("over limit", func(t *testing.T) {
		env := newTestEnv(t)
		env.engine.SetChannelStatus(deliveryBotStatus())
		payload := bytes.Repeat([]byte("x"), quoteInlineLimit+1)
		env.engine.SetBlobStore(&mapBlobStore{data: map[string][]byte{"blob_big": payload}})
		saveStoredImage(t, env, "76681", "wechat:default/room@chatroom", "blob_big", int64(len(payload)))

		delivery := deliverEvent(t, env, quotedEvent("76682", "76681"))

		media := imageMedia(delivery.Quote)
		if media == nil || media.BlobID != "blob_big" {
			t.Fatalf("delivery quote media = %+v, want the blob reference", media)
		}
		if len(media.Data) != 0 {
			t.Fatalf("oversized quote carried %d inline bytes", len(media.Data))
		}
	})
}

// A quote reference must not pull another conversation's blob into this
// conversation's delivery view. Without a blob id in the view there is nothing
// for media.read to sign later either.
func TestDeliveryViewQuoteDoesNotInlineForeignConversationMedia(t *testing.T) {
	env := newTestEnv(t)
	env.engine.SetChannelStatus(deliveryBotStatus())
	env.engine.SetBlobStore(&mapBlobStore{data: map[string][]byte{
		"blob_foreign_conversation": []byte("another-conversation-image"),
	}})
	saveStoredImage(t, env, "79000", "wechat:default/other@chatroom", "blob_foreign_conversation", 26)

	delivery := deliverEvent(t, env, quotedEvent("79001", "79000"))

	if delivery.Quote == nil {
		t.Fatal("delivery lost the quote entirely")
	}
	for _, segment := range delivery.Quote.Segments {
		if segment.Media == nil {
			continue
		}
		if segment.Media.BlobID == "blob_foreign_conversation" {
			t.Fatalf("foreign conversation blob leaked into the delivery view: %+v", segment.Media)
		}
		if len(segment.Media.Data) > 0 {
			t.Fatalf("foreign conversation media was inlined: %+v", segment.Media)
		}
	}
}
