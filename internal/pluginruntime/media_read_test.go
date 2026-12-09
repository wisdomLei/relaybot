package pluginruntime

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/extension"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
	"github.com/wisdomLei/relaybot/internal/blobsign"
	"github.com/wisdomLei/relaybot/internal/blobstore"
	"github.com/wisdomLei/relaybot/internal/channelhub"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/dispatch"
	"github.com/wisdomLei/relaybot/internal/domain"
	"github.com/wisdomLei/relaybot/internal/extserver"
	"github.com/wisdomLei/relaybot/internal/store"
)

type mediaReadResponse struct {
	Blobs []struct {
		BlobID      string `json:"blobId"`
		MIME        string `json:"mime"`
		Encoding    string `json:"encoding"`
		DownloadURL string `json:"downloadUrl"`
		Origin      string `json:"origin"`
	} `json:"blobs"`
}

type mediaFixture struct {
	store   *store.Store
	blobs   *blobstore.Store
	signer  *blobsign.Signer
	http    *httptest.Server
	client  *extension.Client
	session *extension.Session
	runtime *Runtime
}

// newMediaFixture wires the real plugin session, capability store, blob store
// and extension server together. The plugin "historian" is registered through
// the extension protocol, so media.read runs through the same Call entry point
// an online plugin uses.
func newMediaFixture(t *testing.T) *mediaFixture {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "test.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	blobs, err := blobstore.New(filepath.Join(dir, "media"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	key, err := blobsign.GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := blobsign.NewSigner(key, blobsign.DefaultTTL)
	if err != nil {
		t.Fatal(err)
	}
	hub, err := channelhub.New()
	if err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	runtime := New(st, dispatch.NewTable(), hub, channelstatus.New(), blobs, signer, dir, logger)
	// Registration starts the stored-settings push on the runtime's own
	// goroutine; drain it before the store closes and the temp directory is
	// removed (cleanups run last-in, first-out).
	t.Cleanup(runtime.WaitBackground)
	server, err := extserver.New(extserver.Config{
		BootstrapToken:  "bootstrap",
		Logger:          logger,
		Blobs:           blobs,
		BlobSigner:      signer,
		Calls:           runtime.Call,
		OnPlugin:        runtime.PluginRegistered,
		OnPluginRemoved: runtime.PluginRemoved,
	})
	if err != nil {
		t.Fatal(err)
	}
	httpServer := httptest.NewServer(server.Handler())
	t.Cleanup(func() {
		httpServer.Close()
		_ = server.Close()
	})
	client, err := extension.New(extension.Config{
		BaseURL:        httpServer.URL,
		BootstrapToken: "bootstrap",
	})
	if err != nil {
		t.Fatal(err)
	}
	session, err := client.Register(context.Background(), protocol.Manifest{
		Protocol:    protocol.Version,
		Kind:        protocol.KindPlugin,
		ID:          "historian",
		Version:     "1.0.0",
		Permissions: []string{"media.read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.SetPluginCapability(context.Background(), "historian", "media.read", true); err != nil {
		t.Fatal(err)
	}
	return &mediaFixture{store: st, blobs: blobs, signer: signer, http: httpServer, client: client, session: session, runtime: runtime}
}

func (f *mediaFixture) saveVoice(t *testing.T, conversationID, blobID string, size int) int64 {
	t.Helper()
	segments, err := json.Marshal([]channel.Segment{{
		Type: channel.SegmentVoice,
		Media: &channel.Media{
			Source:     channel.MediaSourceBlob,
			BlobID:     blobID,
			Encoding:   channel.EncodingSilk,
			DurationMs: 1200,
			Size:       int64(size),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	id, inserted, err := f.store.SaveMessage(context.Background(), domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     conversationID + "-voice",
		ConversationID: conversationID,
		SegmentsJSON:   string(segments),
		Timestamp:      time.Now(),
	})
	if err != nil || !inserted {
		t.Fatalf("save message: inserted=%v err=%v", inserted, err)
	}
	return id
}

func TestMediaReadIssuesSignedDownloadForAuthorizedMessage(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	// Whitelist conv-a only; conv-b must be refused even by message ID.
	if err := f.store.SetPluginAccessMode(ctx, "historian", "whitelist"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddPluginAccessScope(ctx, "historian", "conv-a"); err != nil {
		t.Fatal(err)
	}
	blob, err := f.blobs.Put(ctx, []byte("silk-bytes"), channel.BlobMeta{MIME: "audio/silk"})
	if err != nil {
		t.Fatal(err)
	}
	messageID := f.saveVoice(t, "conv-a", blob.ID, len("silk-bytes"))
	otherID := f.saveVoice(t, "conv-b", blob.ID, len("silk-bytes"))

	payload, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": messageID,
	})
	if err != nil {
		t.Fatalf("media.read: %v", err)
	}
	var result mediaReadResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Blobs) != 1 || result.Blobs[0].BlobID != blob.ID {
		t.Fatalf("blobs = %+v", result.Blobs)
	}
	if result.Blobs[0].Encoding != channel.EncodingSilk {
		t.Fatalf("encoding = %q", result.Blobs[0].Encoding)
	}
	if result.Blobs[0].Origin != "message" {
		t.Fatalf("origin = %q, want message", result.Blobs[0].Origin)
	}
	downloadURL := result.Blobs[0].DownloadURL
	if downloadURL == "" {
		t.Fatal("media.read returned no downloadUrl")
	}

	request, err := http.NewRequest(http.MethodGet, f.http.URL+downloadURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+f.session.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "silk-bytes" {
		t.Fatalf("download = %d %q", response.StatusCode, body)
	}

	// A scoped plugin outside its access list is refused, not silently empty.
	if _, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": otherID,
	}); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("cross-conversation read error = %v, want permission", err)
	}

	// The bare blobId branch still describes the blob but never yields a
	// downloadable reference.
	payload, err = f.session.CallHost(ctx, "media.read", map[string]any{"blobId": blob.ID})
	if err != nil {
		t.Fatalf("media.read by blob id: %v", err)
	}
	if strings.Contains(string(payload), `"origin"`) {
		t.Fatalf("bare blobId read must not report origin: %s", payload)
	}
	result = mediaReadResponse{}
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Blobs) != 1 || result.Blobs[0].BlobID != blob.ID {
		t.Fatalf("blob id result = %+v", result.Blobs)
	}
	if result.Blobs[0].DownloadURL != "" {
		t.Fatalf("blobId branch leaked downloadUrl: %q", result.Blobs[0].DownloadURL)
	}
}

