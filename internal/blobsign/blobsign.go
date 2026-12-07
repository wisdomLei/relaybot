// Package blobsign issues and verifies short-lived signatures for plugin blob
// downloads.
//
// A plugin session may not read a blob with only its bearer token: the token
// belongs to the session, not to the blob. Instead the host returns a
// downloadUrl from media.read after it has authorized the message and its
// conversation. The signature binds the blob, the plugin, the authorized
// conversation and an expiry, so a URL cannot be replayed for another blob,
// another plugin or another conversation, and it stops working quickly.
//
// The host generates one random key per process and shares the same Signer
// value with the plugin runtime (which signs) and the extension server (which
// verifies). Restarting the host invalidates outstanding URLs, which is
// acceptable for a short-lived download link.
package blobsign

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"
)

// DefaultTTL is how long a signed download URL stays valid.
const DefaultTTL = 5 * time.Minute

// Signer signs and verifies download URLs with one HMAC key.
type Signer struct {
	key []byte
	ttl time.Duration
	now func() time.Time
}

// NewSigner builds a signer over key. A non-positive ttl falls back to
// DefaultTTL.
func NewSigner(key []byte, ttl time.Duration) (*Signer, error) {
	return NewSignerWithClock(key, ttl, time.Now)
}

// NewSignerWithClock is NewSigner with an injectable clock. Tests use it to
// move past an expiry without sleeping.
func NewSignerWithClock(key []byte, ttl time.Duration, now func() time.Time) (*Signer, error) {
	if len(key) == 0 {
		return nil, errors.New("blobsign: key is empty")
	}
	if ttl <= 0 {
		ttl = DefaultTTL
	}
	if now == nil {
		now = time.Now
	}
	return &Signer{key: append([]byte(nil), key...), ttl: ttl, now: now}, nil
}

// GenerateKey returns a fresh 32-byte HMAC key.
func GenerateKey() ([]byte, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, fmt.Errorf("blobsign: generate key: %w", err)
	}
	return key, nil
}

// TTL reports the lifetime applied by Sign.
func (s *Signer) TTL() time.Duration { return s.ttl }

// Sign returns the absolute expiry (Unix seconds) and hex HMAC for one
// download. The signature covers the blob ID, plugin ID, conversation ID and
// expiry.
func (s *Signer) Sign(blobID, pluginID, conversationID string) (int64, string) {
	expiry := s.now().Add(s.ttl).Unix()
	mac := hmac.New(sha256.New, s.key)
	mac.Write(canonical(blobID, pluginID, conversationID, expiry))
	return expiry, hex.EncodeToString(mac.Sum(nil))
}

// Verify reports whether sig is a valid, unexpired signature for the tuple.
// A nil signer or an empty signature always fails.
func (s *Signer) Verify(blobID, pluginID, conversationID string, expiry int64, sig string) bool {
	if s == nil || expiry <= 0 || sig == "" {
		return false
	}
	if !s.now().Before(time.Unix(expiry, 0)) {
		return false
	}
	provided, err := hex.DecodeString(sig)
	if err != nil {
		return false
	}
	mac := hmac.New(sha256.New, s.key)
	mac.Write(canonical(blobID, pluginID, conversationID, expiry))
	return hmac.Equal(provided, mac.Sum(nil))
}

// canonical length-prefixes each variable-length field so a separator inside a
// conversation ID cannot shift the boundary between fields.
func canonical(blobID, pluginID, conversationID string, expiry int64) []byte {
	var builder strings.Builder
	for _, part := range []string{blobID, pluginID, conversationID} {
		builder.WriteString(strconv.Itoa(len(part)))
		builder.WriteByte(':')
		builder.WriteString(part)
		builder.WriteByte('|')
	}
	builder.WriteString(strconv.FormatInt(expiry, 10))
	return []byte(builder.String())
}
