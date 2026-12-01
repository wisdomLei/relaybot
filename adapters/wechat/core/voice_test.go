package core

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTranscribeVoiceSendsQuery(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		if request.Method != http.MethodGet {
			t.Errorf("method = %s", request.Method)
		}
		if request.URL.Path != "/api/message/transcribe/voice" {
			t.Errorf("path = %q", request.URL.Path)
		}
		if request.Header.Get("Authorization") != "Bearer secret" {
			t.Errorf("missing bearer token")
		}
		query := request.URL.Query()
		if query.Get("id") != "123" || query.Get("new_id") != "456" ||
			query.Get("size") != "3985" || query.Get("format") != "4" {
			t.Errorf("query = %v", query)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":0,"message":"","data":"  你好世界  "}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "secret", server.Client(), server.Client())
	text, err := client.TranscribeVoice(context.Background(), 123, 456, 3985, 4)
	if err != nil {
		t.Fatal(err)
	}
	if text != "你好世界" {
		t.Fatalf("text = %q", text)
	}
}

func TestTranscribeVoiceOmitsFormatWhenNegative(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		query := request.URL.Query()
		if query.Has("format") {
			t.Errorf("format must be omitted when negative: %v", query)
		}
		if query.Has("id") {
			t.Errorf("zero id must be omitted: %v", query)
		}
		if query.Get("new_id") != "789" || query.Get("size") != "10" {
			t.Errorf("query = %v", query)
		}
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":0,"data":"ok"}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	text, err := client.TranscribeVoice(context.Background(), 0, 789, 10, -1)
	if err != nil {
		t.Fatal(err)
	}
	if text != "ok" {
		t.Fatalf("text = %q", text)
	}
}

func TestTranscribeVoiceEmptyDataIsSuccess(t *testing.T) {
	cases := []string{
		`{"code":0,"message":"","data":""}`,
		`{"code":0,"message":""}`,
		`{"code":0,"data":null}`,
	}
	for _, body := range cases {
		server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
			writer.Header().Set("Content-Type", "application/json")
			_, _ = writer.Write([]byte(body))
		}))
		client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
		text, err := client.TranscribeVoice(context.Background(), 1, 0, 100, 0)
		server.Close()
		if err != nil {
			t.Fatalf("body %s: unexpected error %v", body, err)
		}
		if text != "" {
			t.Fatalf("body %s: text = %q", body, text)
		}
	}
}

func TestTranscribeVoiceUnrecognizedIsSuccess(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":-104,"message":"协议响应异常：未识别到文字","data":""}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	text, err := client.TranscribeVoice(context.Background(), 0, 8218771568874978318, 3985, 4)
	if err != nil {
		t.Fatalf("code -104 must not be an error: %v", err)
	}
	if text != "" {
		t.Fatalf("text = %q", text)
	}
}

func TestTranscribeVoiceBusinessError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":-1,"message":"size不合法"}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	_, err := client.TranscribeVoice(context.Background(), 1, 2, 100, 0)
	if err == nil {
		t.Fatal("expected an error for a business failure")
	}
	var apiErr *APIError
	if !errors.As(err, &apiErr) || apiErr.Code != -1 || apiErr.Message != "size不合法" {
		t.Fatalf("err = %#v", err)
	}
	if !strings.Contains(err.Error(), "size不合法") {
		t.Fatalf("err = %v", err)
	}
}

func TestTranscribeVoiceHTTPError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.WriteHeader(http.StatusInternalServerError)
		_, _ = writer.Write([]byte(`internal error`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	_, err := client.TranscribeVoice(context.Background(), 1, 2, 100, 0)
	if err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("err = %v", err)
	}
}

func TestTranscribeVoiceMalformedJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`not-json`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())
	_, err := client.TranscribeVoice(context.Background(), 1, 2, 100, 0)
	if err == nil || !strings.Contains(err.Error(), "decode transcribe voice") {
		t.Fatalf("err = %v", err)
	}
}

func TestTranscribeVoiceRejectsMissingInputsLocally(t *testing.T) {
	var requests int32
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		atomic.AddInt32(&requests, 1)
		writer.Header().Set("Content-Type", "application/json")
		_, _ = writer.Write([]byte(`{"code":0,"data":"should not be reached"}`))
	}))
	defer server.Close()
	client := NewClientWithHTTP(server.URL, "token", server.Client(), server.Client())

	cases := []struct {
		name   string
		id     uint64
		newID  uint64
		size   uint64
		format int
	}{
		{name: "both ids zero", id: 0, newID: 0, size: 100, format: 0},
		{name: "zero size", id: 1, newID: 2, size: 0, format: 0},
		{name: "zero size without ids", id: 0, newID: 0, size: 0, format: 0},
	}
	for _, test := range cases {
		if _, err := client.TranscribeVoice(context.Background(), test.id, test.newID, test.size, test.format); err == nil {
			t.Fatalf("%s: expected a local error", test.name)
		}
	}
	if got := atomic.LoadInt32(&requests); got != 0 {
		t.Fatalf("invalid inputs must not reach Core, got %d requests", got)
	}
}
