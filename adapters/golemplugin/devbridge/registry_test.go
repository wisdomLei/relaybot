package devbridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/golemwx/sdk"
	"github.com/golemwx/sdk/capability"
	"github.com/golemwx/sdk/command"
	"github.com/golemwx/sdk/contact"
	"github.com/golemwx/sdk/message"
	"github.com/golemwx/sdk/plugin"

	"relaybot/adapters/golemplugin/devbridge/protocol"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
)

type sseRecorder struct {
	header  http.Header
	mu      sync.Mutex
	pending bytes.Buffer
	frames  chan protocol.Frame
}

func newSSERecorder() *sseRecorder {
	return &sseRecorder{header: make(http.Header), frames: make(chan protocol.Frame, 32)}
}

func (r *sseRecorder) Header() http.Header { return r.header }

func (r *sseRecorder) Write(value []byte) (int, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.pending.Write(value)
	for {
		data := r.pending.Bytes()
		index := bytes.Index(data, []byte("\n\n"))
		if index < 0 {
			break
		}
		event := append([]byte(nil), data[:index]...)
		r.pending.Next(index + 2)
		if frame, ok := parseSSEEvent(event); ok {
			select {
			case r.frames <- frame:
			default:
			}
		}
	}
	return len(value), nil
}

func (r *sseRecorder) WriteHeader(int) {}
func (r *sseRecorder) Flush()          {}

func parseSSEEvent(event []byte) (protocol.Frame, bool) {
	var data []string
	for _, line := range strings.Split(string(event), "\n") {
		if strings.HasPrefix(line, "data:") {
			data = append(data, strings.TrimPrefix(strings.TrimPrefix(line, "data:"), " "))
		}
	}
	if len(data) == 0 {
		return protocol.Frame{}, false
	}
	var frame protocol.Frame
	if err := json.Unmarshal([]byte(strings.Join(data, "\n")), &frame); err != nil {
		return protocol.Frame{}, false
	}
	return frame, true
}

func readFrame(t *testing.T, recorder *sseRecorder) protocol.Frame {
	t.Helper()
	select {
	case frame := <-recorder.frames:
		return frame
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for an SSE frame")
		return protocol.Frame{}
	}
}

func discardLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

func echoDescriptor(t *testing.T, id string) json.RawMessage {
	t.Helper()
	raw, err := json.Marshal(plugin.Descriptor{
		Metadata: plugin.Metadata{ID: id, Name: "Echo", Version: "1.0.0"},
		Capabilities: []capability.Spec{
			{Name: domain.CapabilityKeyword, InputType: "application/json", OutputType: "application/json"},
		},
		Commands: command.Schema{Roots: []command.Node{{Name: "echo", Help: "repeat text"}}},
	})
	if err != nil {
		t.Fatalf("marshal descriptor: %v", err)
	}
	return raw
}

func registerEcho(t *testing.T, registry *Registry, id string) string {
	t.Helper()
	response, bridgeErr := registry.Register(context.Background(), protocol.RegisterRequest{
		V: protocol.Version, PluginID: id, Descriptor: echoDescriptor(t, id),
		HostLabel: "dev-machine", Concurrency: 2,
		Keywords: []protocol.KeywordDTO{{Keyword: "echo", Aliases: []string{"回显"}}},
	}, "127.0.0.1:50000")
	if bridgeErr != nil {
		t.Fatalf("register: %v", bridgeErr)
	}
	if response.SessionID == "" {
		t.Fatal("register returned an empty session id")
	}
	return response.SessionID
}

func attachStream(t *testing.T, registry *Registry, sessionID string) (context.CancelFunc, *sseRecorder, chan struct{}) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	recorder := newSSERecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := registry.Stream(ctx, sessionID, recorder); err != nil {
			t.Errorf("stream: %v", bridgeErrText(err))
		}
	}()
	if frame := readFrame(t, recorder); frame.Type != "heartbeat" {
		t.Fatalf("first frame type = %q, want heartbeat", frame.Type)
	}
	deadline := time.Now().Add(time.Second)
	for !registry.Attached("echo") && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if !registry.Attached("echo") {
		t.Fatal("session did not become attached")
	}
	return cancel, recorder, done
}

func bridgeErrText(err *BridgeError) string {
	if err == nil {
		return ""
	}
	return err.Code + ": " + err.Message
}

