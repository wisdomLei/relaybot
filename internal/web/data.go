package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"relaybot/internal/store"
)

// handleData renders the read-only SQL viewer: a schema browser on the left and
// a query editor with results on the right.
func (s *Server) handleData(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "数据")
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
