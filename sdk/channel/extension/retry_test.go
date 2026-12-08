package extension

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

// newEventSession points a Session at a test server; only the fields
// SubmitEvents touches are set.
func newEventSession(t *testing.T, server *httptest.Server) *Session {
	t.Helper()
	client, err := New(Config{BaseURL: server.URL, BootstrapToken: "boot"})
	if err != nil {
		t.Fatalf("new client: %v", err)
	}
	return &Session{client: client, ID: "s1", Token: "token"}
}

func TestSubmitEvents429IsTypedRateLimited(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", "1")
		http.Error(w, "ingest queue is full", http.StatusTooManyRequests)
	}))
	defer server.Close()
	session := newEventSession(t, server)

	err := session.SubmitEvents(context.Background(), []channel.Event{{ID: "e1"}})
	if err == nil {
		t.Fatal("expected an error")
	}
	if !errors.Is(err, channel.ErrRateLimited) {
		t.Fatalf("errors.Is(ErrRateLimited) = false: %v", err)
	}
	if errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("429 also matched unavailable: %v", err)
	}
	var retryable *RetryableError
	if !errors.As(err, &retryable) {
		t.Fatalf("error is not *RetryableError: %T", err)
	}
	if retryable.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("status = %d", retryable.StatusCode)
	}
	if retryable.RetryAfter != time.Second {
		t.Fatalf("retry after = %s, want 1s", retryable.RetryAfter)
	}
	if retryable.RetryAt.Before(time.Now().Add(500 * time.Millisecond)) {
		t.Fatalf("retry at = %s, want about now+1s", retryable.RetryAt)
	}
}

func TestSubmitEventsRetryAfterAcceptsHTTPDate(t *testing.T) {
	at := time.Now().Add(2 * time.Second).UTC().Truncate(time.Second)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Retry-After", at.Format(http.TimeFormat))
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer server.Close()
	session := newEventSession(t, server)

	err := session.SubmitEvents(context.Background(), []channel.Event{{ID: "e1"}})
	var retryable *RetryableError
	if !errors.As(err, &retryable) {
		t.Fatalf("error is not *RetryableError: %v", err)
	}
	if retryable.RetryAfter <= 0 || retryable.RetryAfter > 3*time.Second {
		t.Fatalf("retry after = %s, want about 2s", retryable.RetryAfter)
	}
}

func TestSubmitEvents5xxIsTypedUnavailable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "not ready", http.StatusServiceUnavailable)
	}))
	defer server.Close()
	session := newEventSession(t, server)

	err := session.SubmitEvents(context.Background(), []channel.Event{{ID: "e1"}})
	if !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("errors.Is(ErrUnavailable) = false: %v", err)
	}
	if errors.Is(err, channel.ErrRateLimited) {
		t.Fatalf("503 matched rate limited: %v", err)
	}
	var retryable *RetryableError
	if !errors.As(err, &retryable) || retryable.StatusCode != http.StatusServiceUnavailable {
		t.Fatalf("unexpected error: %v", err)
	}
	if retryable.RetryAfter != 0 || !retryable.RetryAt.IsZero() {
		t.Fatalf("503 carried a retry hint: %+v", retryable)
	}
}

func TestSubmitEventsValidationErrorIsNotRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "event has no channel", http.StatusBadRequest)
	}))
	defer server.Close()
	session := newEventSession(t, server)

	err := session.SubmitEvents(context.Background(), []channel.Event{{ID: "e1"}})
	if err == nil {
		t.Fatal("expected an error")
	}
	var retryable *RetryableError
	if errors.As(err, &retryable) {
		t.Fatalf("400 became retryable: %v", err)
	}
	if errors.Is(err, channel.ErrRateLimited) || errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("400 matched a retry category: %v", err)
	}
}

func TestSubmitEventsTransportFailureIsRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	session := newEventSession(t, server)
	server.Close()

	err := session.SubmitEvents(context.Background(), []channel.Event{{ID: "e1"}})
	if !errors.Is(err, channel.ErrUnavailable) {
		t.Fatalf("transport failure is not typed unavailable: %v", err)
	}
	var retryable *RetryableError
	if !errors.As(err, &retryable) || retryable.StatusCode != 0 {
		t.Fatalf("unexpected transport error: %v", err)
	}
}

func TestSubmitEventsCanceledContextIsNotRetryable(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer server.Close()
	session := newEventSession(t, server)

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := session.SubmitEvents(ctx, []channel.Event{{ID: "e1"}})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("error = %v, want context.Canceled", err)
	}
	var retryable *RetryableError
	if errors.As(err, &retryable) {
		t.Fatalf("canceled context became retryable: %v", err)
	}
}
