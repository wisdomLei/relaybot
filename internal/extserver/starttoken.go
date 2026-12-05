package extserver

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// startToken is a short-lived, single-use registration credential issued right
// before the runner starts one installed plugin. It replaces sharing the
// long-lived bootstrap token with every child process.
type startToken struct {
	pluginID string
	expires  time.Time
}

// IssueStartToken creates a credential bound to one plugin id. The plugin gets
// it through its environment; it can register once before the TTL expires.
func (s *Server) IssueStartToken(pluginID string, ttl time.Duration) (string, error) {
	pluginID = strings.TrimSpace(pluginID)
	if pluginID == "" {
		return "", errors.New("extserver: plugin id is required")
	}
	if ttl <= 0 {
		ttl = 2 * time.Minute
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	s.mu.Lock()
	if s.startTokens == nil {
		s.startTokens = make(map[string]startToken)
	}
	now := time.Now()
	for existing, entry := range s.startTokens {
		if now.After(entry.expires) {
			delete(s.startTokens, existing)
		}
	}
	s.startTokens[token] = startToken{pluginID: pluginID, expires: now.Add(ttl)}
	s.mu.Unlock()
	return token, nil
}

func (s *Server) validStartToken(token, pluginID string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	entry, ok := s.startTokens[token]
	if !ok || time.Now().After(entry.expires) || entry.pluginID != pluginID {
		return false
	}
	return true
}

// consumeStartToken removes a used credential. Registration succeeds before
// this runs, so a failed attempt can be retried within the TTL.
func (s *Server) consumeStartToken(token string) {
	s.mu.Lock()
	delete(s.startTokens, token)
	s.mu.Unlock()
}

func constantTimeEqual(left, right string) bool {
	return subtle.ConstantTimeCompare([]byte(left), []byte(right)) == 1
}
