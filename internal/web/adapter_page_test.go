package web

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"relaybot/channel"
	"relaybot/internal/channelstatus"
)

func TestMountedAdapterPageIsAuthenticated(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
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
	server := newConsoleTestServer(t, &fakeAdmin{})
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
