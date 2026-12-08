package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/store"
)

// dataPreset is one shortcut query on the data page. Clicking it fills the SQL
// box and runs it; every statement is a SELECT, and the connection itself is
// read-only, so the shortcuts cannot widen what the viewer may do.
type dataPreset struct {
	Label string
	SQL   string
}

var dataPresets = []dataPreset{
	{Label: "最近 100 条消息", SQL: `SELECT id, timestamp, channel_id, conversation_id, sender_name, direction, message_type,
       substr(body, 1, 80) AS body, triggered_plugin, ignored, ignore_reason
FROM messages ORDER BY timestamp DESC, id DESC LIMIT 100`},
	{Label: "各渠道消息数", SQL: `SELECT channel_id,
       COUNT(*) AS messages,
       SUM(CASE WHEN direction='inbound' THEN 1 ELSE 0 END) AS inbound,
       SUM(CASE WHEN direction='outbound' THEN 1 ELSE 0 END) AS outbound,
       MAX(timestamp) AS last_seen
FROM messages GROUP BY channel_id ORDER BY messages DESC`},
	{Label: "会话与最近消息", SQL: `SELECT c.id AS conversation_id, c.chat_type, c.title, c.updated_at,
       (SELECT COUNT(*) FROM messages m WHERE m.conversation_id = c.id) AS messages
FROM conversations c ORDER BY c.updated_at DESC LIMIT 100`},
	{Label: "在线适配器与渠道", SQL: `SELECT key, value, updated_at
FROM settings WHERE key LIKE 'channel.%' ORDER BY key`},
	{Label: "插件访问列表", SQL: `SELECT a.plugin_id, a.mode, a.updated_at,
       (SELECT COUNT(*) FROM plugin_access_scopes s WHERE s.plugin_id = a.plugin_id) AS scopes
FROM plugin_access a ORDER BY a.plugin_id`},
	{Label: "插件访问会话", SQL: `SELECT plugin_id, scoped_conversation_id
FROM plugin_access_scopes ORDER BY plugin_id, scoped_conversation_id`},
	{Label: "审计最近 50 条", SQL: `SELECT created_at, actor, action, subject, detail
FROM audit_logs ORDER BY id DESC LIMIT 50`},
	{Label: "最近错误", SQL: `SELECT created_at, source, message, detail
FROM error_logs ORDER BY id DESC LIMIT 50`},
}

// handleData renders the read-only SQL viewer: a schema browser on the left and
// a query editor with results on the right.
func (s *Server) handleData(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "数据")
	data.DataPresets = dataPresets
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	schema, err := s.store.Schema(ctx)
	if err != nil {
		data.Error = s.publicError(err)
	}
	data.DataSchema = schema
	s.render(w, "data.html", data)
}

// handleDataQuery runs one read-only statement and returns its rows as JSON.
// The connection itself is opened in mode=ro, so even a mistake cannot write.
func (s *Server) handleDataQuery(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	_ = session
	statement := strings.TrimSpace(r.FormValue("sql"))
	payload := map[string]any{"ok": false}
	if statement == "" {
		payload["error"] = "请输入 SQL"
		writeJSON(w, payload)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	result, err := s.store.QueryReadOnly(ctx, statement, 500)
	if err != nil {
		payload["error"] = s.publicError(err)
		writeJSON(w, payload)
		return
	}
	payload["ok"] = true
	payload["columns"] = result.Columns
	payload["rows"] = result.Rows
	payload["truncated"] = result.Truncated
	payload["elapsed_ms"] = result.Elapsed.Milliseconds()
	writeJSON(w, payload)
}

func writeJSON(w http.ResponseWriter, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(payload)
}
