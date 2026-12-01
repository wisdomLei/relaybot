package web

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestThemeScriptIsPublicAndEmbedded(t *testing.T) {
	recorder := httptest.NewRecorder()
	handleThemeScript(recorder, httptest.NewRequest(http.MethodGet, "/assets/theme.js", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "javascript") {
		t.Fatalf("content type = %q", contentType)
	}
	body := recorder.Body.String()
	for _, marker := range []string{"relaybot-theme", "data-theme-toggle", "localStorage"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("theme.js is missing %q", marker)
		}
	}
}

func TestLayoutLinksThemeScriptAndToggle(t *testing.T) {
	pages, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var rendered bytes.Buffer
	if err := pages.ExecuteTemplate(&rendered, "head", pageData{Title: "登录", Version: "1.2.2"}); err != nil {
		t.Fatal(err)
	}
	html := rendered.String()
	for _, marker := range []string{`/assets/theme.js?v=1.2.2`, `/assets/console.js?v=1.2.2`, `data-theme-toggle`, `auth-theme`} {
		if !strings.Contains(html, marker) {
			t.Fatalf("layout is missing %q", marker)
		}
	}
}

func TestPluginsScriptSavesUrlEncodedForms(t *testing.T) {
	recorder := httptest.NewRecorder()
	handleAssetScript("assets/plugins.js")(recorder, httptest.NewRequest(http.MethodGet, "/assets/plugins.js", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	// Auth runs ParseForm, which ignores multipart bodies, so regular saves must
	// be urlencoded; only real uploads may stay multipart.
	for _, marker := range []string{"URLSearchParams", "paintGlobalDot", "data-upload"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("plugins.js is missing %q", marker)
		}
	}
}

func TestPermissionsScriptIsPublicAndEmbedded(t *testing.T) {
	recorder := httptest.NewRecorder()
	handlePermissionsScript(recorder, httptest.NewRequest(http.MethodGet, "/assets/permissions.js", nil))
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "javascript") {
		t.Fatalf("content type = %q", contentType)
	}
	body := recorder.Body.String()
	for _, marker := range []string{"relaybotEnhanceCombos", "X-Requested-With", "data-permission-tab"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("permissions.js is missing %q", marker)
		}
	}
}
