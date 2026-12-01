package web

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"relaybot/internal/store"
)

type settingsView struct {
	OwnerIDs   string
	AdminIDs   string
	AdminNames string
	BotNames   string
}

func (s *Server) handleSettings(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "设置")
	ctx := r.Context()
	data.Settings = settingsView{
		OwnerIDs: s.setting(ctx, "owner_ids"),
		AdminIDs: s.setting(ctx, "admin_ids"),
		BotNames: s.setting(ctx, "bot_names"),
	}
	data.Settings.AdminNames = s.describeIDs(ctx, data.Settings.AdminIDs)
	s.render(w, "settings.html", data)
}

func (s *Server) handleSettingsSave(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	ctx := r.Context()
	if err := s.store.SetSetting(ctx, "owner_ids", strings.TrimSpace(r.FormValue("owner_ids"))); err != nil {
		s.redirect(w, r, "", s.publicError(err))
		return
	}
	if err := s.store.SetSetting(ctx, "admin_ids", strings.TrimSpace(r.FormValue("admin_ids"))); err != nil {
		s.redirect(w, r, "", s.publicError(err))
		return
	}
	if err := s.store.SetSetting(ctx, "bot_names", strings.TrimSpace(r.FormValue("bot_names"))); err != nil {
		s.redirect(w, r, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(ctx, session.Actor, "settings.save", "", "")
	s.redirect(w, r, "设置已保存", "")
}

func (s *Server) handleStatusAPI(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	_ = session
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	payload := map[string]any{}
	if s.channels != nil {
		payload["channels"] = s.channels.Snapshot()
	}
	if s.tools != nil {
		payload["tools"] = s.tools.Snapshot()
	}
	if stats, err := s.store.Stats(ctx); err == nil {
		payload["stats"] = stats
	}
	if list, err := s.store.ListPlugins(ctx); err == nil {
		payload["plugins"] = list
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(payload)
}
