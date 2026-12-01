package devhost

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"relaybot/adapters/golemplugin/devbridge/protocol"
)

func TestLoadManifestAndPathEscape(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "echo.exe"), []byte("stub"), 0o600); err != nil {
		t.Fatal(err)
	}
	writeManifest(t, dir, `{"id":"echo","name":"Echo","version":"1.0.0","executable":"echo.exe","keywords":[{"keyword":"echo","aliases":["回显"]}]}`)
	manifest, err := LoadManifest(dir, "")
	if err != nil {
		t.Fatalf("load manifest: %v", err)
	}
	if manifest.ID != "echo" || manifest.Executable != filepath.Join(dir, "echo.exe") {
		t.Fatalf("manifest mismatch: %+v", manifest)
	}
	keywords := manifestKeywords(manifest)
	if len(keywords) != 1 || keywords[0].Keyword != "echo" || keywords[0].Aliases[0] != "回显" {
		t.Fatalf("keywords mismatch: %+v", keywords)
	}

	writeManifest(t, dir, `{"id":"echo","name":"Echo","executable":"../escape.exe"}`)
	if _, err := LoadManifest(dir, ""); err == nil {
		t.Fatal("expected path escape rejection")
	}
	writeManifest(t, dir, `{"id":"echo","name":"Echo","executable":"missing.exe"}`)
	if _, err := LoadManifest(dir, ""); err == nil {
		t.Fatal("expected missing executable rejection")
	}
}

func writeManifest(t *testing.T, dir, value string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "plugin.json"), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestFileConfigRoundTrip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "config.toml")
	config := &FileConfig{Path: path}
	value, err := config.Read(context.Background())
	if err != nil {
		t.Fatalf("read missing: %v", err)
	}
	if len(value) != 0 {
		t.Fatalf("missing config returned %q", value)
	}
	if err := config.Save(context.Background(), []byte("key = \"value\"\n")); err != nil {
		t.Fatalf("save: %v", err)
	}
	value, err = config.Read(context.Background())
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(value) != "key = \"value\"\n" {
		t.Fatalf("config = %q", value)
	}
	if err := config.Save(context.Background(), nil); err == nil {
		t.Fatal("empty config should be rejected")
	}
}

func TestScrubbedEnvironmentHidesToken(t *testing.T) {
	t.Setenv("RELAYBOT_DEV_TOKEN", "secret-token")
	t.Setenv("RELAYBOT_DEV_TOKEN_FILE", "secret-file")
	t.Setenv("SOME_SECRET_VALUE", "hidden")
	t.Setenv("PATH", "kept")
	environment := scrubbedEnvironment(`C:\tmp\plugin.lock`)
	joined := strings.Join(environment, "\n")
	for _, marker := range []string{"RELAYBOT_DEV_TOKEN=", "RELAYBOT_DEV_TOKEN_FILE=", "SOME_SECRET_VALUE=", "hidden"} {
		if strings.Contains(joined, marker) {
			t.Fatalf("scrubbed environment still contains %q", marker)
		}
	}
	if !strings.Contains(joined, "PATH=kept") {
		t.Fatal("PATH was removed from the plugin environment")
	}
	if !strings.Contains(joined, "GOLEM_PLUGIN_LOCK_PATH=") {
		t.Fatal("lock path was not added")
	}
}

func TestNormalizeServerURL(t *testing.T) {
	valid := map[string]string{
		"http://127.0.0.1:18081":  "http://127.0.0.1:18081",
		"http://localhost:18081/": "http://localhost:18081",
		"http://[::1]:18081":      "http://[::1]:18081",
	}
	for input, want := range valid {
		got, err := normalizeServerURL(input)
		if err != nil {
			t.Fatalf("%s: %v", input, err)
		}
		if got != want {
			t.Fatalf("%s normalized to %q, want %q", input, got, want)
		}
	}
	for _, input := range []string{
		"", "0.0.0.0:18081", "http://203.0.113.10:18081", "http://127.0.0.1:18081/path",
		"ftp://127.0.0.1:18081", "http://example.com:18081",
	} {
		if _, err := normalizeServerURL(input); err == nil {
			t.Fatalf("%q should be rejected", input)
		}
	}
}

func TestAPIErrorFatal(t *testing.T) {
	tests := []struct {
		status int
		code   string
		fatal  bool
	}{
		{http.StatusUnauthorized, "", true},
		{http.StatusForbidden, "not_allowlisted", true},
		{http.StatusConflict, "plugin_running_locally", true},
		{http.StatusConflict, "already_attached", false},
		{http.StatusConflict, "too_many_sessions", false},
		{http.StatusNotFound, "session_not_found", true},
		{http.StatusBadGateway, "", false},
		{http.StatusRequestTimeout, "", false},
	}
	for _, test := range tests {
		value := &APIError{Status: test.status, Code: test.code}
		if value.Fatal() != test.fatal {
			t.Fatalf("Fatal(%d, %q) = %v", test.status, test.code, value.Fatal())
		}
	}
}