func TestMediaReadIssuesSignedDownloadForQuoteBlob(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	ownBlob, err := f.blobs.Put(ctx, []byte("own-silk"), channel.BlobMeta{MIME: "audio/silk"})
	if err != nil {
		t.Fatal(err)
	}
	quoteBlob, err := f.blobs.Put(ctx, []byte("quote-image"), channel.BlobMeta{MIME: "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	messageID := f.saveQuoted(t, "conv-a", "m-quote", ownBlob.ID, quoteBlob.ID, channel.EncodingSilk)

	payload, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": messageID,
	})
	if err != nil {
		t.Fatalf("media.read: %v", err)
	}
	var result mediaReadResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Blobs) != 2 {
		t.Fatalf("blobs = %+v, want own + quote", result.Blobs)
	}
	quoteEntry := -1
	for i := range result.Blobs {
		if result.Blobs[i].BlobID == quoteBlob.ID {
			quoteEntry = i
		}
	}
	if quoteEntry < 0 {
		t.Fatalf("quote blob %q missing from blobs = %+v", quoteBlob.ID, result.Blobs)
	}
	if result.Blobs[quoteEntry].Encoding != channel.EncodingSilk {
		t.Fatalf("quote encoding = %q", result.Blobs[quoteEntry].Encoding)
	}
	if result.Blobs[quoteEntry].Origin != "quote" {
		t.Fatalf("quote origin = %q, want quote", result.Blobs[quoteEntry].Origin)
	}
	if result.Blobs[quoteEntry].DownloadURL == "" {
		t.Fatal("quote blob has no downloadUrl")
	}

	request, err := http.NewRequest(http.MethodGet, f.http.URL+result.Blobs[quoteEntry].DownloadURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+f.session.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "quote-image" {
		t.Fatalf("quote download = %d %q", response.StatusCode, body)
	}
}