func TestRegisterValidation(t *testing.T) {
	valid := echoDescriptor(t, "echo")
	tests := []struct {
		name    string
		request protocol.RegisterRequest
		opts    Options
		code    string
		status  int
	}{
		{
			name: "version", request: protocol.RegisterRequest{V: 2, PluginID: "echo", Descriptor: valid},
			code: "unsupported_version", status: http.StatusBadRequest,
		},
		{
			name: "plugin id", request: protocol.RegisterRequest{V: 1, PluginID: "bad/id", Descriptor: valid},
			code: "invalid_plugin_id", status: http.StatusBadRequest,
		},
		{
			name:    "descriptor mismatch",
			request: protocol.RegisterRequest{V: 1, PluginID: "other", Descriptor: valid},
			code:    "plugin_id_mismatch", status: http.StatusBadRequest,
		},
		{
			name:    "allowlist",
			request: protocol.RegisterRequest{V: 1, PluginID: "echo", Descriptor: valid},
			opts:    Options{Allowlist: []string{"other"}}, code: "not_allowlisted", status: http.StatusForbidden,
		},
		{
			name:    "local conflict",
			request: protocol.RegisterRequest{V: 1, PluginID: "echo", Descriptor: valid},
			opts: Options{Conflict: func(context.Context, string) (string, error) {
				return "plugin is enabled", nil
			}}, code: "plugin_running_locally", status: http.StatusConflict,
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			test.opts.Logger = discardLogger()
			registry := NewRegistry(test.opts)
			_, err := registry.Register(context.Background(), test.request, "127.0.0.1:1")
			if err == nil {
				t.Fatal("expected an error")
			}
			if err.Code != test.code || err.Status != test.status {
				t.Fatalf("got %d %s, want %d %s", err.Status, err.Code, test.status, test.code)
			}
			if len(registry.Snapshot()) != 0 {
				t.Fatal("rejected registration left a session")
			}
		})
	}
}

func TestAIcapabilityIsRejected(t *testing.T) {
	raw, err := json.Marshal(plugin.Descriptor{
		Metadata:     plugin.Metadata{ID: "ai"},
		Capabilities: []capability.Spec{{Name: domain.CapabilityAI}},
	})
	if err != nil {
		t.Fatal(err)
	}
	registry := NewRegistry(Options{Logger: discardLogger()})
	_, bridgeErr := registry.Register(context.Background(), protocol.RegisterRequest{
		V: 1, PluginID: "ai", Descriptor: raw,
	}, "127.0.0.1:1")
	if bridgeErr == nil || bridgeErr.Code != "unsupported_capability" {
		t.Fatalf("got %v, want unsupported_capability", bridgeErr)
	}
}

