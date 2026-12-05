package desktop

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// randomToken returns a cryptographically random hex token.
func randomToken(digits int) (string, error) {
	if digits <= 0 {
		return "", fmt.Errorf("token length must be positive")
	}
	buffer := make([]byte, digits)
	if _, err := rand.Read(buffer); err != nil {
		return "", fmt.Errorf("generate token: %w", err)
	}
	return hex.EncodeToString(buffer), nil
}
