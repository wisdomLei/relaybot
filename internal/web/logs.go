package web

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/wisdomLei/relaybot/internal/store"
)

const (
	logTailBytes    = 512 << 10
	logTailMaxLines = 500
	logLineMaxBytes = 8 << 10
)

// logLine is one rendered runtime log entry. Unknown JSON attributes are kept
// in Fields so extra output stays diagnosable without widening the struct.
type logLine struct {
	Time      string            `json:"time"`
	Level     string            `json:"level"`
	Message   string            `json:"message"`
	Component string            `json:"component"`
	// Source is the unified log source: "host" or "adapter:<id>"/"plugin:<id>".
	// The page renders it as a column so one window can show every process.
	Source string            `json:"source,omitempty"`
	Fields map[string]string `json:"fields,omitempty"`
}

// logSource is one tab in the unified log window: the host log plus one tab
// per installed adapter/plugin. Label is the full title shown in tooltips and
// on the full-page view; Tab is the short name the sheet renders.
type logSource struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Tab   string `json:"tab"`
	Kind  string `json:"kind"`
}

// logTailPayload is one page of the terminal-style log viewer. NextBefore is a
// byte offset: pass it as "before" to fetch the page above these lines.
type logTailPayload struct {
	Lines      []logLine `json:"lines"`
	NextBefore int64     `json:"next_before"`
	HasMore    bool      `json:"has_more"`
	Source     string    `json:"source,omitempty"`
}

// handleLogsPage renders the full-page log viewer. The lines themselves are
// loaded by GET /api/logs/tail, the same endpoint the bottom drawer uses.
func (s *Server) handleLogsPage(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	// baseData already resolves the tab list and the ?source= selection.
	s.render(w, "logs.html", s.baseData(r, session, "日志"))
}

// logSources is the list the unified log window offers: the host's own log and
// every installed adapter/plugin whose runner log the host can read. An
// external process has no runner log, so it is not offered.
func (s *Server) logSources(ctx context.Context) []logSource {
	sources := []logSource{{ID: "host", Label: "宿主 · relaybot.log", Tab: "宿主", Kind: "host"}}
	if s.adapterController != nil {
		if installs, err := s.adapterController.ListInstalled(ctx); err == nil {
			for _, install := range installs {
				label := install.DisplayName
				if label == "" {
					label = install.ID
				}
				sources = append(sources, logSource{
					ID: "adapter:" + install.ID, Label: "适配器 · " + label,
					Tab: label, Kind: "adapter",
				})
			}
		}
	}
	if s.pluginController != nil {
		if installs, err := s.pluginController.ListInstalled(ctx); err == nil {
			for _, install := range installs {
				label := install.DisplayName
				if label == "" {
					label = install.ID
				}
				sources = append(sources, logSource{
					ID: "plugin:" + install.ID, Label: "插件 · " + label,
					Tab: label, Kind: "plugin",
				})
			}
		}
	}
	sort.SliceStable(sources, func(i, j int) bool {
		left, right := sourceRank(sources[i].Kind), sourceRank(sources[j].Kind)
		if left != right {
			return left < right
		}
		return sources[i].Label < sources[j].Label
	})
	return sources
}

// sourceRank puts the host log first, then adapters, then plugins. The sheet
// opens on the host tab, so it should also be the leftmost one.
func sourceRank(kind string) int {
	switch kind {
	case "host":
		return 0
	case "adapter":
		return 1
	default:
		return 2
	}
}

func logSourceKnown(sources []logSource, id string) bool {
	for _, source := range sources {
		if source.ID == id {
			return true
		}
	}
	return false
}

