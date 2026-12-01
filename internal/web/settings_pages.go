package web

import (
	"context"
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"time"

	"relaybot/internal/store"
)

type devSessionView struct {
	ID           string
	PluginID     string
	Name         string
	Version      string
	HostLabel    string
	AttachedAt   time.Time
	LastActivity time.Time
	Capabilities string
	Commands     string
}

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

func (s *Server) handleDevBridge(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	w.Header().Set("Cache-Control", "no-store")
	data := s.baseData(r, session, "开发桥")
	data.DevEnabled = s.devSessions != nil
	data.DevAddr = s.devAddr
	data.DevToken = s.devToken
	data.DevAllowlist = strings.Join(s.devAllowlist, ", ")
	data.DevSessions = s.devSessionViews()
	if s.devSessions != nil {
		_ = s.store.AddAudit(r.Context(), session.Actor, "devbridge.view", "", "")
	}
	s.render(w, "dev.html", data)
}

func (s *Server) handleDevBridgeStatus(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	_ = session
	views := s.devSessionViews()
	payload := map[string]any{
		"enabled":   s.devSessions != nil,
		"addr":      s.devAddr,
		"allowlist": s.devAllowlist,
		"sessions":  views,
	}
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(payload)
}

func (s *Server) devSessionViews() []devSessionView {
	if s.devSessions == nil {
		return nil
	}
	snapshots := s.devSessions.Snapshot()
	sort.Slice(snapshots, func(i, j int) bool {
		return snapshots[i].AttachedAt.Before(snapshots[j].AttachedAt)
	})
	result := make([]devSessionView, 0, len(snapshots))
	for _, info := range snapshots {
		result = append(result, devSessionView{
			ID:           info.ID,
			PluginID:     info.PluginID,
			Name:         info.Name,
			Version:      info.Version,
			HostLabel:    info.HostLabel,
			AttachedAt:   info.AttachedAt,
			LastActivity: info.LastActivity,
			Capabilities: strings.Join(info.Capabilities, ", "),
			Commands:     strings.Join(info.Commands, ", "),
		})
	}
	return result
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