func TestMediaReadDeduplicatesQuoteBlobWithOwnSegment(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	blob, err := f.blobs.Put(ctx, []byte("shared"), channel.BlobMeta{MIME: "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	messageID := f.saveQuoted(t, "conv-a", "m-shared", blob.ID, blob.ID, channel.EncodingSilk)

	payload, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": messageID,
	})
	if err != nil {
		t.Fatalf("media.read: %v", err)
	}
	var result mediaReadResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Blobs) != 1 || result.Blobs[0].BlobID != blob.ID {
		t.Fatalf("blobs = %+v, want one deduplicated entry", result.Blobs)
	}
	// The body is walked before the quote, so the body's origin wins.
	if result.Blobs[0].Origin != "message" {
		t.Fatalf("deduplicated origin = %q, want message", result.Blobs[0].Origin)
	}
}

// A message with its own image and a quoted image from a different blob yields
// two entries, each marked with where it was found.
func TestMediaReadReportsOriginForBodyAndQuote(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	bodyBlob, err := f.blobs.Put(ctx, []byte("body-image"), channel.BlobMeta{MIME: "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	quoteBlob, err := f.blobs.Put(ctx, []byte("quote-image"), channel.BlobMeta{MIME: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	bodySegments, err := json.Marshal([]channel.Segment{{
		Type:  channel.SegmentImage,
		Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: bodyBlob.ID},
	}})
	if err != nil {
		t.Fatal(err)
	}
	quoteJSON, err := json.Marshal(channel.Quote{
		Ref:    channel.MessageRef{ChannelID: "wechat:default", ID: "wechat:default/ext-origin"},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_quote"},
		Segments: []channel.Segment{{
			Type:  channel.SegmentImage,
			Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: quoteBlob.ID},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	messageID, inserted, err := f.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "m-origin",
		ConversationID: "conv-a",
		SegmentsJSON:   string(bodySegments),
		QuoteJSON:      string(quoteJSON),
		Timestamp:      time.Now(),
	})
	if err != nil || !inserted {
		t.Fatalf("save message: inserted=%v err=%v", inserted, err)
	}

	payload, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": messageID,
	})
	if err != nil {
		t.Fatalf("media.read: %v", err)
	}
	var result mediaReadResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Blobs) != 2 {
		t.Fatalf("blobs = %+v, want body and quote", result.Blobs)
	}
	origins := map[string]string{}
	for _, entry := range result.Blobs {
		origins[entry.BlobID] = entry.Origin
	}
	if origins[bodyBlob.ID] != "message" {
		t.Fatalf("body origin = %q, want message", origins[bodyBlob.ID])
	}
	if origins[quoteBlob.ID] != "quote" {
		t.Fatalf("quote origin = %q, want quote", origins[quoteBlob.ID])
	}
}

