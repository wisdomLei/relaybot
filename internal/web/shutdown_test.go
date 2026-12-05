package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestInternalShutdownDisabledWithoutToken(t *testing.T) {
	t.Setenv("RELAYBOT_SHUTDOWN_TOKEN", "")
	called := false
	server := &Server{shutdown: func() { called = true }}
	for _, method := range []string{http.MethodPost, http.MethodGet} {
		request := httptest.NewRequest(method, "/internal/shutdown", nil)
		request.RemoteAddr = "127.0.0.1:50000"
		request.Header.Set("X-RelayBot-Shutdown-Token", "anything")
		recorder := httptest.NewRecorder()

		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusNotFound {
			t.Fatalf("%s status = %d, want 404 when the token is not configured", method, recorder.Code)
		}
	}
	if called {
		t.Fatal("shutdown callback must not run when the endpoint is disabled")
	}
}

func TestInternalShutdownRejectsNonLoopback(t *testing.T) {
	t.Setenv("RELAYBOT_SHUTDOWN_TOKEN", "secret")
	called := false
	server := &Server{shutdown: func() { called = true }}
	for _, remote := range []string{"192.0.2.1:50000", "10.0.0.5:50000", "203.0.113.9:50000"} {
		request := httptest.NewRequest(http.MethodPost, "/internal/shutdown", nil)
		request.RemoteAddr = remote
		request.Header.Set("X-RelayBot-Shutdown-Token", "secret")
		recorder := httptest.NewRecorder()

		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusForbidden {
			t.Fatalf("%s: status = %d, want 403", remote, recorder.Code)
		}
	}
	if called {
		t.Fatal("shutdown callback must not run for a non-loopback peer")
	}
}

func TestInternalShutdownRejectsWrongToken(t *testing.T) {
	t.Setenv("RELAYBOT_SHUTDOWN_TOKEN", "secret")
	called := false
	server := &Server{shutdown: func() { called = true }}
	for _, header := range []string{"", "wrong", "SECRET"} {
		request := httptest.NewRequest(http.MethodPost, "/internal/shutdown", nil)
		request.RemoteAddr = "127.0.0.1:50000"
		if header != "" {
			request.Header.Set("X-RelayBot-Shutdown-Token", header)
		}
		recorder := httptest.NewRecorder()

		server.Handler().ServeHTTP(recorder, request)

		if recorder.Code != http.StatusForbidden {
			t.Fatalf("header %q: status = %d, want 403", header, recorder.Code)
		}
	}
	if called {
		t.Fatal("shutdown callback must not run with a bad token")
	}
}

func TestInternalShutdownAcceptsLoopbackToken(t *testing.T) {
	t.Setenv("RELAYBOT_SHUTDOWN_TOKEN", "secret")
	called := 0
	server := &Server{shutdown: func() { called++ }}
	request := httptest.NewRequest(http.MethodPost, "/internal/shutdown", nil)
	request.RemoteAddr = "[::1]:50000"
	request.Header.Set("X-RelayBot-Shutdown-Token", "secret")
	recorder := httptest.NewRecorder()

	server.Handler().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", recorder.Code)
	}
	if called != 1 {
		t.Fatalf("shutdown callback ran %d times, want 1", called)
	}
}

func TestInternalShutdownWithoutCallback(t *testing.T) {
	t.Setenv("RELAYBOT_SHUTDOWN_TOKEN", "secret")
	server := &Server{}
	request := httptest.NewRequest(http.MethodPost, "/internal/shutdown", nil)
	request.RemoteAddr = "127.0.0.1:50000"
	request.Header.Set("X-RelayBot-Shutdown-Token", "secret")
	recorder := httptest.NewRecorder()

	server.Handler().ServeHTTP(recorder, request)

	if recorder.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503 without a callback", recorder.Code)
	}
}
