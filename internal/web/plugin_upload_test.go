package web

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relaybot/internal/config"
	"relaybot/internal/domain"
	"relaybot/internal/security"
	"relaybot/internal/store"
)

const (
	testSessionToken = "test-session-token"
	testCSRF         = "csrf-token-value"
)

func newUploadTestServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "web.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateAdminSession(context.Background(), store.AdminSession{
		TokenHash: security.HashToken(testSessionToken),
		CSRF:      testCSRF,
		Actor:     "admin",
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatalf("create session: %v", err)
	}
	return &Server{
		store:  st,
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
		limits: make(map[string][]time.Time),
	}
}

func multipartRequest(t *testing.T, target, csrf string, content []byte, host string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if csrf != "" {
		if err := writer.WriteField("csrf", csrf); err != nil {
			t.Fatalf("write csrf field: %v", err)
		}
	}
	part, err := writer.CreateFormFile("file", "plugin.zip")
	if err != nil {
		t.Fatalf("create form file: %v", err)
	}
	if _, err := part.Write(content); err != nil {
		t.Fatalf("write form file: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("close multipart: %v", err)
	}
	request := httptest.NewRequest(http.MethodPost, "http://"+host+target, &body)
	request.Header.Set("Content-Type", writer.FormDataContentType())
	return request
}

func withSession(request *http.Request) *http.Request {
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	return request
}

func TestAuthUploadRejectsUnauthenticated(t *testing.T) {
	server := newUploadTestServer(t)
	handler := server.authUpload(func(w http.ResponseWriter, _ *http.Request, _ store.AdminSession) {
		w.WriteHeader(http.StatusNoContent)
	})
	recorder := httptest.NewRecorder()
	handler(recorder, multipartRequest(t, "/plugins/upload", testCSRF, []byte("x"), "panel.test"))
	if recorder.Code != http.StatusUnauthorized {
		t.Fatalf("status = %d, want 401", recorder.Code)
	}
}

func TestAuthUploadRejectsCrossOrigin(t *testing.T) {
	server := newUploadTestServer(t)
	handler := server.authUpload(func(w http.ResponseWriter, _ *http.Request, _ store.AdminSession) {
		w.WriteHeader(http.StatusNoContent)
	})
	request := withSession(multipartRequest(t, "/plugins/upload", testCSRF, []byte("x"), "panel.test"))
	request.Header.Set("Origin", "https://evil.example")
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "origin rejected") {
		t.Fatalf("body = %q", recorder.Body.String())
	}
}

func TestAuthUploadRejectsNonMultipart(t *testing.T) {
	server := newUploadTestServer(t)
	handler := server.authUpload(func(w http.ResponseWriter, _ *http.Request, _ store.AdminSession) {
		w.WriteHeader(http.StatusNoContent)
	})
	request := withSession(httptest.NewRequest(http.MethodPost, "http://panel.test/plugins/upload",
		strings.NewReader("file=x")))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	if recorder.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", recorder.Code)
	}
}

func TestAuthUploadRejectsBadCSRF(t *testing.T) {
	server := newUploadTestServer(t)
	handler := server.authUpload(func(w http.ResponseWriter, _ *http.Request, _ store.AdminSession) {
		w.WriteHeader(http.StatusNoContent)
	})
	request := withSession(multipartRequest(t, "/plugins/upload", "wrong", []byte("x"), "panel.test"))
	recorder := httptest.NewRecorder()
	handler(recorder, request)
	if recorder.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", recorder.Code)
	}
	if !strings.Contains(recorder.Body.String(), "csrf") {
		t.Fatalf("body = %q", recorder.Body.String())
	}
}

func TestAuthUploadAcceptsValidMultipart(t *testing.T) {
	server := newUploadTestServer(t)
	var gotFile string
	var gotCSRF string
	handler := server.authUpload(func(w http.ResponseWriter, request *http.Request, session store.AdminSession) {
		gotCSRF = request.FormValue("csrf")
		file, _, err := request.FormFile("file")
		if err != nil {
			t.Errorf("FormFile() error = %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		defer file.Close()
		content, _ := io.ReadAll(file)
		gotFile = string(content)
		if session.Actor != "admin" {
			t.Errorf("actor = %q", session.Actor)
		}
		w.WriteHeader(http.StatusNoContent)
	})
	recorder := httptest.NewRecorder()
	handler(recorder, withSession(multipartRequest(t, "/plugins/upload", testCSRF, []byte("zip-bytes"), "panel.test")))
	if recorder.Code != http.StatusNoContent {
		t.Fatalf("status = %d, body = %q", recorder.Code, recorder.Body.String())
	}
	if gotCSRF != testCSRF || gotFile != "zip-bytes" {
		t.Fatalf("csrf = %q, file = %q", gotCSRF, gotFile)
	}
}

func TestPluginsTemplateShowsUploadAndReset(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "template.db"))
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.SetAdmin(context.Background(), "admin", "hash"); err != nil {
		t.Fatalf("SetAdmin() error = %v", err)
	}
	server, err := New(config.Config{}, st, nil, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	data := pageData{
		Title: "插件", Actor: "admin", CSRF: "csrf-value", Version: "1.0.12",
		Plugins: []pluginView{{
			Plugin: domain.Plugin{
				ID: "demo", Name: "Demo", Version: "2.0.0", Status: "stopped",
			},
			Source: "uploaded", InstallKind: "zip", UploadedAt: time.Now(),
			Overridden: true, CanReset: true, CanUninstall: true,
			Commands: []commandView{
				{Display: "/sg add", Root: "/sg", Tail: "add", Aliases: "/sg a", Owner: true,
					TipLines: []string{"用法：/sg add <tags...>", "权限：仅管理员"}},
				{Display: "/echo", Root: "/echo", Owner: false},
			},
			Capabilities: []capabilityView{
				{Name: "relaybot.keyword.invoke.v1", Label: "关键字"},
			},
		}},
	}
	var rendered bytes.Buffer
	if err := server.pages.ExecuteTemplate(&rendered, "plugins.html", data); err != nil {
		t.Fatalf("render plugins.html: %v", err)
	}
	html := rendered.String()
	for _, marker := range []string{
		"点击安装新插件",
		`action="/plugins/upload"`,
		`enctype="multipart/form-data"`,
		"上传于",
		`action="/plugins/demo/upload"`,
		"已覆盖内置",
		`action="/plugins/demo/reset"`,
		"还原内置",
		`action="/plugins/demo/uninstall"`,
		"卸载",
		`name="file"`,
		`/sg a`,
		`class="cmd admin"`,
		"用法：/sg add &lt;tags...&gt;",
		`<span class="cmd-root">/sg</span><span class="cmd-tail">add</span>`,
		"关键字",
		"/permissions?plugin=demo",
		`class="dropzone"`,
		`data-upload`,
		`data-card-link`,
	} {
		if !strings.Contains(html, marker) {
			t.Fatalf("plugins.html is missing %q", marker)
		}
	}
}
