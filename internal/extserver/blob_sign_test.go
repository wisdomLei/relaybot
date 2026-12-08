package extserver

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/blobsign"
)

func TestPluginBlobDownloadRequiresSignature(t *testing.T) {
	now := time.Unix(1_700_000_000, 0)
	key := []byte("0123456789abcdef0123456789abcdef")
	signer, err := blobsign.NewSignerWithClock(key, time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	f := newFixtureWith(t, time.Second, func(cfg *Config) {
		cfg.BlobSigner = signer
	})
	session := f.register(t, pluginManifest("echo", "echo"))
	blobID, err := session.UploadBlob(context.Background(), "audio/silk", []byte("voice-bytes"))
	if err != nil {
		t.Fatal(err)
	}

	// A plugin session cannot download with only its bearer token.
	if _, _, err := session.DownloadBlob(context.Background(), blobID); err == nil {
		t.Fatal("token-only plugin download succeeded")
	}

	expiry, signature := signer.Sign(blobID, "echo", "conv-a")
	base := fmt.Sprintf("%s/v1/sessions/%s/blobs/%s", f.http.URL, session.ID, blobID)

	status, body, contentType := blobGet(t, base+"?exp="+
		fmt.Sprint(expiry)+"&conversation=conv-a&sig="+signature, session.Token)
	if status != http.StatusOK || string(body) != "voice-bytes" || contentType != "audio/silk" {
		t.Fatalf("signed download = %d %q %q", status, body, contentType)
	}

	// Missing, tampered and cross-plugin signatures are all refused.
	otherSigner, err := blobsign.NewSignerWithClock(key, time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	otherExpiry, otherSignature := otherSigner.Sign(blobID, "other", "conv-a")
	cases := map[string]string{
		"missing":      base,
		"tampered":     base + "?exp=" + fmt.Sprint(expiry) + "&conversation=conv-a&sig=deadbeef",
		"other plugin": base + "?exp=" + fmt.Sprint(otherExpiry) + "&conversation=conv-a&sig=" + otherSignature,
	}
	for name, url := range cases {
		if status, _, _ := blobGet(t, url, session.Token); status != http.StatusForbidden {
			t.Errorf("%s signature: status = %d, want 403", name, status)
		}
	}

	// The same URL expires when the clock moves past its exp.
	now = now.Add(2 * time.Minute)
	if status, _, _ := blobGet(t, base+"?exp="+fmt.Sprint(expiry)+"&conversation=conv-a&sig="+signature, session.Token); status != http.StatusForbidden {
		t.Fatalf("expired signature: status = %d, want 403", status)
	}
}

func TestAdapterBlobDownloadStillUsesToken(t *testing.T) {
	f := newFixture(t, time.Second)
	session := f.register(t, testManifest("wechat", "wechat:default"))
	blobID, err := session.UploadBlob(context.Background(), "image/png", []byte("png-bytes"))
	if err != nil {
		t.Fatal(err)
	}
	data, mediaType, err := session.DownloadBlob(context.Background(), blobID)
	if err != nil {
		t.Fatalf("adapter token download: %v", err)
	}
	if string(data) != "png-bytes" || mediaType != "image/png" {
		t.Fatalf("adapter download = %q, %q", data, mediaType)
	}
}

func TestZeroBlobLimitsMeanUnlimited(t *testing.T) {
	f := newFixture(t, time.Second)
	if f.server.cfg.MaxBlobBytes != 0 || f.server.cfg.MaxBlobTotal != 0 {
		t.Fatalf("limits = %d/%d, want 0/0", f.server.cfg.MaxBlobBytes, f.server.cfg.MaxBlobTotal)
	}
	memory, ok := f.server.blobs.(*MemoryBlobStore)
	if !ok {
		t.Fatalf("blob store = %T", f.server.blobs)
	}
	if memory.maxBlob != 0 || memory.maxTotal != 0 {
		t.Fatalf("memory limits = %d/%d, want 0/0", memory.maxBlob, memory.maxTotal)
	}
	session := f.register(t, testManifest("wechat", "wechat:default"))
	payload := strings.Repeat("x", 1<<20)
	if _, err := session.UploadBlob(context.Background(), "application/octet-stream", []byte(payload)); err != nil {
		t.Fatalf("unlimited upload rejected: %v", err)
	}
}

func blobGet(t *testing.T, url, token string) (int, []byte, string) {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	return response.StatusCode, body, response.Header.Get("Content-Type")
}
