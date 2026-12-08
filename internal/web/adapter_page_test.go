package web

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/security"
	"github.com/wisdomLei/relaybot/internal/store"
)

const testSessionToken = "relaybot-test-session-token"

func newTestServer(t *testing.T) *Server {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(filepath.Join(dir, "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	if err := st.CreateAdminSession(context.Background(), store.AdminSession{
		TokenHash: security.HashToken(testSessionToken), CSRF: "csrf", Actor: "admin",
		ExpiresAt: time.Now().Add(time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server, err := New(config.Config{DataDir: dir, SetupTokenPath: filepath.Join(dir, "setup-token.txt")}, st, logger)
	if err != nil {
		t.Fatal(err)
	}
	return server
}

func TestMountedAdapterPageIsAuthenticated(t *testing.T) {
	server := newTestServer(t)
	server.MountAdapterPage("/adapters/test", "测试", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("adapter page " + r.URL.Path))
	}))
	handler := server.Handler()

	anonymous := httptest.NewRecorder()
	handler.ServeHTTP(anonymous, httptest.NewRequest(http.MethodGet, "/adapters/test/", nil))
	if anonymous.Code != http.StatusSeeOther || anonymous.Header().Get("Location") != "/login" {
		t.Fatalf("anonymous status = %d location = %q", anonymous.Code, anonymous.Header().Get("Location"))
	}

	request := httptest.NewRequest(http.MethodGet, "/adapters/test/qr", nil)
	request.AddCookie(&http.Cookie{Name: sessionCookie, Value: testSessionToken})
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if body := recorder.Body.String(); body != "adapter page /qr" {
		t.Fatalf("body = %q", body)
	}
}

func TestChannelViewsReportAccountState(t *testing.T) {
	server := newTestServer(t)
	registry := channelstatus.New()
	registry.Set("wechat:default", channel.AccountStatus{
		Account: channel.Account{ID: "wxid_bot", Name: "机器人", Online: true},
		State:   channel.AccountOnline,
	})
	registry.Set("qq:bot", channel.AccountStatus{
		Account: channel.Account{ID: "10001"},
		State:   channel.AccountLoggedOut,
		Reason:  "等待扫码",
	})
	server.SetChannelStatus(registry)

	views, online := server.channelViews()
	if online != 1 || len(views) != 2 {
		t.Fatalf("online=%d views=%#v", online, views)
	}
	if views[0].ID != "qq:bot" || views[0].StateLabel != "未登录" || views[0].Account != "10001" {
		t.Fatalf("first view = %#v", views[0])
	}
	if views[1].ID != "wechat:default" || views[1].StateLabel != "在线" || views[1].Account != "机器人" {
		t.Fatalf("second view = %#v", views[1])
	}
}
