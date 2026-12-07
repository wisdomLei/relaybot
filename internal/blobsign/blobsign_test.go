package blobsign

import (
	"strings"
	"testing"
	"time"
)

func TestSignVerifyAndBinding(t *testing.T) {
	key, err := GenerateKey()
	if err != nil {
		t.Fatal(err)
	}
	signer, err := NewSigner(key, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	expiry, signature := signer.Sign("blob_abc", "historian", "wechat:default/room")
	if !signer.Verify("blob_abc", "historian", "wechat:default/room", expiry, signature) {
		t.Fatal("valid signature rejected")
	}
	cases := []struct {
		name           string
		blobID         string
		pluginID       string
		conversationID string
	}{
		{"other blob", "blob_other", "historian", "wechat:default/room"},
		{"other plugin", "blob_abc", "other", "wechat:default/room"},
		{"other conversation", "blob_abc", "historian", "wechat:default/other-room"},
	}
	for _, test := range cases {
		if signer.Verify(test.blobID, test.pluginID, test.conversationID, expiry, signature) {
			t.Errorf("%s: signature accepted", test.name)
		}
	}
	tampered := signature[:len(signature)-1] + flipHex(signature[len(signature)-1])
	if signer.Verify("blob_abc", "historian", "wechat:default/room", expiry, tampered) {
		t.Fatal("tampered signature accepted")
	}
	if signer.Verify("blob_abc", "historian", "wechat:default/room", expiry, "") {
		t.Fatal("empty signature accepted")
	}
}

func TestSignVerifyExpiry(t *testing.T) {
	key := []byte("0123456789abcdef0123456789abcdef")
	now := time.Unix(1_700_000_000, 0)
	signer, err := NewSignerWithClock(key, time.Minute, func() time.Time { return now })
	if err != nil {
		t.Fatal(err)
	}
	expiry, signature := signer.Sign("blob_abc", "historian", "conv")
	if !signer.Verify("blob_abc", "historian", "conv", expiry, signature) {
		t.Fatal("fresh signature rejected")
	}
	now = now.Add(2 * time.Minute)
	if signer.Verify("blob_abc", "historian", "conv", expiry, signature) {
		t.Fatal("expired signature accepted")
	}
}

func TestDifferentKeysDoNotVerify(t *testing.T) {
	first, err := NewSigner([]byte("key-one-key-one-key-one-key-one-11"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	second, err := NewSigner([]byte("key-two-key-two-key-two-key-two-22"), time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	expiry, signature := first.Sign("blob_abc", "historian", "conv")
	if second.Verify("blob_abc", "historian", "conv", expiry, signature) {
		t.Fatal("signature verified under a different key")
	}
}

func TestNewSignerRejectsEmptyKey(t *testing.T) {
	if _, err := NewSigner(nil, time.Minute); err == nil {
		t.Fatal("empty key accepted")
	}
}

func flipHex(value byte) string {
	if value == '0' {
		return "1"
	}
	return "0"
}

func TestCanonicalIsUnambiguous(t *testing.T) {
	// Moving a byte across a field boundary must change the signed message.
	first := string(canonical("ab", "c", "d", 1))
	second := string(canonical("a", "bc", "d", 1))
	if first == second {
		t.Fatal("canonical form is ambiguous")
	}
	if !strings.Contains(first, "|") {
		t.Fatalf("canonical = %q", first)
	}
}
