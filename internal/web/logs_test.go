package web

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/internal/config"
	"github.com/wisdomLei/relaybot/internal/store"
)

func writeLogFile(t *testing.T, dir string, lines []string) string {
	t.Helper()
	path := filepath.Join(dir, "relaybot.log")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func logServer(dir string) *Server {
	return &Server{
		cfg:    config.Config{LogDir: dir},
		logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	}
}

func TestReadLogTailParsesJSONAndKeepsNewest(t *testing.T) {
	dir := t.TempDir()
	lines := make([]string, 0, 600)
	for index := 0; index < 600; index++ {
		lines = append(lines, fmt.Sprintf(
			`{"time":"2026-11-22T10:00:00Z","level":"INFO","msg":"line %d","component":"engine"}`, index))
	}
	path := writeLogFile(t, dir, lines)
	entries, clipped, err := readLogTail(path, 100)
	if err != nil {
		t.Fatal(err)
	}
	if clipped {
		t.Fatal("small file must not be reported as clipped")
	}
	if len(entries) != 100 {
		t.Fatalf("entries = %d", len(entries))
	}
	if entries[0].Message != "line 500" || entries[99].Message != "line 599" {
		t.Fatalf("tail window = %q .. %q", entries[0].Message, entries[99].Message)
	}
	if entries[0].Level != "INFO" || entries[0].Component != "engine" {
		t.Fatalf("parsed entry = %+v", entries[0])
	}
}

func TestReadLogTailHandlesRawLinesAndFields(t *testing.T) {
	dir := t.TempDir()
	path := writeLogFile(t, dir, []string{
		`{"time":"2026-11-22T10:00:00Z","level":"warn","msg":"adapter failed","channel_id":"wechat:default","error":"boom"}`,
		`this is not json`,
	})
	entries, _, err := readLogTail(path, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 2 {
		t.Fatalf("entries = %+v", entries)
	}
	if entries[0].Level != "WARN" || entries[0].Fields["channel_id"] != "wechat:default" || entries[0].Fields["error"] != "boom" {
		t.Fatalf("fields = %+v", entries[0])
	}
	if entries[1].Level != "raw" || entries[1].Message != "this is not json" {
		t.Fatalf("raw line = %+v", entries[1])
	}
}

func TestReadLogTailClipsLargeFile(t *testing.T) {
	dir := t.TempDir()
	lines := make([]string, 0, 8000)
	padding := strings.Repeat("x", 200)
	for index := 0; index < 8000; index++ {
		lines = append(lines, fmt.Sprintf(
			`{"time":"2026-11-22T10:00:00Z","level":"INFO","msg":"%s %d"}`, padding, index))
	}
	path := writeLogFile(t, dir, lines)
	entries, clipped, err := readLogTail(path, 20)
	if err != nil {
		t.Fatal(err)
	}
	if !clipped {
		t.Fatal("large file must report clipping")
	}
	if len(entries) != 20 {
		t.Fatalf("entries = %d", len(entries))
	}
	if !strings.Contains(entries[19].Message, "7999") {
		t.Fatalf("last entry = %q", entries[19].Message)
	}
	if strings.Contains(entries[0].Message, "\x00") || strings.HasPrefix(entries[0].Time, "{") {
		t.Fatalf("partial first line leaked into the window: %+v", entries[0])
	}
}

func TestReadLogPageWalksBackwards(t *testing.T) {
	dir := t.TempDir()
	lines := make([]string, 0, 600)
	for index := 0; index < 600; index++ {
		lines = append(lines, fmt.Sprintf(
			`{"time":"2026-11-22T10:00:00Z","level":"INFO","msg":"line %d"}`, index))
	}
	path := writeLogFile(t, dir, lines)

	first, before, hasMore, err := readLogPage(path, 0, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 200 || first[0].Message != "line 400" || first[199].Message != "line 599" {
		t.Fatalf("first page = %d .. %q", len(first), first[0].Message)
	}
	if !hasMore || before <= 0 {
		t.Fatalf("first page hasMore=%v before=%d", hasMore, before)
	}

	second, before, hasMore, err := readLogPage(path, before, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 200 || second[0].Message != "line 200" || second[199].Message != "line 399" {
		t.Fatalf("second page = %d .. %q", len(second), second[0].Message)
	}
	if !hasMore || before <= 0 {
		t.Fatalf("second page hasMore=%v before=%d", hasMore, before)
	}

	third, before, hasMore, err := readLogPage(path, before, 200)
	if err != nil {
		t.Fatal(err)
	}
	if len(third) != 200 || third[0].Message != "line 0" || third[199].Message != "line 199" {
		t.Fatalf("third page = %d .. %q", len(third), third[0].Message)
	}
	if hasMore || before != 0 {
		t.Fatalf("third page hasMore=%v before=%d", hasMore, before)
	}
}

func TestLogsTailHandlerReturnsJSON(t *testing.T) {
	dir := t.TempDir()
	writeLogFile(t, dir, []string{
		`{"time":"2026-11-22T10:00:00Z","level":"INFO","msg":"first"}`,
		`{"time":"2026-11-22T10:00:01Z","level":"ERROR","msg":"second"}`,
	})
	server := logServer(dir)
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/logs/tail?lines=10", nil)
	server.handleLogsTail(recorder, request, store.AdminSession{})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	if contentType := recorder.Header().Get("Content-Type"); !strings.Contains(contentType, "application/json") {
		t.Fatalf("content type = %q", contentType)
	}
	var payload logTailPayload
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Lines) != 2 || payload.Lines[1].Message != "second" {
		t.Fatalf("payload = %+v", payload)
	}
}

func TestLogsTailMissingFileIsEmpty(t *testing.T) {
	server := logServer(t.TempDir())
	recorder := httptest.NewRecorder()
	server.handleLogsTail(recorder, httptest.NewRequest(http.MethodGet, "/api/logs/tail", nil), store.AdminSession{})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	var payload logTailPayload
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if len(payload.Lines) != 0 {
		t.Fatalf("lines = %+v", payload.Lines)
	}
}
