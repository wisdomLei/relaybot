package extension

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func pagesSession(t *testing.T, handler http.HandlerFunc, features ...string) (*Session, *httptest.Server) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	client := &Client{baseURL: server.URL, token: "bootstrap", http: server.Client()}
	return &Session{client: client, ID: "ses_1", Token: "token", features: features}, server
}

func TestSessionFeatures(t *testing.T) {
	session := &Session{features: []string{protocol.FeaturePagesV1}}
	if !session.HasFeature(protocol.FeaturePagesV1) {
		t.Fatal("pages.v1 feature not reported")
	}
	if session.HasFeature("other.v1") {
		t.Fatal("unknown feature reported")
	}
	features := session.Features()
	features[0] = "mutated"
	if session.Features()[0] != protocol.FeaturePagesV1 {
		t.Fatal("Features exposed the internal slice")
	}
}

func TestUpdatePagesSuccess(t *testing.T) {
	var received protocol.PagesUpdate
	var auth string
	session, _ := pagesSession(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/pages" {
			t.Errorf("path = %q", r.URL.Path)
		}
		auth = r.Header.Get("Authorization")
		if err := json.NewDecoder(r.Body).Decode(&received); err != nil {
			t.Errorf("decode: %v", err)
		}
		_ = json.NewEncoder(w).Encode(protocol.PagesUpdateResponse{Pages: received.Pages})
	}, protocol.FeaturePagesV1)

	pages := []protocol.PageDescriptor{{ID: "board", Title: "看板", URL: "http://127.0.0.1:18601/"}}
	accepted, err := session.UpdatePages(context.Background(), pages)
	if err != nil {
		t.Fatalf("UpdatePages: %v", err)
	}
	if auth != "Bearer token" {
		t.Fatalf("authorization = %q", auth)
	}
	if len(received.Pages) != 1 || received.Pages[0].ID != "board" {
		t.Fatalf("received = %+v", received)
	}
	if len(accepted) != 1 || accepted[0].ID != "board" {
		t.Fatalf("accepted = %+v", accepted)
	}
}

func TestUpdatePagesWithoutFeatureSkipsRequest(t *testing.T) {
	called := false
	session, _ := pagesSession(t, func(http.ResponseWriter, *http.Request) { called = true })
	_, err := session.UpdatePages(context.Background(), nil)
	if !errors.Is(err, ErrPagesUnsupported) {
		t.Fatalf("error = %v, want ErrPagesUnsupported", err)
	}
	if called {
		t.Fatal("UpdatePages sent a request without the feature")
	}
}

func TestUpdatePagesErrorKinds(t *testing.T) {
	cases := []struct {
		name    string
		status  int
		body    string
		wantErr error
	}{
		{"unauthorized", http.StatusUnauthorized, `{}`, ErrPagesUnauthorized},
		{"rate limited", http.StatusTooManyRequests, `{}`, ErrPagesRateLimited},
		{"unsupported status", http.StatusNotFound, `{}`, ErrPagesUnsupported},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			session, _ := pagesSession(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}, protocol.FeaturePagesV1)
			if _, err := session.UpdatePages(context.Background(), nil); !errors.Is(err, tc.wantErr) {
				t.Fatalf("error = %v, want %v", err, tc.wantErr)
			}
		})
	}

	session, _ := pagesSession(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(protocol.PagesUpdateError{
			Error: protocol.PagesUpdateErrorCode,
			Rejected: []protocol.PageRejection{{
				Index: 0, ID: "board", Reason: "title must be 1-40 characters",
			}},
		})
	}, protocol.FeaturePagesV1)
	_, err := session.UpdatePages(context.Background(), nil)
	if !errors.Is(err, ErrPagesInvalid) {
		t.Fatalf("error = %v, want ErrPagesInvalid", err)
	}
	var rejected *PagesRejectedError
	if !errors.As(err, &rejected) || len(rejected.Rejected) != 1 || rejected.Rejected[0].ID != "board" {
		t.Fatalf("rejected = %#v", rejected)
	}
}