func (s *Server) handleLogsTail(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	_ = session
	lines := 200
	if value, err := strconv.Atoi(strings.TrimSpace(r.URL.Query().Get("lines"))); err == nil && value > 0 {
		lines = value
	}
	if lines > logTailMaxLines {
		lines = logTailMaxLines
	}
	source := strings.TrimSpace(r.URL.Query().Get("source"))
	if source == "" {
		source = "host"
	}
	payload := logTailPayload{Source: source}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	switch {
	case source == "host":
		before := int64(0)
		if value, err := strconv.ParseInt(strings.TrimSpace(r.URL.Query().Get("before")), 10, 64); err == nil && value > 0 {
			before = value
		}
		entries, nextBefore, hasMore, err := readLogPage(filepath.Join(s.cfg.LogDir, "relaybot.log"), before, lines)
		if entries == nil {
			entries = []logLine{}
		}
		for index := range entries {
			entries[index].Source = "host"
		}
		payload.Lines, payload.NextBefore, payload.HasMore = entries, nextBefore, hasMore
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			s.logger.Warn("read log tail", "error", err)
		}
	case strings.HasPrefix(source, "adapter:"):
		payload.Lines = s.adapterLogLines(r.Context(), strings.TrimPrefix(source, "adapter:"), source, lines)
	case strings.HasPrefix(source, "plugin:"):
		payload.Lines = s.pluginLogLines(r.Context(), strings.TrimPrefix(source, "plugin:"), source, lines)
	default:
		payload.Lines = []logLine{}
	}
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) adapterLogLines(ctx context.Context, id, source string, lines int) []logLine {
	if s.adapterController == nil || id == "" {
		return []logLine{}
	}
	text, err := s.adapterController.Logs(ctx, id, lines)
	if err != nil {
		s.logger.Warn("read adapter log", "adapter", id, "error", err)
		return []logLine{}
	}
	return plainLogLines(text, source, id, lines)
}

func (s *Server) pluginLogLines(ctx context.Context, id, source string, lines int) []logLine {
	if s.pluginController == nil || id == "" {
		return []logLine{}
	}
	text, err := s.pluginController.Logs(ctx, id, lines)
	if err != nil {
		s.logger.Warn("read plugin log", "plugin", id, "error", err)
		return []logLine{}
	}
	return plainLogLines(text, source, id, lines)
}

// plainLogLines turns a runner's plain-text log into the unified line shape.
// Runner output is not structured, so each line is a RAW message tagged with
// its source; the viewer still filters and searches it like host lines.
func plainLogLines(text, source, component string, limit int) []logLine {
	rows := strings.Split(strings.ReplaceAll(text, "\r\n", "\n"), "\n")
	for len(rows) > 0 && strings.TrimSpace(rows[len(rows)-1]) == "" {
		rows = rows[:len(rows)-1]
	}
	if limit > 0 && len(rows) > limit {
		rows = rows[len(rows)-limit:]
	}
	result := make([]logLine, 0, len(rows))
	for _, row := range rows {
		result = append(result, logLine{
			Level: "RAW", Message: row, Component: component, Source: source,
		})
	}
	return result
}

// readLogTail returns at most maxLines of the newest entries. It reads the last
// 512 KiB at a time, drops a partially-read first line, and caps each line so a
// single huge stderr write cannot fill the browser.
func readLogTail(path string, maxLines int) ([]logLine, bool, error) {
	entries, _, _, err := readLogPage(path, 0, maxLines)
	if err != nil {
		return nil, false, err
	}
	info, statErr := os.Stat(path)
	return entries, statErr == nil && info.Size() > logTailBytes, nil
}

