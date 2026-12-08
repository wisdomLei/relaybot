package app

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/pluginrunner"
)

var csrfField = regexp.MustCompile(`name="csrf" value="([^"]+)"`)

// helloPluginFiles is a minimal script plugin: one echo tool, no trigger, no
// permissions. It exercises the same install → runner → extension
// registration path a real package takes.
var helloPluginFiles = map[string]string{
	"plugin.json": `{
  "id": "hello",
  "version": "0.1.0",
  "displayName": "Hello",
  "entry": "main.js",
  "runtime": "script",
  "engine": "js",
  "manifest": {
    "protocol": "relaybot.ext/v1",
    "kind": "plugin",
    "id": "hello",
    "version": "0.1.0",
    "displayName": "Hello",
    "tools": [
      {
        "name": "echo",
        "description": "Echo one text argument",
        "inputSchema": {
          "type": "object",
          "properties": {"text": {"type": "string"}},
          "required": ["text"]
        }
      }
    ]
  }
}
`,
	"main.js": `relaybot.onTool = (name, args) => {
  if (name !== "echo") throw new Error("unknown tool: " + name);
  return { structured: { echo: args.text } };
};
`,
}

// TestAdminToolInvokeAgainstRealHost is the T-008 end-to-end check: a real
// host process (RunHost) with a real runner HTTP endpoint installs the hello
// script plugin through the panel, starts it, and calls its tool through
// POST /api/plugins/{id}/tools/{name}/invoke with an admin session and the
// CSRF token in X-CSRF-Token. It asserts the ToolCallResult payload and the
// tool.call audit row.
func TestAdminToolInvokeAgainstRealHost(t *testing.T) {
	for _, key := range []string{
		"RELAYBOT_CONFIG",
		"RELAYBOT_DATA_DIR",
		"RELAYBOT_LISTEN",
		"RELAYBOT_LOG_DIR",
		"RELAYBOT_EXT_LISTEN",
		"RELAYBOT_EXT_TOKEN",
		"RELAYBOT_PUBLIC_URL",
		"RELAYBOT_PLUGIN_RUNNER_URL",
		"RELAYBOT_PLUGIN_RUNNER_TOKEN",
		"RELAYBOT_PACKAGE_ROOT",
		"RELAYBOT_PLUGIN_PACKAGES_DIR",
		"RELAYBOT_RUNNER_LISTEN",
		"RELAYBOT_RUNNER_TOKEN",
	} {
		t.Setenv(key, "")
	}
	root := t.TempDir()
	cfg, err := config.LoadWith(config.LoadOptions{Root: root})
	if err != nil {
		t.Fatalf("load config: %v", err)
	}
	cfg.ListenAddr = "127.0.0.1:0"

	// The runner runs in this test process, but the host talks to it exactly
	// the way it talks to a real runner: over HTTP, with the bearer token.
	logsDir := filepath.Join(cfg.DataDir, "logs", "plugins")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	const runnerToken = "test-runner-token-0123456789abcdef"
	supervisor := pluginrunner.NewSupervisor(cfg.PluginPackagesDir, logsDir, runnerToken,
		slog.New(slog.NewTextHandler(io.Discard, nil)))
	supervisor.SetScriptDataRoot(filepath.Join(cfg.DataDir, "plugins"))
	runnerServer := httptest.NewServer(supervisor.Handler())
	defer runnerServer.Close()
	cfg.PluginRunnerURL = runnerServer.URL
	cfg.PluginRunnerToken = runnerToken

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- RunHost(ctx, cfg) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-done:
		case <-time.After(15 * time.Second):
		}
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer stopCancel()
		_, _ = supervisor.Stop(stopCtx, "hello")
	})

	info := waitRuntimeInfo(t, filepath.Join(cfg.DataDir, "runtime.json"))
	client := newE2EClient(t)
	base := "http://" + info.Listen
	waitHealthy(t, client, info.Listen)

	// First-run setup creates the administrator and the session cookie.
	setupToken, err := os.ReadFile(cfg.SetupTokenPath)
	if err != nil {
		t.Fatalf("read setup token: %v", err)
	}
	form := url.Values{
		"token":    {strings.TrimSpace(string(setupToken))},
		"username": {"e2eadmin"},
		"password": {"test-e2e-pass"},
		"confirm":  {"test-e2e-pass"},
	}
	response := postForm(t, client, base+"/setup", form, nil)
	_ = response.Body.Close()
	if response.StatusCode != http.StatusSeeOther ||
		strings.Contains(response.Header.Get("Location"), "err=") {
		t.Fatalf("setup status = %d location = %s",
			response.StatusCode, response.Header.Get("Location"))
	}

	csrf := fetchCSRF(t, client, base+"/plugins")
	installPlugin(t, client, base, csrf, helloPluginFiles)
	response = postForm(t, client, base+"/plugins/hello/start", url.Values{"csrf": {csrf}}, nil)
	_ = response.Body.Close()

	// The script registers over the extension protocol after the runner starts
	// it; until then the endpoint reports the plugin as offline.
	deadline := time.Now().Add(20 * time.Second)
	var payload map[string]any
	for {
		response, body := invokeTool(t, client, base, csrf, `{"arguments":{"text":"hi"}}`)
		if response.StatusCode == http.StatusOK {
			if err := json.Unmarshal(body, &payload); err != nil {
				t.Fatalf("decode invoke response: %v", err)
			}
			break
		}
		if response.StatusCode != http.StatusServiceUnavailable || time.Now().After(deadline) {
			t.Fatalf("invoke status = %d body = %s", response.StatusCode, body)
		}
		time.Sleep(100 * time.Millisecond)
	}
	if ok, _ := payload["ok"].(bool); !ok {
		t.Fatalf("invoke payload = %s", payload)
	}
	result, _ := payload["result"].(map[string]any)
	structured, _ := result["structured"].(map[string]any)
	if structured["echo"] != "hi" {
		t.Fatalf("result = %#v", payload)
	}

	// The plugin page renders the live tool together with its inputSchema for
	// the admin invoke editor; the page script posts to the same endpoint.
	response, err = client.Get(base + "/plugins")
	if err != nil {
		t.Fatalf("read plugins page: %v", err)
	}
	pageBody, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	for _, want := range []string{
		`data-tool-plugin="hello"`, `data-tool-name="echo"`, "data-tool-run",
		"/assets/tools.js", `data-tool-schema="{&#34;type&#34;:&#34;object&#34;`,
	} {
		if !strings.Contains(string(pageBody), want) {
			t.Fatalf("plugins page missing %q: %s", want, truncateText(string(pageBody), 400))
		}
	}

	// The existing tool.call audit path records the admin caller and the
	// subject, never the argument value.
	response, err = client.Get(base + "/audit?action=tool.call")
	if err != nil {
		t.Fatalf("read audit: %v", err)
	}
	auditBody, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	if !strings.Contains(string(auditBody), "hello.echo") ||
		!strings.Contains(string(auditBody), "admin:e2eadmin") {
		t.Fatalf("audit page has no tool.call row: %s", truncateText(string(auditBody), 400))
	}
	if strings.Contains(string(auditBody), `"hi"`) {
		t.Fatal("audit page contains the tool argument value")
	}
}

