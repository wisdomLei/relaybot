package desktop

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func rawBase(t *testing.T, rawURL string) string {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatalf("parse URL: %v", err)
	}
	return parsed.Scheme + "://" + parsed.Host
}

func bootstrapBase(t *testing.T, bootstrap *Bootstrap) string {
	t.Helper()
	return rawBase(t, bootstrap.URL())
}

func bootstrapToken(t *testing.T, bootstrap *Bootstrap) string {
	t.Helper()
	parsed, err := url.Parse(bootstrap.URL())
	if err != nil {
		t.Fatalf("parse bootstrap URL: %v", err)
	}
	return parsed.Query().Get("token")
}

func noRedirectClient() *http.Client {
	return &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func TestBootstrapPreselectsAutoWhenConfiguredPortIsBusy(t *testing.T) {
	occupied, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer occupied.Close()

	root := t.TempDir()
	cfg := DefaultConfig()
	cfg.Listen = occupied.Addr().String()
	layout := LayoutFor(root, cfg)
	bootstrap, err := NewBootstrap(BootstrapOptions{
		Root: root, Layout: layout, Config: cfg, Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewBootstrap: %v", err)
	}
	defer bootstrap.Close()

	response, err := noRedirectClient().Get(bootstrap.URL())
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	body, _ := io.ReadAll(response.Body)
	page := string(body)
	if !strings.Contains(page, `value="auto" checked`) {
		t.Fatalf("busy port did not preselect auto mode: %s", page)
	}
	if !strings.Contains(page, "已被占用") {
		t.Fatalf("busy port hint missing: %s", page)
	}
}

func TestBootstrapWritesConfigAndRedirects(t *testing.T) {
	root := t.TempDir()
	layout := LayoutFor(root, DefaultConfig())
	bootstrap, err := NewBootstrap(BootstrapOptions{
		Root: root, Layout: layout, Config: DefaultConfig(), Logger: discardLogger(),
	})
	if err != nil {
		t.Fatalf("NewBootstrap: %v", err)
	}
	defer bootstrap.Close()
	client := noRedirectClient()
	base := bootstrapBase(t, bootstrap)
	token := bootstrapToken(t, bootstrap)

	response, err := client.Get(base + "/?token=wrong")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("wrong token status = %d", response.StatusCode)
	}

	response, err = client.Get(bootstrap.URL())
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "RelayBot 初始化") {
		t.Fatalf("GET page = %d: %s", response.StatusCode, body)
	}

	dataDir := filepath.Join(root, "mydata")
	form := url.Values{
		"token":    {token},
		"mode":     {"fixed"},
		"port":     {"8123"},
		"data_dir": {dataDir},
	}
	type result struct {
		response *http.Response
		err      error
	}
	posted := make(chan result, 1)
	go func() {
		response, err := client.PostForm(base+"/", form)
		posted <- result{response: response, err: err}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg, err := bootstrap.WaitSubmitted(ctx)
	if err != nil {
		t.Fatalf("WaitSubmitted: %v", err)
	}
	if cfg.Listen != "127.0.0.1:8123" {
		t.Fatalf("listen = %q", cfg.Listen)
	}
	if cfg.DataDir != "mydata" {
		t.Fatalf("data_dir = %q", cfg.DataDir)
	}
	if info, err := os.Stat(dataDir); err != nil || !info.IsDir() {
		t.Fatalf("data dir was not created: %v", err)
	}
	saved, exists, err := LoadConfig(root)
	if err != nil || !exists {
		t.Fatalf("LoadConfig = %+v, %v, %v", saved, exists, err)
	}
	if saved.Listen != cfg.Listen || saved.DataDir != cfg.DataDir {
		t.Fatalf("saved config = %+v", saved)
	}

	bootstrap.Ready("http://127.0.0.1:8123/panel", nil)
	select {
	case outcome := <-posted:
		if outcome.err != nil {
			t.Fatalf("POST: %v", outcome.err)
		}
		defer outcome.response.Body.Close()
		if outcome.response.StatusCode != http.StatusSeeOther {
			t.Fatalf("POST status = %d, want 303", outcome.response.StatusCode)
		}
		if location := outcome.response.Header.Get("Location"); location != "http://127.0.0.1:8123/panel" {
			t.Fatalf("Location = %q", location)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("POST did not return after Ready")
	}

	response, err = client.Get(bootstrap.URL())
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusGone {
		t.Fatalf("second GET status = %d, want 410", response.StatusCode)
	}
}

func TestBootstrapAutoListen(t *testing.T) {
	root := t.TempDir()
	bootstrap, err := NewBootstrap(BootstrapOptions{
		Root: root, Layout: LayoutFor(root, DefaultConfig()), Config: DefaultConfig(),
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Close()
	client := noRedirectClient()
	base := bootstrapBase(t, bootstrap)
	form := url.Values{
		"token":    {bootstrapToken(t, bootstrap)},
		"mode":     {"auto"},
		"port":     {"8090"},
		"data_dir": {"data"},
	}
	go func() { _, _ = client.PostForm(base+"/", form) }()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	cfg, err := bootstrap.WaitSubmitted(ctx)
	if err != nil {
		t.Fatalf("WaitSubmitted: %v", err)
	}
	if cfg.Listen != ListenAuto {
		t.Fatalf("listen = %q, want auto", cfg.Listen)
	}
	bootstrap.Ready("http://127.0.0.1:8090/", nil)
}

func TestBootstrapRejectsInvalidPortWithoutWriting(t *testing.T) {
	root := t.TempDir()
	bootstrap, err := NewBootstrap(BootstrapOptions{
		Root: root, Layout: LayoutFor(root, DefaultConfig()), Config: DefaultConfig(),
		Logger: discardLogger(),
	})
	if err != nil {
		t.Fatal(err)
	}
	defer bootstrap.Close()
	client := noRedirectClient()
	form := url.Values{
		"token":    {bootstrapToken(t, bootstrap)},
		"mode":     {"fixed"},
		"port":     {"0"},
		"data_dir": {filepath.Join(root, "data")},
	}
	response, err := client.PostForm(bootstrapBase(t, bootstrap)+"/", form)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "端口必须") {
		t.Fatalf("POST = %d: %s", response.StatusCode, body)
	}
	select {
	case cfg := <-bootstrap.submitted:
		t.Fatalf("invalid form submitted config: %+v", cfg)
	default:
	}
	if _, err := os.Stat(filepath.Join(root, ConfigFileName)); !os.IsNotExist(err) {
		t.Fatalf("invalid form wrote relaybot.json: %v", err)
	}
}

func TestPortSettingsSavesAndPreservesDataDir(t *testing.T) {
	root := t.TempDir()
	cfg := Config{DataDir: "custom-data", Listen: "127.0.0.1:8090", LogDir: "logs"}
	if err := SaveConfig(root, cfg); err != nil {
		t.Fatal(err)
	}
	var saved string
	settings, err := StartPortSettings(PortSettingsOptions{
		Root: root, Config: cfg, Layout: LayoutFor(root, cfg), Logger: discardLogger(),
		OnSave: func(listen string) error {
			saved = listen
			return SaveConfig(root, Config{DataDir: cfg.DataDir, Listen: listen, LogDir: cfg.LogDir})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer settings.Close()
	client := noRedirectClient()
	base := rawBase(t, settings.URL())
	parsed, _ := url.Parse(settings.URL())
	form := url.Values{
		"token": {parsed.Query().Get("token")},
		"mode":  {"fixed"},
		"port":  {"8199"},
	}
	response, err := client.PostForm(base+"/", form)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusOK || !strings.Contains(string(body), "已保存") {
		t.Fatalf("POST = %d: %s", response.StatusCode, body)
	}
	if saved != "127.0.0.1:8199" {
		t.Fatalf("OnSave listen = %q", saved)
	}
	loaded, _, err := LoadConfig(root)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Listen != "127.0.0.1:8199" || loaded.DataDir != "custom-data" {
		t.Fatalf("saved config = %+v", loaded)
	}
}

func TestPortSettingsTokenGuard(t *testing.T) {
	root := t.TempDir()
	settings, err := StartPortSettings(PortSettingsOptions{
		Root: root, Config: DefaultConfig(), Layout: LayoutFor(root, DefaultConfig()),
		Logger: discardLogger(), OnSave: func(string) error { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	defer settings.Close()
	response, err := http.Get(rawBase(t, settings.URL()) + "/?token=wrong")
	if err != nil {
		t.Fatal(err)
	}
	_ = response.Body.Close()
	if response.StatusCode != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.StatusCode)
	}
}
