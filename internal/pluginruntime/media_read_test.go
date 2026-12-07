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
	"testing"
	"time"

	"relaybot/channel"
	"relaybot/channel/extension"
	"relaybot/channel/protocol"
	"relaybot/internal/blobsign"
	"relaybot/internal/blobstore"
	"relaybot/internal/channelhub"
	"relaybot/internal/channelstatus"
	"relaybot/internal/dispatch"
	"relaybot/internal/domain"
	"relaybot/internal/extserver"
	"relaybot/internal/store"
)

type mediaReadResponse struct {
	Blobs []struct {
		BlobID      string `json:"blobId"`
		MIME        string `json:"mime"`
		Encoding    string `json:"encoding"`
		DownloadURL string `json:"downloadUrl"`
	} `json:"blobs"`
}

type mediaFixture struct {
	store   *store.Store
	blobs   *blobstore.Store
	signer  *blobsign.Signer
	http    *httptest.Server
	client  *extension.Client
	session *extension.Session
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
	return &mediaFixture{store: st, blobs: blobs, signer: signer, http: httpServer, client: client, session: session}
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
