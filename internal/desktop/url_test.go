package desktop

import (
	"net/url"
	"path/filepath"
	"strings"
	"testing"
)

func TestPanelURL(t *testing.T) {
	cases := map[string]string{
		"127.0.0.1:8090": "http://127.0.0.1:8090",
		"localhost:8091": "http://localhost:8091",
		"0.0.0.0:8092":   "http://127.0.0.1:8092",
		"[::1]:8093":     "http://[::1]:8093",
	}
	for listen, want := range cases {
		got, err := PanelURL(listen)
		if err != nil {
			t.Errorf("PanelURL(%q): %v", listen, err)
			continue
		}
		if got != want {
			t.Errorf("PanelURL(%q) = %q, want %q", listen, got, want)
		}
	}
	if _, err := PanelURL("auto"); err == nil {
		t.Error("PanelURL(auto) should fail before the host resolves the port")
	}
	if _, err := PanelURL("0.0.0.0:1"); err != nil {
		t.Fatalf("PanelURL wildcard failed: %v", err)
	}
}

func TestSetupURLTokenEscaping(t *testing.T) {
	layout := LayoutFor(t.TempDir(), DefaultConfig())
	token := "abc 123&x/y"
	if err := writeFileAtomic(layout.SetupTokenPath, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := SetupURL(layout, "127.0.0.1:8090")
	if err != nil {
		t.Fatalf("SetupURL: %v", err)
	}
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	if parsed.Path != "/setup" {
		t.Fatalf("path = %q", parsed.Path)
	}
	if parsed.Query().Get("token") != token {
		t.Fatalf("token = %q, want %q", parsed.Query().Get("token"), token)
	}
	if strings.Contains(target, "&x") {
		t.Fatalf("token was not URL-encoded: %s", target)
	}
}

func TestStartURLChoosesSetupOnlyWhenRequired(t *testing.T) {
	root := t.TempDir()
	layout := LayoutFor(root, DefaultConfig())
	runtime := Runtime{Listen: "127.0.0.1:8090", SetupRequired: false}
	target, err := StartURL(layout, runtime)
	if err != nil {
		t.Fatalf("StartURL: %v", err)
	}
	if target != "http://127.0.0.1:8090/" {
		t.Fatalf("target = %q", target)
	}

	runtime.SetupRequired = true
	if _, err := StartURL(layout, runtime); err == nil {
		t.Fatal("StartURL should fail without a setup token file")
	}
	if err := writeFileAtomic(layout.SetupTokenPath, []byte("tok\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err = StartURL(layout, runtime)
	if err != nil {
		t.Fatalf("StartURL with token: %v", err)
	}
	if !strings.HasSuffix(target, "/setup?token=tok") {
		t.Fatalf("target = %q", target)
	}
	if filepath.Base(layout.SetupTokenPath) != "setup-token.txt" {
		t.Fatalf("unexpected setup token path %s", layout.SetupTokenPath)
	}
}

func TestListenPortAndFromPort(t *testing.T) {
	port, err := ListenPort("127.0.0.1:8123")
	if err != nil || port != 8123 {
		t.Fatalf("ListenPort = %d, %v", port, err)
	}
	listen, err := ListenFromPort(8124)
	if err != nil || listen != "127.0.0.1:8124" {
		t.Fatalf("ListenFromPort = %q, %v", listen, err)
	}
	if _, err := ListenFromPort(0); err == nil {
		t.Fatal("ListenFromPort(0) should fail")
	}
	if _, err := ListenPort("auto"); err == nil {
		t.Fatal("ListenPort(auto) should fail")
	}
}