// media.put returns plain blob metadata and must not grow an origin key.
func TestMediaPutOmitsOrigin(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	blob, err := f.blobs.Put(ctx, []byte("staged"), channel.BlobMeta{MIME: "image/png", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	payload, err := f.runtime.mediaPut(ctx, json.RawMessage(`{"blobId":"`+blob.ID+`"}`))
	if err != nil {
		t.Fatalf("media.put: %v", err)
	}
	if strings.Contains(string(payload), `"origin"`) {
		t.Fatalf("media.put must not report origin: %s", payload)
	}
}

func TestMediaReadQuoteBlobRespectsAccessScope(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	if err := f.store.SetPluginAccessMode(ctx, "historian", "whitelist"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddPluginAccessScope(ctx, "historian", "conv-a"); err != nil {
		t.Fatal(err)
	}
	ownBlob, err := f.blobs.Put(ctx, []byte("own"), channel.BlobMeta{MIME: "audio/silk"})
	if err != nil {
		t.Fatal(err)
	}
	quoteBlob, err := f.blobs.Put(ctx, []byte("forbidden-quote"), channel.BlobMeta{MIME: "image/png"})
	if err != nil {
		t.Fatal(err)
	}
	messageID := f.saveQuoted(t, "conv-b", "m-forbidden", ownBlob.ID, quoteBlob.ID, channel.EncodingSilk)

	if _, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": messageID,
	}); !errors.Is(err, channel.ErrPermission) {
		t.Fatalf("cross-conversation quote read error = %v, want permission", err)
	}
}

func TestMediaReadPlainTextQuoteAddsNoBlob(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	ownBlob, err := f.blobs.Put(ctx, []byte("own-only"), channel.BlobMeta{MIME: "audio/silk"})
	if err != nil {
		t.Fatal(err)
	}
	messageID := f.saveQuoted(t, "conv-a", "m-text-quote", ownBlob.ID, "", "")

	payload, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": messageID,
	})
	if err != nil {
		t.Fatalf("media.read: %v", err)
	}
	var result mediaReadResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Blobs) != 1 || result.Blobs[0].BlobID != ownBlob.ID {
		t.Fatalf("blobs = %+v, want only the message's own blob", result.Blobs)
	}
}

// Stored rows written before quote backfill only carry the adapter's text
// preview (WeChat replies expose just an encrypted CDN reference), but the
// original message has a permanent blob. media.read must resolve the quote's
// Ref back to that row and issue a signed download URL, so existing trigger
// rows (76680/76666 here modelled as 76680) become readable without a resend.
func TestMediaReadBackfillsQuoteMediaFromStoredOriginal(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	blob, err := f.blobs.Put(ctx, []byte("quote-image-backfill"), channel.BlobMeta{MIME: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	originalSegments, err := json.Marshal([]channel.Segment{{
		Type: channel.SegmentImage,
		Media: &channel.Media{
			Source: channel.MediaSourceBlob,
			BlobID: blob.ID,
			MIME:   "image/jpeg",
			Size:   int64(len("quote-image-backfill")),
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := f.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "76661",
		ConversationID: "conv-a",
		SegmentsJSON:   string(originalSegments),
		Timestamp:      time.Now(),
	}); err != nil || !inserted {
		t.Fatalf("save original: inserted=%v err=%v", inserted, err)
	}
	if err := f.store.SetPluginAccessMode(ctx, "historian", "whitelist"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddPluginAccessScope(ctx, "historian", "conv-a"); err != nil {
		t.Fatal(err)
	}

	quoteJSON, err := json.Marshal(channel.Quote{
		Ref:      channel.MessageRef{ChannelID: "wechat:default", ID: "wechat:default/76661"},
		Sender:   channel.Actor{ChannelID: "wechat:default", ID: "wxid_author"},
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "<msg><img aeskey=abc cdnmidimgurl=https://cdn.example/x /></msg>"}},
		Text:     "图片",
	})
	if err != nil {
		t.Fatal(err)
	}
	messageID, inserted, err := f.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "76680",
		ConversationID: "conv-a",
		Body:           "这张图是什么",
		QuoteJSON:      string(quoteJSON),
		Timestamp:      time.Now(),
	})
	if err != nil || !inserted {
		t.Fatalf("save trigger: inserted=%v err=%v", inserted, err)
	}

	payload, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": messageID,
	})
	if err != nil {
		t.Fatalf("media.read: %v", err)
	}
	var result mediaReadResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Blobs) != 1 || result.Blobs[0].BlobID != blob.ID {
		t.Fatalf("blobs = %+v, want the backfilled quote blob", result.Blobs)
	}
	if result.Blobs[0].Origin != "quote" {
		t.Fatalf("backfilled quote origin = %q, want quote", result.Blobs[0].Origin)
	}
	downloadURL := result.Blobs[0].DownloadURL
	if downloadURL == "" {
		t.Fatal("backfilled quote blob has no downloadUrl")
	}
	request, err := http.NewRequest(http.MethodGet, f.http.URL+downloadURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+f.session.Token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	response.Body.Close()
	if response.StatusCode != http.StatusOK || string(body) != "quote-image-backfill" {
		t.Fatalf("download = %d %q", response.StatusCode, body)
	}
}

