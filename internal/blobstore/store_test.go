package blobstore

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

func TestStorePutOpenPromoteAndDelete(t *testing.T) {
	ctx := context.Background()
	store, err := New(filepath.Join(t.TempDir(), "media"), 1<<20, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := store.Put(ctx, []byte("hello"), channel.BlobMeta{Name: "a.txt", MIME: "text/plain", TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	if blob.ID == "" || blob.Size != 5 || blob.MIME != "text/plain" || blob.ExpiresAt.IsZero() {
		t.Fatalf("blob = %#v", blob)
	}
	reader, err := store.Open(ctx, blob.ID)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(reader)
	_ = reader.Close()
	if err != nil || string(data) != "hello" {
		t.Fatalf("read = %q, %v", data, err)
	}
	promoted, err := store.Promote(ctx, blob.ID)
	if err != nil || !promoted.ExpiresAt.IsZero() {
		t.Fatalf("promoted = %#v, %v", promoted, err)
	}
	if err := store.Delete(ctx, blob.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Stat(blob.ID); !errors.Is(err, channel.ErrNotFound) {
		t.Fatalf("deleted blob error = %v", err)
	}
}

func TestStoreExpiresStagedBlobs(t *testing.T) {
	ctx := context.Background()
	store, err := New(filepath.Join(t.TempDir(), "media"), 1<<20, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0)
	store.now = func() time.Time { return now }
	blob, err := store.Put(ctx, []byte("x"), channel.BlobMeta{TTL: time.Minute})
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if _, err := store.Stat(blob.ID); !errors.Is(err, channel.ErrExpired) {
		t.Fatalf("expired blob error = %v", err)
	}
}

func TestStoreRejectsInvalidIDsAndOversize(t *testing.T) {
	ctx := context.Background()
	store, err := New(filepath.Join(t.TempDir(), "media"), 4, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Put(ctx, []byte("12345"), channel.BlobMeta{}); err == nil {
		t.Fatal("oversized blob was accepted")
	}
	if _, err := store.Open(ctx, "../../etc/passwd"); !errors.Is(err, channel.ErrNotFound) {
		t.Fatalf("path traversal error = %v", err)
	}
	if _, err := store.Put(ctx, nil, channel.BlobMeta{}); err == nil {
		t.Fatal("empty blob was accepted")
	}
}

func TestStoreSurvivesRestart(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "media")
	ctx := context.Background()
	first, err := New(dir, 1<<20, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	blob, err := first.Put(ctx, []byte("persisted"), channel.BlobMeta{})
	if err != nil {
		t.Fatal(err)
	}
	second, err := New(dir, 1<<20, 10<<20)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := second.Stat(blob.ID)
	if err != nil || stored.Size != int64(len("persisted")) {
		t.Fatalf("reloaded = %#v, %v", stored, err)
	}
}

func TestStoreZeroLimitsAreUnlimited(t *testing.T) {
	store, err := New(filepath.Join(t.TempDir(), "media"), 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if store.maxBlob != 0 || store.maxTotal != 0 {
		t.Fatalf("limits = %d/%d, want 0/0", store.maxBlob, store.maxTotal)
	}
	data := make([]byte, 1<<20)
	blob, err := store.Put(context.Background(), data, channel.BlobMeta{})
	if err != nil {
		t.Fatalf("unlimited put: %v", err)
	}
	if blob.Size != int64(len(data)) {
		t.Fatalf("size = %d", blob.Size)
	}
}
