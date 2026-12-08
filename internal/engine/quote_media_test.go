package engine

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/domain"
)

// The WeChat adapter only receives an encrypted CDN reference for a quoted
// image, so the trigger row's quote is text-only. The original image message is
// already stored with a permanent blob, and ingest must complete the persisted
// QuoteJSON from that row.
func TestIngestBackfillsQuoteMediaFromStoredOriginal(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	originalSegments, err := json.Marshal([]channel.Segment{{
		Type: channel.SegmentImage,
		Media: &channel.Media{
			Source: channel.MediaSourceBlob,
			BlobID: "blob_c08220af2b0a2e50af011934d0ea46c8",
			MIME:   "image/jpeg",
			Size:   105029,
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := env.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "76661",
		ConversationID: "wechat:default/room@chatroom",
		SegmentsJSON:   string(originalSegments),
		Timestamp:      time.Now(),
	}); err != nil || !inserted {
		t.Fatalf("save original: inserted=%v err=%v", inserted, err)
	}

	event := eventMessage("76680", "这张图是什么")
	event.Message.Quote = &channel.Quote{
		Ref:    channel.MessageRef{ChannelID: "wechat:default", ID: "76661"},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_author"},
		Segments: []channel.Segment{{
			Type: channel.SegmentText,
			Text: "<msg><img aeskey=abc cdnmidimgurl=https://cdn.example/x length=105029 /></msg>",
		}},
		Text: "图片",
	}
	if err := (engineSink{engine: env.engine, ctx: ctx}).Submit(ctx, event); err != nil {
		t.Fatal(err)
	}
	message := waitForMessage(t, env.store, "76680")
	var quote channel.Quote
	if err := json.Unmarshal([]byte(message.QuoteJSON), &quote); err != nil {
		t.Fatalf("quote json %q: %v", message.QuoteJSON, err)
	}
	var textSegments, mediaSegments int
	for _, segment := range quote.Segments {
		switch {
		case segment.Type == channel.SegmentText:
			textSegments++
		case segment.Media != nil && segment.Media.Source == channel.MediaSourceBlob &&
			segment.Media.BlobID == "blob_c08220af2b0a2e50af011934d0ea46c8":
			mediaSegments++
		}
	}
	if mediaSegments != 1 {
		t.Fatalf("persisted quote has no backfilled media: %+v", quote.Segments)
	}
	if textSegments != 1 {
		t.Fatalf("persisted quote lost its text fallback: %+v", quote.Segments)
	}
}

// A quote reference must only be completed from the same conversation. A
// crafted or mistaken Ref pointing at another conversation's message must not
// persist that conversation's blob into QuoteJSON, or a plugin authorized for
// this conversation could later download it.
func TestIngestDoesNotBackfillQuoteMediaAcrossConversations(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	foreignSegments, err := json.Marshal([]channel.Segment{{
		Type: channel.SegmentImage,
		Media: &channel.Media{
			Source: channel.MediaSourceBlob,
			BlobID: "blob_foreign_conversation",
			MIME:   "image/jpeg",
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := env.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "76661",
		ConversationID: "wechat:default/other@chatroom",
		SegmentsJSON:   string(foreignSegments),
		Timestamp:      time.Now(),
	}); err != nil || !inserted {
		t.Fatalf("save foreign original: inserted=%v err=%v", inserted, err)
	}

	event := eventMessage("76684", "这张图是什么")
	event.Message.Quote = &channel.Quote{
		Ref:      channel.MessageRef{ChannelID: "wechat:default", ID: "76661"},
		Sender:   channel.Actor{ChannelID: "wechat:default", ID: "wxid_author"},
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "<msg><img aeskey=abc /></msg>"}},
		Text:     "图片",
	}
	if err := (engineSink{engine: env.engine, ctx: ctx}).Submit(ctx, event); err != nil {
		t.Fatal(err)
	}
	message := waitForMessage(t, env.store, "76684")
	var quote channel.Quote
	if err := json.Unmarshal([]byte(message.QuoteJSON), &quote); err != nil {
		t.Fatalf("quote json %q: %v", message.QuoteJSON, err)
	}
	if len(quote.Segments) != 1 || quote.Segments[0].Type != channel.SegmentText {
		t.Fatalf("cross-conversation media leaked into QuoteJSON: %+v", quote.Segments)
	}
	for _, segment := range quote.Segments {
		if segment.Media != nil && segment.Media.BlobID == "blob_foreign_conversation" {
			t.Fatalf("foreign blob persisted in QuoteJSON: %+v", segment)
		}
	}
}

// A reply to a message that predates this host has no stored original, so
// ingest must persist the adapter's quote exactly as it arrived.
func TestIngestKeepsQuoteWhenOriginalIsNotStored(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	event := eventMessage("76681", "这是哪张图")
	event.Message.Quote = &channel.Quote{
		Ref:      channel.MessageRef{ChannelID: "wechat:default", ID: "70000"},
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "<msg><img aeskey=abc /></msg>"}},
		Text:     "图片",
	}
	if err := (engineSink{engine: env.engine, ctx: ctx}).Submit(ctx, event); err != nil {
		t.Fatal(err)
	}
	message := waitForMessage(t, env.store, "76681")
	var quote channel.Quote
	if err := json.Unmarshal([]byte(message.QuoteJSON), &quote); err != nil {
		t.Fatalf("quote json %q: %v", message.QuoteJSON, err)
	}
	if len(quote.Segments) != 1 || quote.Segments[0].Type != channel.SegmentText {
		t.Fatalf("quote changed without a stored original: %+v", quote.Segments)
	}
}

// A quote that already carries blob media must not trigger a lookup that could
// append a second copy of the same attachment.
func TestIngestKeepsQuoteThatAlreadyHasMedia(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	originalSegments, err := json.Marshal([]channel.Segment{{
		Type:  channel.SegmentImage,
		Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: "blob_same"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := env.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "76661",
		ConversationID: "wechat:default/room@chatroom",
		SegmentsJSON:   string(originalSegments),
		Timestamp:      time.Now(),
	}); err != nil || !inserted {
		t.Fatalf("save original: inserted=%v err=%v", inserted, err)
	}
	event := eventMessage("76682", "看图")
	event.Message.Quote = &channel.Quote{
		Ref: channel.MessageRef{ChannelID: "wechat:default", ID: "76661"},
		Segments: []channel.Segment{{
			Type:  channel.SegmentImage,
			Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: "blob_same"},
		}},
	}
	if err := (engineSink{engine: env.engine, ctx: ctx}).Submit(ctx, event); err != nil {
		t.Fatal(err)
	}
	message := waitForMessage(t, env.store, "76682")
	var quote channel.Quote
	if err := json.Unmarshal([]byte(message.QuoteJSON), &quote); err != nil {
		t.Fatalf("quote json %q: %v", message.QuoteJSON, err)
	}
	if len(quote.Segments) != 1 || quote.Segments[0].Media.BlobID != "blob_same" {
		t.Fatalf("quote was duplicated or changed: %+v", quote.Segments)
	}
}
