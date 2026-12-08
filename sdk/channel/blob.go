package channel

import (
	"context"
	"io"
	"time"
)

// Blob is one staged media object. Adapters and the host pass blob IDs instead
// of private URLs or platform-specific file identifiers.
type Blob struct {
	ID        string
	Name      string
	MIME      string
	Size      int64
	ExpiresAt time.Time
}

// Expired reports whether the blob is past its retention time. A zero
// ExpiresAt means the blob is permanent.
func (b Blob) Expired(now time.Time) bool {
	return !b.ExpiresAt.IsZero() && !now.Before(b.ExpiresAt)
}

// BlobMeta describes one upload. TTL zero means the blob is kept until the host
// removes it; a positive TTL creates a short-lived staging entry.
type BlobMeta struct {
	Name string
	MIME string
	TTL  time.Duration
}

// BlobStore is the platform media boundary. Adapters stage inbound bytes here
// and resolve outbound blob IDs through the same interface.
type BlobStore interface {
	Put(ctx context.Context, data []byte, meta BlobMeta) (Blob, error)
	Open(ctx context.Context, id string) (io.ReadCloser, error)
}

// BlobPromoter is implemented by stores that can turn a staged blob into a
// permanent one. The engine calls it before persisting a message, so an
// extension's short-lived upload does not expire under an archived message.
type BlobPromoter interface {
	Promote(ctx context.Context, id string) (Blob, error)
}