// readLogPage walks backwards from before (0 means end of file) until it has
// maxLines entries, so a page can span more than one 512 KiB window. It returns
// the byte offset of the oldest entry in the page; that offset is the cursor for
// the next, older page. hasMore is false once the beginning of the file is
// reached.
func readLogPage(path string, before int64, maxLines int) ([]logLine, int64, bool, error) {
	if maxLines <= 0 || maxLines > logTailMaxLines {
		maxLines = logTailMaxLines
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, 0, false, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	size := info.Size()
	cursor := before
	if cursor <= 0 || cursor > size {
		cursor = size
	}
	result := make([]logLine, 0, maxLines)
	for len(result) < maxLines {
		entries, nextBefore, hasMore, err := readLogWindow(file, cursor, maxLines-len(result))
		if err != nil {
			return result, nextBefore, hasMore, err
		}
		result = append(entries, result...)
		if !hasMore || nextBefore <= 0 || nextBefore >= cursor {
			return result, nextBefore, false, nil
		}
		cursor = nextBefore
	}
	return result, cursor, cursor > 0, nil
}

// readLogWindow reads one 512 KiB window ending at end (exclusive) and keeps its
// newest maxLines complete lines. nextBefore points at the first kept line.
func readLogWindow(file *os.File, end int64, maxLines int) ([]logLine, int64, bool, error) {
	info, err := file.Stat()
	if err != nil {
		return nil, 0, false, err
	}
	size := info.Size()
	if end <= 0 || end > size {
		end = size
	}
	start := end - logTailBytes
	if start < 0 {
		start = 0
	}
	if _, err := file.Seek(start, io.SeekStart); err != nil {
		return nil, 0, false, err
	}
	reader := bufio.NewReaderSize(io.LimitReader(file, end-start), 64<<10)
	pos := start
	if start > 0 {
		// Drop the first, possibly partial line.
		raw, readErr := reader.ReadString('\n')
		pos += int64(len(raw))
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				return nil, 0, false, nil
			}
			return nil, start, true, readErr
		}
	}
	type positionedLine struct {
		line  logLine
		start int64
	}
	entries := make([]positionedLine, 0, maxLines)
	for {
		lineStart := pos
		raw, readErr := reader.ReadString('\n')
		pos += int64(len(raw))
		text := strings.TrimRight(raw, "\r\n")
		if text != "" {
			if len(text) > logLineMaxBytes {
				text = clipUTF8(text, logLineMaxBytes)
			}
			entries = append(entries, positionedLine{line: parseLogLine(text), start: lineStart})
		}
		if readErr != nil {
			if errors.Is(readErr, io.EOF) {
				break
			}
			return nil, lineStart, true, readErr
		}
	}
	if len(entries) > maxLines {
		entries = entries[len(entries)-maxLines:]
	}
	if len(entries) == 0 {
		if start > 0 {
			// No complete line in this window; jump to the previous one.
			return []logLine{}, start, true, nil
		}
		return []logLine{}, 0, false, nil
	}
	lines := make([]logLine, len(entries))
	for index := range entries {
		lines[index] = entries[index].line
	}
	nextBefore := entries[0].start
	return lines, nextBefore, nextBefore > 0, nil
}

func parseLogLine(line string) logLine {
	var attributes map[string]json.RawMessage
	if err := json.Unmarshal([]byte(line), &attributes); err != nil {
		return logLine{Level: "raw", Message: line}
	}
	entry := logLine{Fields: make(map[string]string)}
	for key, raw := range attributes {
		value := rawLogValue(raw)
		switch strings.ToLower(key) {
		case "time":
			entry.Time = value
		case "level":
			entry.Level = strings.ToUpper(value)
		case "msg", "message":
			entry.Message = value
		case "component":
			entry.Component = value
		default:
			if value != "" {
				entry.Fields[key] = value
			}
		}
	}
	if entry.Level == "" {
		entry.Level = "INFO"
	}
	if entry.Message == "" && entry.Fields["error"] != "" {
		entry.Message = entry.Fields["error"]
	}
	if len(entry.Fields) == 0 {
		entry.Fields = nil
	}
	return entry
}

// clipUTF8 cuts a byte-limited prefix without leaving half a rune.
func clipUTF8(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(value[cut]) {
		cut--
	}
	return value[:cut] + "…"
}

func rawLogValue(raw json.RawMessage) string {
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}
	trimmed := strings.TrimSpace(string(raw))
	if len(trimmed) > 1000 {
		return trimmed[:1000] + "…"
	}
	return trimmed
}
