package web

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func loginAdapterSource() func() []AdapterProcessView {
	return func() []AdapterProcessView {
		return []AdapterProcessView{{
			ID: "wechat-adapter", DisplayName: "微信适配器",
			Channels: []AdapterChannelView{
				{ID: "wechat:a", Name: "主号", LoginModes: []string{"qr", "password"}},
				{ID: "wechat:b", Name: "备用号"},
			},
		}}
	}
}

func TestAdaptersPageRendersLoginEntryOnlyWhenDeclared(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(loginAdapterSource())

	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, authenticatedRequest(t, "/adapters"))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()

	for _, want := range []string{"扫码登录", "账号密码登录", "login.js"} {
		if !strings.Contains(body, want) {
			t.Fatalf("adapters page missing %q", want)
		}
	}
	if !strings.Contains(body, `data-login data-channel="wechat:a"`) {
		t.Fatal("login panel was not rendered for the channel that declared methods")
	}
	if strings.Contains(body, `data-login data-channel="wechat:b"`) {
		t.Fatal("login panel was rendered for a channel without login methods")
	}
	if !strings.Contains(body, "该适配器未上报登录方式") {
		t.Fatal("missing the no-login-methods notice")
	}
	if strings.Contains(body, "<iframe") {
		t.Fatal("the login panel must not use an iframe")
	}
}

func TestLoginStateEndpointReportsQRFlow(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(loginAdapterSource())
	expires := time.Now().Add(90 * time.Second).UTC()
	server.SetLoginCommands(LoginCommands{
		Start: func(context.Context, string, bool) (LoginResult, error) {
			return LoginResult{
				Status: "waiting", QRDataURL: "data:image/png;base64,AAAA", ExpiresAt: expires,
			}, nil
		},
	})

	post := func(target, body string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, target, strings.NewReader(body))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Referer", "/adapters")
		request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusSeeOther {
			t.Fatalf("%s status = %d body = %s", target, recorder.Code, recorder.Body.String())
		}
	}
	post("/channels/wechat:a/login/start", "csrf=csrf")

	page := httptest.NewRecorder()
	server.Handler().ServeHTTP(page, authenticatedRequest(t, "/adapters"))
	// The data URL travels in data-qr because html/template's URL filter
	// rewrites data: URLs in src; login.js assigns img.src from it.
	if body := page.Body.String(); !strings.Contains(body, `data-qr="data:image/png;base64,AAAA"`) ||
		!strings.Contains(body, "等待扫码") {
		t.Fatalf("adapters page did not render the QR code: %s", body)
	}

	state := httptest.NewRecorder()
	server.Handler().ServeHTTP(state, authenticatedRequest(t, "/channels/wechat:a/login/state"))
	if state.Code != http.StatusOK {
		t.Fatalf("state status = %d", state.Code)
	}
	var payload struct {
		Status    string `json:"status"`
		Label     string `json:"label"`
		QRDataURL string `json:"qrDataUrl"`
	}
	if err := json.Unmarshal(state.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload.Status != "waiting" || payload.Label != "等待扫码" ||
		payload.QRDataURL != "data:image/png;base64,AAAA" {
		t.Fatalf("state = %+v", payload)
	}

	// Nothing about the login flow may be written to the database.
	settings, err := server.store.ListSettings(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for key := range settings {
		if strings.Contains(key, "login") {
			t.Fatalf("login state was persisted as setting %q", key)
		}
	}
}

func TestLoginSubmitForwardsCredentialsAndKeepsThemOutOfLogs(t *testing.T) {
	buffer := &bytes.Buffer{}
	logger := slog.New(slog.NewTextHandler(buffer, &slog.HandlerOptions{Level: slog.LevelDebug}))
	server := newTestServer(t)
	server.logger = logger
	server.SetAdapterSource(loginAdapterSource())

	const password = "{{PASSWORD_59bnz1c5}}"
	forwarded := make(chan string, 1)
	server.SetLoginCommands(LoginCommands{
		Submit: func(_ context.Context, channelID, username, secret string) (LoginResult, error) {
			if channelID != "wechat:a" || username != "wxid_a" {
				t.Errorf("forwarded = %q %q", channelID, username)
			}
			forwarded <- secret
			return LoginResult{Status: "success"}, nil
		},
	})

	request := httptest.NewRequest(http.MethodPost, "/channels/wechat:a/login/submit",
		strings.NewReader("csrf=csrf&username=wxid_a&password="+password))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Referer", "/adapters")
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d body = %s", recorder.Code, recorder.Body.String())
	}
	if got := <-forwarded; got != password {
		t.Fatalf("password forwarded = %q", got)
	}
	if strings.Contains(buffer.String(), password) {
		t.Fatalf("password reached the log: %s", buffer.String())
	}
	if strings.Contains(recorder.Body.String(), password) {
		t.Fatal("password echoed in the response")
	}
	if location := recorder.Header().Get("Location"); strings.Contains(location, password) {
		t.Fatalf("password leaked into the redirect: %s", location)
	}

	events, err := server.store.ListAudit(t.Context(), 100)
	if err != nil {
		t.Fatal(err)
	}
	var actions []string
	for _, event := range events {
		actions = append(actions, event.Action)
		if strings.Contains(event.Detail, password) || strings.Contains(event.Subject, password) {
			t.Fatalf("audit row leaked the password: %+v", event)
		}
	}
	for _, want := range []string{"channel.login.submit", "channel.login.result"} {
		if !containsString(actions, want) {
			t.Fatalf("audit missing %q: %v", want, actions)
		}
	}
	for _, event := range events {
		if event.Action == "channel.login.submit" && event.Detail != "wechat:a" {
			t.Fatalf("login.submit detail = %q, want the channel id only", event.Detail)
		}
	}
}

func TestLoginWritesRequireCSRFAndDeclaredMethod(t *testing.T) {
	server := newTestServer(t)
	server.SetAdapterSource(loginAdapterSource())
	called := false
	server.SetLoginCommands(LoginCommands{
		Start: func(context.Context, string, bool) (LoginResult, error) {
			called = true
			return LoginResult{Status: "waiting"}, nil
		},
		Submit: func(context.Context, string, string, string) (LoginResult, error) {
			called = true
			return LoginResult{Status: "success"}, nil
		},
		Cancel: func(context.Context, string) (LoginResult, error) {
			called = true
			return LoginResult{Status: "failed"}, nil
		},
	})

	cases := []struct {
		target string
		body   string
	}{
		{"/channels/wechat:a/login/start", ""},
		{"/channels/wechat:a/login/submit", "username=wxid_a&password=x"},
		{"/channels/wechat:a/login/cancel", ""},
	}
	for _, testCase := range cases {
		request := httptest.NewRequest(http.MethodPost, testCase.target, strings.NewReader(testCase.body))
		request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		request.Header.Set("Referer", "/adapters")
		request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
		recorder := httptest.NewRecorder()
		server.Handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("%s without csrf: status = %d", testCase.target, recorder.Code)
		}
	}
	if called {
		t.Fatal("a login command was forwarded without a CSRF token")
	}

	// A method the channel never declared is refused before any command leaves.
	request := httptest.NewRequest(http.MethodPost, "/channels/wechat:b/login/start", strings.NewReader("csrf=csrf"))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Referer", "/adapters")
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	recorder := httptest.NewRecorder()
	server.Handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	if called {
		t.Fatal("login was forwarded for a channel without login methods")
	}
}

func containsString(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}
