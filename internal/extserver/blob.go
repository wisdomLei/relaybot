package extserver

import (
	"fmt"
	"sync"
	"time"

	"relaybot/channel"
)

// Blob is one staged media file. Extensions use blob IDs instead of asking the
// host to reach a URL that may be behind NAT.
type Blob struct {
	ID        string
	Size      int64
	MediaType string
	ExpiresAt time.Time
}

type BlobStore interface {
	Put(data []byte, mediaType string) (Blob, error)
	Get(id string) (Blob, []byte, error)
}

type memoryBlob struct {
	Blob
	data []byte
}

// MemoryBlobStore is the default staging store. It is deliberately bounded and
// short-lived: media is downloaded by the peer within the TTL, not archived.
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

func (m *MemoryBlobStore) Put(data []byte, mediaType string) (Blob, error) {
	if int64(len(data)) > m.maxBlob {
		return Blob{}, fmt.Errorf("blob exceeds %d bytes", m.maxBlob)
	}
	if mediaType == "" {
		mediaType = "application/octet-stream"
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.pruneLocked()
	if m.total+int64(len(data)) > m.maxTotal {
		return Blob{}, fmt.Errorf("blob storage is full")
	}
	blob := Blob{
		ID:        randomID("blob_", 16),
		Size:      int64(len(data)),
		MediaType: mediaType,
		ExpiresAt: m.now().Add(m.ttl),
	}
	m.blobs[blob.ID] = memoryBlob{Blob: blob, data: data}
	m.total += blob.Size
	return blob, nil
}

func (m *MemoryBlobStore) Get(id string) (Blob, []byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	stored, ok := m.blobs[id]
	if !ok {
		return Blob{}, nil, fmt.Errorf("%w: blob %q", channel.ErrNotFound, id)
	}
	if !m.now().Before(stored.ExpiresAt) {
		delete(m.blobs, id)
		m.total -= stored.Size
		return Blob{}, nil, fmt.Errorf("%w: blob %q", channel.ErrExpired, id)
	}
	return stored.Blob, stored.data, nil
}

func (m *MemoryBlobStore) pruneLocked() {
	now := m.now()
	for id, stored := range m.blobs {
		if !now.Before(stored.ExpiresAt) {
			delete(m.blobs, id)
			m.total -= stored.Size
		}
	}
}
