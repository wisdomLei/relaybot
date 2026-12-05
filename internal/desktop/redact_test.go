package desktop

import (
	"fmt"
	"strings"
	"testing"
)

func TestRedactURLRemovesQueryAndFragment(t *testing.T) {
	raw := "http://127.0.0.1:4321/setup?token=tokenvalue123"
	redacted := redactURL(raw)
	if strings.Contains(redacted, "tokenvalue123") || strings.Contains(redacted, "token=") ||
		strings.Contains(redacted, "fragment") || strings.Contains(redacted, "?") {
		t.Fatalf("redactURL leaked secret data: %q", redacted)
	}
	if redacted != "http://127.0.0.1:4321/setup" {
		t.Fatalf("redacted = %q", redacted)
	}
	if got := redactURL(""); got != "" {
		t.Fatalf("redactURL(empty) = %q", got)
	}
	if got := redactURL("::::"); got != "<redacted-url>" {
		t.Fatalf("redactURL(invalid) = %q", got)
	}
}

func TestRedactedErrorReplacesTokenisedURL(t *testing.T) {
	target := "http://127.0.0.1:4321/?token=secret-token"
	err := fmt.Errorf("open failed for %s", target)
	message := redactedError(err, target)
	if strings.Contains(message, "secret-token") || strings.Contains(message, "token=") {
		t.Fatalf("redactedError leaked token: %q", message)
	}
	if !strings.Contains(message, "open failed") {
		t.Fatalf("redactedError lost context: %q", message)
	}
}

func TestBootstrapBaseURLDoesNotContainToken(t *testing.T) {
	root := t.TempDir()
	bootstrap, err := NewBootstrap(BootstrapOptions{
		Root: root, Layout: LayoutFor(root, DefaultConfig()), Config: DefaultConfig(),
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Close()
	token := bootstrapToken(t, bootstrap)
	if token == "" {
		t.Fatal("bootstrap URL has no token")
	}
	if strings.Contains(bootstrap.BaseURL(), "token") ||
		strings.Contains(bootstrap.BaseURL(), token) {
		t.Fatalf("BaseURL leaked the token: %q", bootstrap.BaseURL())
	}
	if strings.Contains(bootstrap.Listen(), "?") {
		t.Fatalf("Listen is not a bare address: %q", bootstrap.Listen())
	}
	if !strings.Contains(bootstrap.URL(), "token=") {
		t.Fatalf("browser URL should keep the token: %q", bootstrap.URL())
	}
}