func TestInvokeCapabilityRoundTrip(t *testing.T) {
	var reserved, released int
	registry := NewRegistry(Options{
		Logger: discardLogger(),
		OnReserve: func(SessionInfo) error {
			reserved++
			return nil
		},
		OnRelease: func(SessionInfo) { released++ },
	})
	sessionID := registerEcho(t, registry, "echo")
	cancel, recorder, done := attachStream(t, registry, sessionID)
	defer func() {
		cancel()
		<-done
	}()
	if reserved != 1 {
		t.Fatalf("reserved = %d, want 1", reserved)
	}

	type outcome struct {
		result pluginabi.CapabilityResult
		err    error
	}
	resultCh := make(chan outcome, 1)
	go func() {
		result, err := registry.InvokeCapability(context.Background(), "echo",
			pluginabi.CapabilityRequest{Name: domain.CapabilityKeyword, ContentType: "application/json", Payload: []byte(`{"keyword":"echo"}`)},
			2*time.Second)
		resultCh <- outcome{result: result, err: err}
	}()

	frame := readFrame(t, recorder)
	if frame.Type != "invoke" || frame.Kind != "capability" || frame.RequestID == "" {
		t.Fatalf("unexpected frame: %+v", frame)
	}
	if frame.Capability == nil || string(frame.Capability.Payload) != `{"keyword":"echo"}` {
		t.Fatalf("capability mismatch: %+v", frame.Capability)
	}
	if frame.TimeoutMS <= 0 {
		t.Fatalf("timeout_ms = %d", frame.TimeoutMS)
	}
	if err := registry.SubmitResult(context.Background(), sessionID, protocol.ResultRequest{
		V: protocol.Version, RequestID: frame.RequestID, Kind: "capability", OK: true,
		Result: &protocol.CapabilityResultDTO{ContentType: "text/plain", Payload: []byte("pong")},
	}); err != nil {
		t.Fatalf("submit result: %v", err)
	}
	select {
	case value := <-resultCh:
		if value.err != nil {
			t.Fatalf("invoke: %v", value.err)
		}
		if string(value.result.Payload) != "pong" {
			t.Fatalf("result = %q", value.result.Payload)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("invoke did not return")
	}

	registry.CloseSession(context.Background(), sessionID, "test_done")
	if frame := readFrame(t, recorder); frame.Type != "close" {
		t.Fatalf("close frame type = %q", frame.Type)
	}
	<-done
	if registry.Attached("echo") {
		t.Fatal("session is still attached")
	}
	if released != 1 {
		t.Fatalf("released = %d, want 1", released)
	}
}

func TestInvokeCommandRoundTrip(t *testing.T) {
	registry := NewRegistry(Options{Logger: discardLogger()})
	sessionID := registerEcho(t, registry, "echo")
	cancel, recorder, done := attachStream(t, registry, sessionID)
	defer func() {
		cancel()
		<-done
	}()

	invocation := pluginabi.Invocation{
		Tokens: []string{"echo", "你好"}, Raw: "/echo 你好",
		Message: &pluginabi.Message{
			ID: 9, Type: pluginabi.MessageText, Content: "/echo 你好",
			Sender:   pluginabi.Contact{Username: "room@chatroom", Kind: pluginabi.ContactRoom},
			Receiver: pluginabi.Contact{Username: "wxid_bot", Kind: pluginabi.ContactSelf},
			Member:   &pluginabi.Member{Username: "wxid_alice", Chatroom: "room@chatroom"},
		},
	}
	errCh := make(chan error, 1)
	go func() { errCh <- registry.InvokeCommand(context.Background(), "echo", invocation, 2*time.Second) }()

	frame := readFrame(t, recorder)
	if frame.Type != "invoke" || frame.Kind != "command" || frame.Command == nil {
		t.Fatalf("unexpected frame: %+v", frame)
	}
	if frame.Command.Message == nil || frame.Command.Message.Sender.Kind != uint8(contact.KindRoom) {
		t.Fatalf("command message lost group direction: %+v", frame.Command.Message)
	}
	if frame.Command.Message.Member == nil || frame.Command.Message.Member.Username != "wxid_alice" {
		t.Fatalf("command message lost speaker: %+v", frame.Command.Message.Member)
	}
	if err := registry.SubmitResult(context.Background(), sessionID, protocol.ResultRequest{
		V: protocol.Version, RequestID: frame.RequestID, Kind: "command", OK: true,
	}); err != nil {
		t.Fatalf("submit result: %v", err)
	}
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("command: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("command did not return")
	}
}

func TestInvokeTimeoutAndLateResult(t *testing.T) {
	registry := NewRegistry(Options{Logger: discardLogger()})
	sessionID := registerEcho(t, registry, "echo")
	cancel, recorder, done := attachStream(t, registry, sessionID)
	defer func() {
		cancel()
		<-done
	}()

	_, err := registry.InvokeCapability(context.Background(), "echo",
		pluginabi.CapabilityRequest{Name: domain.CapabilityKeyword, Payload: []byte("{}")}, 20*time.Millisecond)
	if err == nil {
		t.Fatal("expected timeout")
	}
	var apiErr *pluginabi.Error
	if !errors.As(err, &apiErr) || apiErr.Category != pluginabi.CategoryDeadlineExceeded {
		t.Fatalf("got %v, want deadline exceeded", err)
	}
	frame := readFrame(t, recorder)
	if frame.Type != "invoke" {
		t.Fatalf("frame type = %q", frame.Type)
	}
	if bridgeErr := registry.SubmitResult(context.Background(), sessionID, protocol.ResultRequest{
		V: protocol.Version, RequestID: frame.RequestID, Kind: "capability", OK: true,
		Result: &protocol.CapabilityResultDTO{Payload: []byte("late")},
	}); bridgeErr != nil {
		t.Fatalf("late result should be idempotent, got %v", bridgeErr)
	}
}

func TestReplacementClosesOldSession(t *testing.T) {
	var released int
	registry := NewRegistry(Options{
		Logger: discardLogger(), OnRelease: func(SessionInfo) { released++ },
	})
	firstID := registerEcho(t, registry, "echo")
	cancelFirst, firstRecorder, firstDone := attachStream(t, registry, firstID)
	defer cancelFirst()

	secondID := registerEcho(t, registry, "echo")
	if secondID == firstID {
		t.Fatal("replacement reused the session id")
	}
	if frame := readFrame(t, firstRecorder); frame.Type != "close" || frame.Reason != "replaced" {
		t.Fatalf("old session got %+v, want close/replaced", frame)
	}
	select {
	case <-firstDone:
	case <-time.After(2 * time.Second):
		t.Fatal("old stream did not stop")
	}
	if released != 1 {
		t.Fatalf("released = %d, want 1", released)
	}
	if registry.Attached("echo") {
		t.Fatal("replacement should not be attached until it opens a stream")
	}
	if bridgeErr := registry.SubmitResult(context.Background(), firstID, protocol.ResultRequest{
		V: protocol.Version, RequestID: "late", Kind: "capability", OK: true,
	}); bridgeErr != nil {
		t.Fatalf("old session result should be ignored: %v", bridgeErr)
	}

	cancelSecond, _, secondDone := attachStream(t, registry, secondID)
	defer func() {
		cancelSecond()
		<-secondDone
	}()
}

func TestDisconnectFailsPending(t *testing.T) {
	var released int
	registry := NewRegistry(Options{
		Logger: discardLogger(), OnRelease: func(SessionInfo) { released++ },
	})
	sessionID := registerEcho(t, registry, "echo")
	cancel, recorder, done := attachStream(t, registry, sessionID)

	errCh := make(chan error, 1)
	go func() {
		_, err := registry.InvokeCapability(context.Background(), "echo",
			pluginabi.CapabilityRequest{Name: domain.CapabilityKeyword, Payload: []byte("{}")}, 5*time.Second)
		errCh <- err
	}()
	if frame := readFrame(t, recorder); frame.Type != "invoke" {
		t.Fatalf("frame type = %q", frame.Type)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("stream did not stop")
	}
	select {
	case err := <-errCh:
		if err == nil {
			t.Fatal("pending invoke should fail")
		}
		var apiErr *pluginabi.Error
		if !errors.As(err, &apiErr) || apiErr.Category != pluginabi.CategoryUnavailable {
			t.Fatalf("got %v, want unavailable", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending invoke did not fail")
	}
	if released != 1 {
		t.Fatalf("released = %d, want 1", released)
	}
}

type fakeHostCalls struct {
	mu           sync.Mutex
	calls        int
	pluginID     string
	target       string
	text         string
	mentions     []string
	media        []byte
	mediaName    string
	downloadData []byte
	downloadRaw  []byte
}

func (f *fakeHostCalls) SendText(_ context.Context, pluginID, target, text string, mentions []string) (*message.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.pluginID, f.target, f.text, f.mentions = pluginID, target, text, mentions
	return &message.SendResult{ID: 77, Outcome: sdk.OutcomeSucceeded}, nil
}

func (f *fakeHostCalls) SendMedia(_ context.Context, pluginID, target string, data []byte, name string) (*message.SendResult, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.pluginID, f.target, f.media, f.mediaName = pluginID, target, append([]byte(nil), data...), name
	return &message.SendResult{ID: 88, Type: message.TypeImage, Outcome: sdk.OutcomeSucceeded}, nil
}

func (f *fakeHostCalls) Download(_ context.Context, pluginID string, source *message.Message) ([]byte, string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	f.pluginID = pluginID
	if source != nil {
		f.downloadRaw = append([]byte(nil), source.Raw...)
	}
	return append([]byte(nil), f.downloadData...), "image/png", nil
}

func (f *fakeHostCalls) AIActivity(_ context.Context, _ string, _ protocol.AIActivityParams) error {
	return nil
}

// hostInvoke calls the generic host endpoint with params encoded as JSON.
func hostInvoke(t *testing.T, registry *Registry, sessionID, method string, params any) (protocol.HostInvokeResponse, *BridgeError) {
	t.Helper()
	raw, err := json.Marshal(params)
	if err != nil {
		t.Fatalf("marshal host params: %v", err)
	}
	return registry.HostInvoke(context.Background(), sessionID, protocol.HostInvokeRequest{
		V: protocol.Version, Method: method, Params: raw,
	})
}

func TestHostInvokeSendText(t *testing.T) {
	host := &fakeHostCalls{}
	registry := NewRegistry(Options{Logger: discardLogger(), HostCalls: host})
	sessionID := registerEcho(t, registry, "echo")
	_, _, done := attachStream(t, registry, sessionID)

	response, bridgeErr := hostInvoke(t, registry, sessionID, protocol.MethodSendText, protocol.SendTextParams{
		Target: "123@chatroom", Text: "回显：你好", Mentions: []string{"wxid_bot"},
	})
	if bridgeErr != nil {
		t.Fatalf("send text: %v", bridgeErr)
	}
	var sent protocol.SendResultDTO
	if !response.OK {
		t.Fatalf("unexpected response: %+v", response)
	}
	if err := json.Unmarshal(response.Result, &sent); err != nil {
		t.Fatalf("decode send result: %v", err)
	}
	if sent.ID != 77 {
		t.Fatalf("send result = %+v", sent)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.calls != 1 || host.pluginID != "echo" || host.target != "123@chatroom" || host.text != "回显：你好" {
		t.Fatalf("host call mismatch: %+v", host)
	}
	if len(host.mentions) != 1 || host.mentions[0] != "wxid_bot" {
		t.Fatalf("mentions mismatch: %#v", host.mentions)
	}
	registry.CloseSession(context.Background(), sessionID, "test_done")
	<-done
	if _, bridgeErr := hostInvoke(t, registry, sessionID, protocol.MethodSendText, protocol.SendTextParams{
		Target: "x", Text: "y",
	}); bridgeErr == nil {
		t.Fatal("send after close should fail")
	}
}

func TestHostInvokeSendMedia(t *testing.T) {
	host := &fakeHostCalls{}
	registry := NewRegistry(Options{Logger: discardLogger(), HostCalls: host})
	sessionID := registerEcho(t, registry, "echo")
	_, _, done := attachStream(t, registry, sessionID)
	t.Cleanup(func() {
		registry.CloseSession(context.Background(), sessionID, "test_done")
		<-done
	})

	image := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	response, bridgeErr := hostInvoke(t, registry, sessionID, protocol.MethodSendMedia, protocol.SendMediaParams{
		Target: "123@chatroom", Name: "history.png", Type: uint8(message.TypeImage), Data: image,
	})
	if bridgeErr != nil {
		t.Fatalf("send media: %v", bridgeErr)
	}
	var sent protocol.SendResultDTO
	if !response.OK {
		t.Fatalf("unexpected response: %+v", response)
	}
	if err := json.Unmarshal(response.Result, &sent); err != nil {
		t.Fatalf("decode send result: %v", err)
	}
	if sent.ID != 88 {
		t.Fatalf("send result = %+v", sent)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.calls != 1 || host.pluginID != "echo" || host.target != "123@chatroom" {
		t.Fatalf("host call mismatch: %+v", host)
	}
	if !bytes.Equal(host.media, image) || host.mediaName != "history.png" {
		t.Fatalf("media mismatch: %x name=%q", host.media, host.mediaName)
	}

	if _, bridgeErr := hostInvoke(t, registry, sessionID, protocol.MethodSendMedia, protocol.SendMediaParams{
		Target: "123@chatroom", Type: uint8(message.TypeText), Data: image,
	}); bridgeErr == nil || bridgeErr.Code != "unsupported_media" {
		t.Fatalf("text media should be rejected, got %v", bridgeErr)
	}
}

func TestHostInvokeDownload(t *testing.T) {
	raw := []byte(`<msg><appmsg><refermsg><type>3</type></refermsg></appmsg></msg>`)
	host := &fakeHostCalls{downloadData: []byte{0x89, 'P', 'N', 'G'}}
	registry := NewRegistry(Options{Logger: discardLogger(), HostCalls: host})
	sessionID := registerEcho(t, registry, "echo")
	_, _, done := attachStream(t, registry, sessionID)
	t.Cleanup(func() {
		registry.CloseSession(context.Background(), sessionID, "test_done")
		<-done
	})

	response, bridgeErr := hostInvoke(t, registry, sessionID, protocol.MethodDownload, protocol.DownloadParams{
		Message: &protocol.MessageDTO{
			Type: uint8(message.TypeText), Raw: raw, Timestamp: time.Now(),
		},
	})
	if bridgeErr != nil {
		t.Fatalf("download: %v", bridgeErr)
	}
	var downloaded protocol.DownloadResult
	if !response.OK {
		t.Fatalf("unexpected response: %+v", response)
	}
	if err := json.Unmarshal(response.Result, &downloaded); err != nil {
		t.Fatalf("decode download result: %v", err)
	}
	if downloaded.ContentType != "image/png" || !bytes.Equal(downloaded.Data, host.downloadData) {
		t.Fatalf("download result = %+v", downloaded)
	}
	host.mu.Lock()
	defer host.mu.Unlock()
	if host.calls != 1 || host.pluginID != "echo" || !bytes.Equal(host.downloadRaw, raw) {
		t.Fatalf("host call mismatch: plugin=%q raw=%q calls=%d", host.pluginID, host.downloadRaw, host.calls)
	}

	if _, bridgeErr := hostInvoke(t, registry, sessionID, protocol.MethodDownload, protocol.DownloadParams{}); bridgeErr == nil ||
		bridgeErr.Code != "invalid_message" {
		t.Fatalf("missing message should be rejected, got %v", bridgeErr)
	}
}

func TestHostInvokeRejectsUnknownMethod(t *testing.T) {
	registry := NewRegistry(Options{Logger: discardLogger(), HostCalls: &fakeHostCalls{}})
	sessionID := registerEcho(t, registry, "echo")
	_, _, done := attachStream(t, registry, sessionID)
	t.Cleanup(func() {
		registry.CloseSession(context.Background(), sessionID, "test_done")
		<-done
	})

	_, bridgeErr := hostInvoke(t, registry, sessionID, "contacts.find", struct{}{})
	if bridgeErr == nil || bridgeErr.Code != "unsupported_host_method" {
		t.Fatalf("unknown host method should be rejected, got %v", bridgeErr)
	}
}

func TestServerAuthentication(t *testing.T) {
	registry := NewRegistry(Options{Logger: discardLogger()})
	server, err := NewServer("127.0.0.1:0", "secret-token", registry, discardLogger())
	if err != nil {
		t.Fatalf("new server: %v", err)
	}
	t.Cleanup(func() { _ = server.http.Close() })
	handler := server.http.Handler
	body := func() io.Reader {
		raw, _ := json.Marshal(protocol.RegisterRequest{
			V: 1, PluginID: "echo", Descriptor: echoDescriptor(t, "echo"),
		})
		return bytes.NewReader(raw)
	}
	do := func(token, remote string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPost, "/v1/register", body())
		request.RemoteAddr = remote
		request.Header.Set("Content-Type", "application/json")
		if token != "" {
			request.Header.Set("Authorization", "Bearer "+token)
		}
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, request)
		return recorder
	}

	if response := do("wrong", "127.0.0.1:5000"); response.Code != http.StatusUnauthorized {
		t.Fatalf("wrong token status = %d, want 401", response.Code)
	}
	if response := do("secret-token", "192.168.1.9:5000"); response.Code != http.StatusForbidden {
		t.Fatalf("non-loopback status = %d, want 403", response.Code)
	}
	response := do("secret-token", "127.0.0.1:5000")
	if response.Code != http.StatusOK {
		t.Fatalf("valid request status = %d: %s", response.Code, response.Body.String())
	}
	var payload protocol.RegisterResponse
	if err := json.Unmarshal(response.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if payload.SessionID == "" || payload.PluginID != "echo" {
		t.Fatalf("unexpected response: %+v", payload)
	}
}

func TestEnsureTokenPersists(t *testing.T) {
	path := t.TempDir() + "/secrets/dev-bridge.token"
	first, err := EnsureToken(path)
	if err != nil {
		t.Fatalf("first ensure: %v", err)
	}
	if len(first) < 32 {
		t.Fatalf("token is too short: %d", len(first))
	}
	second, err := EnsureToken(path)
	if err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	if first != second {
		t.Fatal("token changed between calls")
	}
}
