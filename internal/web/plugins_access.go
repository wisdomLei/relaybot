package web

import (
	"net/http"
	"strings"

	"github.com/wisdomLei/relaybot/internal/store"
)

// handlePluginAccessMode switches a plugin between whitelist and blacklist.
func (s *Server) handlePluginAccessMode(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	if !s.pluginOnline(pluginID) {
		s.redirect(w, r, "", "插件不在线")
		return
	}
	mode := strings.TrimSpace(r.FormValue("mode"))
	if mode != "whitelist" && mode != "blacklist" {
		s.redirect(w, r, "", "未知的访问模式")
		return
	}
	if err := s.store.SetPluginAccessMode(r.Context(), pluginID, mode); err != nil {
		s.logger.Warn("save plugin access mode", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "保存访问模式失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.access.set", pluginID, mode)
	s.redirect(w, r, "已保存访问模式", "")
}

// handlePluginAccessAdd appends one scoped conversation to the plugin list.
func (s *Server) handlePluginAccessAdd(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	if !s.pluginOnline(pluginID) {
		s.redirect(w, r, "", "插件不在线")
		return
	}
	conversationID := strings.TrimSpace(r.FormValue("conversation"))
	if conversationID == "" || len(conversationID) > 200 {
		s.redirect(w, r, "", "请选择要加入列表的会话")
		return
	}
	channelID, _ := splitScopedConversation(conversationID)
	if !s.channelRegistered(channelID) {
		s.redirect(w, r, "", "会话所属渠道不存在或未注册")
		return
	}
	if err := s.store.AddPluginAccessScope(r.Context(), pluginID, conversationID); err != nil {
		s.logger.Warn("add plugin access scope", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "保存访问列表失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.access.scope.add", pluginID, conversationID)
	s.redirect(w, r, "已加入访问列表", "")
}

func (s *Server) handlePluginAccessDelete(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	if !s.pluginOnline(pluginID) {
		s.redirect(w, r, "", "插件不在线")
		return
	}
	conversationID := strings.TrimSpace(r.FormValue("conversation"))
	if conversationID == "" || len(conversationID) > 200 {
		s.redirect(w, r, "", "缺少会话 ID")
		return
	}
	if err := s.store.DeletePluginAccessScope(r.Context(), pluginID, conversationID); err != nil {
		s.logger.Warn("delete plugin access scope", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "删除访问列表失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.access.scope.delete", pluginID, conversationID)
	s.redirect(w, r, "已移出访问列表", "")
}

// handlePluginDataScope decides whether the plugin may read history/media
// outside its conversation access list.
func (s *Server) handlePluginDataScope(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.handlePluginScope(w, r, session, "data_scope", "plugin.access.scope.data")
}

// handlePluginSendScope decides whether the plugin may send or recall outside
// its conversation access list.
func (s *Server) handlePluginSendScope(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.handlePluginScope(w, r, session, "send_scope", "plugin.access.scope.send")
}

func (s *Server) handlePluginScope(w http.ResponseWriter, r *http.Request, session store.AdminSession,
	column, auditAction string) {
	pluginID := r.PathValue("pluginId")
	if pluginID == "" {
		s.redirect(w, r, "", "缺少插件 ID")
		return
	}
	// A stored row proves the plugin registered at least once. Deciding its
	// scopes while it is offline is allowed and takes effect on next register.
	if _, found, err := s.store.PluginScopeState(r.Context(), pluginID); err != nil {
		s.logger.Warn("load plugin scopes", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "读取数据权限失败")
		return
	} else if !found {
		s.redirect(w, r, "", "该插件没有权限记录")
		return
	}
	scope := strings.TrimSpace(r.FormValue("scope"))
	if scope != "scoped" && scope != "all" {
		s.redirect(w, r, "", "未知的数据权限")
		return
	}
	if err := s.store.SetPluginScope(r.Context(), pluginID, column, scope); err != nil {
		s.logger.Warn("save plugin scope", "plugin", pluginID, "column", column, "error", err)
		s.redirect(w, r, "", "保存数据权限失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, auditAction, pluginID, scope)
	s.redirect(w, r, "已保存数据权限", "")
}

func (s *Server) pluginOnline(pluginID string) bool {
	if pluginID == "" {
		return false
	}
	for _, plugin := range s.pluginViews() {
		if plugin.ID == pluginID {
			return true
		}
	}
	return false
}
