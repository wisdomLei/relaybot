package extserver

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// BlobStore is the staging store extensions use through the session endpoints.
// The host injects its durable media store; an in-memory store keeps unit tests
// and one-off hosts self-contained.
type BlobStore interface {
	Put(ctx context.Context, data []byte, meta channel.BlobMeta) (channel.Blob, error)
	Read(ctx context.Context, id string) (channel.Blob, []byte, error)
}

type memoryBlob struct {
	blob channel.Blob
	data []byte
}

// MemoryBlobStore is a bounded, short-lived staging store. It exists for tests
// and hosts that do not configure a media directory.
type MemoryBlobStore struct {
	mu       sync.Mutex
	blobs    map[string]memoryBlob
	maxBlob  int64
	maxTotal int64
	total    int64
	ttl      time.Duration
	now      func() time.Time
}

func NewMemoryBlobStore(maxBlob, maxTotal int64, ttl time.Duration) *MemoryBlobStore {
	if ttl <= 0 {
		ttl = 15 * time.Minute
	}
	return &MemoryBlobStore{
		blobs:    make(map[string]memoryBlob),
		maxBlob:  maxBlob,
		maxTotal: maxTotal,
		ttl:      ttl,
		now:      time.Now,
	}
}

func (m *MemoryBlobStore) Put(ctx context.Context, data []byte, meta channel.BlobMeta) (channel.Blob, error) {
	if err := ctx.Err(); err != nil {
		return channel.Blob{}, err
	}
	if m.maxBlob > 0 && int64(len(data)) > m.maxBlob {
		return channel.Blob{}, fmt.Errorf("blob exceeds %d bytes", m.maxBlob)
	}
	mime := meta.MIME
	if mime == "" {
		mime = "application/octet-stream"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked()
	if m.maxTotal > 0 && m.total+int64(len(data)) > m.maxTotal {
		return channel.Blob{}, fmt.Errorf("blob storage is full")
	}
	blob := channel.Blob{
		ID:        randomID("blob_", 16),
		Name:      meta.Name,
		MIME:      mime,
		Size:      int64(len(data)),
		ExpiresAt: m.now().Add(m.ttl),
	}
	m.blobs[blob.ID] = memoryBlob{blob: blob, data: data}
	m.total += blob.Size
	return blob, nil
}

func (m *MemoryBlobStore) Read(ctx context.Context, id string) (channel.Blob, []byte, error) {
	if err := ctx.Err(); err != nil {
		return channel.Blob{}, nil, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	stored, ok := m.blobs[id]
	if !ok {
		return channel.Blob{}, nil, fmt.Errorf("%w: blob %q", channel.ErrNotFound, id)
	}
	if stored.blob.Expired(m.now()) {
		delete(m.blobs, id)
		m.total -= stored.blob.Size
		return channel.Blob{}, nil, fmt.Errorf("%w: blob %q", channel.ErrExpired, id)
	}
	return stored.blob, stored.data, nil
}

func (m *MemoryBlobStore) pruneLocked() {
	now := m.now()
	for id, stored := range m.blobs {
		if stored.blob.Expired(now) {
			delete(m.blobs, id)
			m.total -= stored.blob.Size
		}
	}
}
