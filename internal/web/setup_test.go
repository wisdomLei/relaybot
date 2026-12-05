package web

import (
	"html/template"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
)

func TestSetupPagePassesTokenToTemplate(t *testing.T) {
	server := newTestServer(t)
	raw, err := os.ReadFile(server.cfg.SetupTokenPath)
	if err != nil {
		t.Fatalf("read setup token: %v", err)
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		t.Fatal("setup token file is empty")
	}

	// Replace the page template with a probe so the test does not depend on
	// the frontend's setup.html markup.
	server.pages = template.Must(template.New("setup.html").Parse(`token={{.SetupToken}}`))
	recorder := httptest.NewRecorder()
	server.handleSetupPage(recorder, httptest.NewRequest(http.MethodGet, "/setup", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200", recorder.Code)
	}
	if body := recorder.Body.String(); !strings.Contains(body, "token="+token) {
		t.Fatalf("setup page did not receive the token; body = %q", body)
	}
}
