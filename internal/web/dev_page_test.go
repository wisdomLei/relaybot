package web

import (
	"bytes"
	"strings"
	"testing"
	"text/template"
	"time"
)

func renderDevPage(t *testing.T, data pageData) string {
	t.Helper()
	pages, err := template.New("pages").Funcs(templateFuncs()).ParseFS(templateFS, "templates/*.html")
	if err != nil {
		t.Fatalf("parse templates: %v", err)
	}
	var buffer bytes.Buffer
	if err := pages.ExecuteTemplate(&buffer, "dev.html", data); err != nil {
		t.Fatalf("render dev.html: %v", err)
	}
	return buffer.String()
}

func TestDevBridgePageRendersEnabledState(t *testing.T) {
	now := time.Now()
	page := renderDevPage(t, pageData{
		Title: "开发桥", Actor: "admin", CSRF: "csrf", Version: "1.0.6",
		DevEnabled: true, DevAddr: "127.0.0.1:18081", DevToken: "token",
		DevAllowlist: "echo", DevSessions: []devSessionView{{
			ID: "session", PluginID: "echo", Name: "回显插件", Version: "1.0.0",
			HostLabel: "dev", AttachedAt: now, LastActivity: now,
			Capabilities: "relaybot.keyword.invoke.v1", Commands: "/echo",
		}},
	})
	for _, marker := range []string{"开发桥已启用", "127.0.0.1:18081", "token", "回显插件", "/echo"} {
		if !strings.Contains(page, marker) {
			t.Fatalf("page does not contain %q", marker)
		}
	}
}

func TestDevBridgePageRendersDisabledState(t *testing.T) {
	page := renderDevPage(t, pageData{
		Title: "开发桥", Actor: "admin", CSRF: "csrf", Version: "1.0.6",
	})
	if !strings.Contains(page, "开发桥未启用") {
		t.Fatal("disabled state is missing")
	}
	if strings.Contains(page, "连接 token") {
		t.Fatal("disabled state must not show the token card")
	}
}