func newE2EClient(t *testing.T) *http.Client {
	t.Helper()
	jar, err := cookiejar.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Client{
		Timeout:   15 * time.Second,
		Jar:       jar,
		Transport: &http.Transport{Proxy: nil},
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
}

func postForm(t *testing.T, client *http.Client, target string, form url.Values,
	headers map[string]string) *http.Response {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost, target, strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for key, value := range headers {
		request.Header.Set(key, value)
	}
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("post %s: %v", target, err)
	}
	return response
}

func fetchCSRF(t *testing.T, client *http.Client, target string) string {
	t.Helper()
	response, err := client.Get(target)
	if err != nil {
		t.Fatalf("get %s: %v", target, err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	match := csrfField.FindSubmatch(body)
	if match == nil {
		t.Fatalf("no csrf field in %s", target)
	}
	return string(match[1])
}

// installPlugin uploads one zip package through the panel's multipart install
// endpoint, the same path an administrator uses.
func installPlugin(t *testing.T, client *http.Client, base, csrf string, files map[string]string) {
	t.Helper()
	var archive bytes.Buffer
	writer := zip.NewWriter(&archive)
	for name, content := range files {
		entry, err := writer.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := entry.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}

	var body bytes.Buffer
	form := multipart.NewWriter(&body)
	if err := form.WriteField("csrf", csrf); err != nil {
		t.Fatal(err)
	}
	part, err := form.CreateFormFile("package", "hello-0.1.0.zip")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(archive.Bytes()); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}

	request, err := http.NewRequest(http.MethodPost, base+"/plugins/install", &body)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", form.FormDataContentType())
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("install plugin: %v", err)
	}
	responseBody, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	location := response.Header.Get("Location")
	if response.StatusCode != http.StatusSeeOther || strings.Contains(location, "err=") {
		t.Fatalf("install status = %d location = %s body = %s",
			response.StatusCode, location, truncateText(string(responseBody), 400))
	}
}

func invokeTool(t *testing.T, client *http.Client, base, csrf, body string) (*http.Response, []byte) {
	t.Helper()
	request, err := http.NewRequest(http.MethodPost,
		base+"/api/plugins/hello/tools/echo/invoke", strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", csrf)
	response, err := client.Do(request)
	if err != nil {
		t.Fatalf("invoke tool: %v", err)
	}
	payload, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	return response, payload
}

func truncateText(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:limit] + "…"
}