func TestBridgeClientAgainstServer(t *testing.T) {
	const token = "test-token"
	frames := make(chan protocol.Frame, 4)
	resultCh := make(chan protocol.ResultRequest, 1)
	sendCh := make(chan protocol.HostInvokeRequest, 1)
	streamReady := make(chan struct{})
	var currentMu sync.Mutex
	var current protocol.RegisterRequest
	currentRequest := func() protocol.RegisterRequest {
		currentMu.Lock()
		defer currentMu.Unlock()
		return current
	}

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+token {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/v1/register":
			var request protocol.RegisterRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			currentMu.Lock()
			current = request
			currentMu.Unlock()
			writeTestJSON(w, protocol.RegisterResponse{
				SessionID: "session-1", PluginID: request.PluginID, HeartbeatSeconds: 15,
				AcceptedCapabilities: []string{"relaybot.keyword.invoke.v1"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions/session-1/stream":
			w.Header().Set("Content-Type", "text/event-stream")
			w.WriteHeader(http.StatusOK)
			if flusher, ok := w.(http.Flusher); ok {
				flusher.Flush()
			}
			close(streamReady)
			writeTestFrame(w, protocol.Frame{V: 1, Type: "heartbeat"})
			writeTestFrame(w, protocol.Frame{V: 1, Type: "invoke", RequestID: "req-1", Kind: "capability"})
			<-r.Context().Done()
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/session-1/results":
			var result protocol.ResultRequest
			if err := json.NewDecoder(r.Body).Decode(&result); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			resultCh <- result
			w.WriteHeader(http.StatusNoContent)
		case r.Method == http.MethodPost && r.URL.Path == "/v1/sessions/session-1/host/invoke":
			var request protocol.HostInvokeRequest
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			sendCh <- request
			result, err := json.Marshal(protocol.SendResultDTO{ID: 5, Outcome: 2})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			writeTestJSON(w, protocol.HostInvokeResponse{OK: true, Result: result})
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/sessions/session-1":
			w.WriteHeader(http.StatusNoContent)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	bridge, err := NewBridge(server.URL, token, nil)
	if err != nil {
		t.Fatalf("new bridge: %v", err)
	}
	register, err := bridge.Register(context.Background(), protocol.RegisterRequest{
		V: 1, PluginID: "echo", Descriptor: json.RawMessage(`{"Metadata":{"ID":"echo"}}`),
	})
	if err != nil {
		t.Fatalf("register: %v", err)
	}
	if register.SessionID != "session-1" || currentRequest().PluginID != "echo" {
		t.Fatalf("register response = %+v, request = %+v", register, currentRequest())
	}

	streamCtx, cancelStream := context.WithCancel(context.Background())
	defer cancelStream()
	streamErr := make(chan error, 1)
	go func() {
		streamErr <- bridge.Stream(streamCtx, "session-1", func(frame protocol.Frame) error {
			frames <- frame
			return nil
		})
	}()
	select {
	case <-streamReady:
	case <-time.After(2 * time.Second):
		t.Fatal("stream was not opened")
	}
	select {
	case frame := <-frames:
		if frame.Type != "heartbeat" {
			t.Fatalf("first frame = %+v", frame)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no heartbeat frame")
	}
	select {
	case frame := <-frames:
		if frame.Type != "invoke" || frame.RequestID != "req-1" {
			t.Fatalf("invoke frame = %+v", frame)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no invoke frame")
	}

	if err := bridge.PostResult(context.Background(), "session-1", protocol.ResultRequest{
		V: 1, RequestID: "req-1", Kind: "capability", OK: true,
	}); err != nil {
		t.Fatalf("post result: %v", err)
	}
	select {
	case result := <-resultCh:
		if result.RequestID != "req-1" {
			t.Fatalf("result = %+v", result)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive the result")
	}

	var send protocol.SendResultDTO
	if err := bridge.HostInvoke(context.Background(), "session-1", protocol.MethodSendText, protocol.SendTextParams{
		Target: "room@chatroom", Text: "hello", Mentions: []string{"wxid_bot"},
	}, &send); err != nil {
		t.Fatalf("send text: %v", err)
	}
	if send.ID != 5 {
		t.Fatalf("send result = %+v", send)
	}
	select {
	case request := <-sendCh:
		if request.V != protocol.Version || request.Method != protocol.MethodSendText {
			t.Fatalf("host invoke request = %+v", request)
		}
		var params protocol.SendTextParams
		if err := json.Unmarshal(request.Params, &params); err != nil {
			t.Fatalf("decode send params: %v", err)
		}
		if params.Target != "room@chatroom" || params.Text != "hello" || len(params.Mentions) != 1 {
			t.Fatalf("send params = %+v", params)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("server did not receive send_text")
	}
	if err := bridge.Close(context.Background(), "session-1"); err != nil {
		t.Fatalf("close: %v", err)
	}
	cancelStream()
	select {
	case <-streamErr:
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not stop")
	}
}

func writeTestJSON(w http.ResponseWriter, value any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(value)
}

func writeTestFrame(w http.ResponseWriter, frame protocol.Frame) {
	payload, _ := json.Marshal(frame)
	_, _ = fmt.Fprintf(w, "event: %s\ndata: %s\n\n", frame.Type, payload)
	if flusher, ok := w.(http.Flusher); ok {
		flusher.Flush()
	}
}

func TestBridgeReturnsAPIError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		_ = json.NewEncoder(w).Encode(protocol.ErrorResponse{
			Error: protocol.ErrorBody{Code: "plugin_running_locally", Message: "stop it first"},
		})
	}))
	defer server.Close()
	bridge, err := NewBridge(server.URL, "token", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = bridge.Register(context.Background(), protocol.RegisterRequest{V: 1, PluginID: "echo"})
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		t.Fatalf("got %T %v, want *APIError", err, err)
	}
	if apiErr.Code != "plugin_running_locally" || !apiErr.Fatal() {
		t.Fatalf("unexpected error: %+v", apiErr)
	}
}