// A quote reference must not be used to sign a blob from a conversation the
// plugin was not granted, even when both rows share the channel.
func TestMediaReadDoesNotBackfillQuoteMediaAcrossConversations(t *testing.T) {
	f := newMediaFixture(t)
	ctx := context.Background()
	if err := f.store.SetPluginAccessMode(ctx, "historian", "whitelist"); err != nil {
		t.Fatal(err)
	}
	if err := f.store.AddPluginAccessScope(ctx, "historian", "conv-a"); err != nil {
		t.Fatal(err)
	}
	foreignBlob, err := f.blobs.Put(ctx, []byte("foreign-image"), channel.BlobMeta{MIME: "image/jpeg"})
	if err != nil {
		t.Fatal(err)
	}
	foreignSegments, err := json.Marshal([]channel.Segment{{
		Type:  channel.SegmentImage,
		Media: &channel.Media{Source: channel.MediaSourceBlob, BlobID: foreignBlob.ID},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, inserted, err := f.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "76662",
		ConversationID: "conv-b",
		SegmentsJSON:   string(foreignSegments),
		Timestamp:      time.Now(),
	}); err != nil || !inserted {
		t.Fatalf("save foreign original: inserted=%v err=%v", inserted, err)
	}
	quoteJSON, err := json.Marshal(channel.Quote{
		Ref:      channel.MessageRef{ChannelID: "wechat:default", ID: "wechat:default/76662"},
		Segments: []channel.Segment{{Type: channel.SegmentText, Text: "来自别的会话"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	messageID, inserted, err := f.store.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "76683",
		ConversationID: "conv-a",
		Body:           "这是什么",
		QuoteJSON:      string(quoteJSON),
		Timestamp:      time.Now(),
	})
	if err != nil || !inserted {
		t.Fatalf("save trigger: inserted=%v err=%v", inserted, err)
	}

	payload, err := f.session.CallHost(ctx, "media.read", map[string]any{
		"channelId": "wechat:default", "messageId": messageID,
	})
	if err != nil {
		t.Fatalf("media.read: %v", err)
	}
	var result mediaReadResponse
	if err := json.Unmarshal(payload, &result); err != nil {
		t.Fatal(err)
	}
	if len(result.Blobs) != 0 {
		t.Fatalf("blobs = %+v, cross-conversation media must not be signed", result.Blobs)
	}
}

// saveQuoted persists one message whose own segment references ownBlobID and
// whose quote carries either a blob segment (quoteBlobID non-empty) or plain
// text.
func (f *mediaFixture) saveQuoted(t *testing.T, conversationID, externalID, ownBlobID, quoteBlobID, quoteEncoding string) int64 {
	t.Helper()
	segments, err := json.Marshal([]channel.Segment{{
		Type: channel.SegmentVoice,
		Media: &channel.Media{
			Source:   channel.MediaSourceBlob,
			BlobID:   ownBlobID,
			Encoding: channel.EncodingSilk,
			Size:     5,
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	quote := channel.Quote{
		Ref:    channel.MessageRef{ChannelID: "wechat:default", ID: "ext-" + externalID},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: "wxid_quote"},
	}
	if quoteBlobID != "" {
		quote.Segments = []channel.Segment{{
			Type: channel.SegmentImage,
			Media: &channel.Media{
				Source:   channel.MediaSourceBlob,
				BlobID:   quoteBlobID,
				Encoding: quoteEncoding,
			},
		}}
	} else {
		quote.Segments = []channel.Segment{{Type: channel.SegmentText, Text: "纯文本引用"}}
	}
	quoteJSON, err := json.Marshal(quote)
	if err != nil {
		t.Fatal(err)
	}
	id, inserted, err := f.store.SaveMessage(context.Background(), domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     externalID,
		ConversationID: conversationID,
		SegmentsJSON:   string(segments),
		QuoteJSON:      string(quoteJSON),
		Timestamp:      time.Now(),
	})
	if err != nil || !inserted {
		t.Fatalf("save quoted message: inserted=%v err=%v", inserted, err)
	}
	return id
}
