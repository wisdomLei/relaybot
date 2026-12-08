package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// fakeToolInvoker stands in for the runtime. known/online and the canned error
// let each test pick one failure the endpoint must translate.
type fakeToolInvoker struct {
	result  protocol.ToolResult
	err     error
	known   bool
	online  bool
	calls   int
	caller  string
	plugin  string
	tool    string
	args    string
	offline bool // PluginState answers offline after the call
}

func (f *fakeToolInvoker) InvokeTool(_ context.Context, caller, pluginID, toolName string,
	arguments json.RawMessage) (protocol.ToolResult, error) {
	f.calls++
	f.caller = caller
	f.plugin = pluginID
	f.tool = toolName
	f.args = string(arguments)
	if f.offline {
		f.online = false
	}
	return f.result, f.err
}

func (f *fakeToolInvoker) PluginState(string) (bool, bool) { return f.known, f.online }

func invokeRequest(t *testing.T, body string) *http.Request {
	t.Helper()
	request := httptest.NewRequest(http.MethodPost,
		"/api/plugins/hello/tools/echo/invoke", strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-CSRF-Token", "csrf")
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	return request
}

func decodeToolResponse(t *testing.T, recorder *httptest.ResponseRecorder) toolInvokeResponse {
	t.Helper()
	var payload toolInvokeResponse
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode response %q: %v", recorder.Body.String(), err)
	}
	return payload
}

func TestAdminToolInvokeReturnsResultAndAuditsCaller(t *testing.T) {
	server := newTestServer(t)
	invoker := &fakeToolInvoker{
		known: true, online: true,
		result: protocol.ToolResult{Structured: json.RawMessage(`{"echoed":true}`)},
	}
	server.SetToolInvoker(invoker)

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, invokeRequest(t, `{"arguments":{"text":"hi"}}`))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	payload := decodeToolResponse(t, recorder)
	if !payload.OK || payload.Result == nil || string(payload.Result.Structured) != `{"echoed":true}` {
		t.Fatalf("payload = %#v", payload)
	}
	if invoker.calls != 1 || invoker.plugin != "hello" || invoker.tool != "echo" {
		t.Fatalf("invoker saw %d calls for %q.%q", invoker.calls, invoker.plugin, invoker.tool)
	}
	if invoker.caller != "admin:admin" {
		t.Fatalf("caller = %q", invoker.caller)
	}
	if invoker.args != `{"text":"hi"}` {
		t.Fatalf("arguments = %s", invoker.args)
	}
}

func TestAdminToolInvokeAuditsRejectedPlugin(t *testing.T) {
	server := newTestServer(t)
	server.SetToolInvoker(&fakeToolInvoker{known: false})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, invokeRequest(t, `{}`))
	if recorder.Code != http.StatusNotFound {
		t.Fatalf("status = %d", recorder.Code)
	}
	events, err := server.store.ListAudit(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Actor != "admin:admin" ||
		events[0].Action != "tool.call" || events[0].Subject != "hello.echo" ||
		!strings.Contains(events[0].Detail, toolErrorPluginNotFound) {
		t.Fatalf("audit = %#v", events)
	}
}

func TestAdminToolInvokeRequiresCSRFToken(t *testing.T) {
	server := newTestServer(t)
	server.SetToolInvoker(&fakeToolInvoker{known: true, online: true})

	request := invokeRequest(t, `{}`)
	request.Header.Del("X-CSRF-Token")
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
}

func TestAdminToolInvokeAcceptsCSRFTokenInHeader(t *testing.T) {
	server := newTestServer(t)
	server.SetToolInvoker(&fakeToolInvoker{known: true, online: true})

	request := invokeRequest(t, ``)
	request.Header.Del("X-CSRF-Token")
	request.Header.Set("X-CSRF-Token", "csrf")
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
}

func TestAdminToolInvokeErrorCodes(t *testing.T) {
	cases := []struct {
		name       string
		known      bool
		online     bool
		err        error
		offline    bool
		wantStatus int
		wantCode   string
	}{
		{"unknown plugin", false, false, nil, false, http.StatusNotFound, toolErrorPluginNotFound},
		{"offline plugin", true, false, nil, false, http.StatusServiceUnavailable, toolErrorPluginOffline},
		{"missing tool", true, true, fmt.Errorf("%w: no tool", channel.ErrNotFound), false,
			http.StatusNotFound, toolErrorToolNotFound},
		{"bad arguments", true, true, fmt.Errorf("%w: arguments", channel.ErrInvalid), false,
			http.StatusBadRequest, toolErrorInvalidArgs},
		{"deadline", true, true, context.DeadlineExceeded, false,
			http.StatusGatewayTimeout, toolErrorTimeout},
		{"tool failed", true, true, errors.New("script: boom"), false,
			http.StatusBadGateway, toolErrorPluginError},
		{"plugin vanished during call", true, true, fmt.Errorf("%w: closed", channel.ErrUnavailable), true,
			http.StatusServiceUnavailable, toolErrorPluginOffline},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			server := newTestServer(t)
			invoker := &fakeToolInvoker{
				known: testCase.known, online: testCase.online,
				err: testCase.err, offline: testCase.offline,
			}
			server.SetToolInvoker(invoker)
			recorder := httptest.NewRecorder()
			server.Handler().ServeHTTP(recorder, invokeRequest(t, `{}`))
			if recorder.Code != testCase.wantStatus {
				t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
			}
			payload := decodeToolResponse(t, recorder)
			if payload.OK || payload.Error == nil || payload.Error.Code != testCase.wantCode {
				t.Fatalf("payload = %#v", payload)
			}
		})
	}
}

func TestAdminToolInvokeRejectsMalformedBody(t *testing.T) {
	server := newTestServer(t)
	server.SetToolInvoker(&fakeToolInvoker{known: true, online: true})

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, invokeRequest(t, `{"arguments":`))
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if payload := decodeToolResponse(t, recorder); payload.Error == nil ||
		payload.Error.Code != toolErrorInvalidRequest {
		t.Fatalf("payload = %#v", payload)
	}

	request := invokeRequest(t, `{}`)
	request.Header.Set("Content-Type", "text/plain")
	recorder = httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("text/plain status = %d", recorder.Code)
	}
}

func TestAdminToolInvokeCapsResultSize(t *testing.T) {
	server := newTestServer(t)
	huge := json.RawMessage(`"` + strings.Repeat("x", 1<<20) + `"`)
	server.SetToolInvoker(&fakeToolInvoker{
		known: true, online: true,
		result: protocol.ToolResult{Structured: huge},
	})
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, invokeRequest(t, `{}`))
	if recorder.Code != http.StatusBadGateway {
		t.Fatalf("status = %d", recorder.Code)
	}
	if payload := decodeToolResponse(t, recorder); payload.Error == nil ||
		payload.Error.Code != toolErrorPluginError ||
		!strings.Contains(payload.Error.Message, "exceeds") {
		t.Fatalf("payload = %#v", payload)
	}
}
