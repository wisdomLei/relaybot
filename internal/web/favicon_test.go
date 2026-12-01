package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestFaviconIsServedForBothNames(t *testing.T) {
	for _, path := range []string{"/favicon.svg", "/favicon.ico"} {
		recorder := httptest.NewRecorder()
		handleFavicon(recorder, httptest.NewRequest(http.MethodGet, path, nil))
		if recorder.Code != http.StatusOK {
			t.Fatalf("%s status = %d", path, recorder.Code)
		}
		if contentType := recorder.Header().Get("Content-Type"); contentType != "image/svg+xml" {
			t.Fatalf("%s content type = %q", path, contentType)
		}
		if !strings.Contains(recorder.Body.String(), "<svg") {
			t.Fatalf("%s body is not an svg icon", path)
		}
	}
}
