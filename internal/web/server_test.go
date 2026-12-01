package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestReferrerPolicyKeepsOriginForFormPosts(t *testing.T) {
	server := &Server{}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "https://relaybot.example/setup", nil)
	server.headers(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {})).ServeHTTP(recorder, request)
	if got := recorder.Header().Get("Referrer-Policy"); got != "same-origin" {
		t.Fatalf("Referrer-Policy = %q, want same-origin", got)
	}
}

func TestSameOrigin(t *testing.T) {
	cases := []struct {
		name         string
		origin       string
		host         string
		secFetchSite string
		want         bool
	}{
		{name: "no origin", origin: "", host: "relaybot.example", want: true},
		{name: "canonical", origin: "https://relaybot.example", host: "relaybot.example", want: true},
		{name: "case insensitive", origin: "https://RELAYBOT.example", host: "relaybot.example", want: true},
		{name: "foreign host", origin: "https://evil.example", host: "relaybot.example", want: false},
		{name: "null same-origin fetch", origin: "null", host: "relaybot.example", secFetchSite: "same-origin", want: true},
		{name: "null cross-site fetch", origin: "null", host: "relaybot.example", secFetchSite: "cross-site", want: false},
		{name: "null without fetch metadata", origin: "null", host: "relaybot.example", want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "https://relaybot.example/setup", nil)
			if tc.origin != "" {
				request.Header.Set("Origin", tc.origin)
			}
			if tc.secFetchSite != "" {
				request.Header.Set("Sec-Fetch-Site", tc.secFetchSite)
			}
			if got := sameOrigin(request); got != tc.want {
				t.Fatalf("sameOrigin() = %v, want %v", got, tc.want)
			}
		})
	}
}
