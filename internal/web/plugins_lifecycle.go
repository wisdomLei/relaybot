package web

import (
	"net/http"
	"strings"

	"github.com/wisdomLei/relaybot/internal/store"
)

// handlePluginUninstall removes a plugin's host state. The runtime stops a live
// plugin first; the data disposition decides whether the plugin directory is
// kept, archived or deleted.
func (s *Server) handlePluginUninstall(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("pluginId")
	disposition := strings.TrimSpace(r.FormValue("data"))
	if pluginID == "" {
		s.redirect(w, r, "", "缺少插件 ID")
		return
	}
	switch disposition {
	case "keep", "archive", "delete":
	default:
		s.redirect(w, r, "", "请选择插件数据的处置方式")
		return
	}
	if disposition == "delete" && strings.TrimSpace(r.FormValue("confirm")) != pluginID {
		s.redirect(w, r, "", "清除插件数据需要输入插件 ID 确认")
		return
	}
	if s.pluginUninstaller == nil {
		s.redirect(w, r, "", "宿主未配置插件卸载")
		return
	}
	// Allow uninstalling a plugin that is currently offline but has host rows
	// from an earlier registration, or an installation record from a package
	// the administrator just installed.
	_, known, err := s.store.PluginScopeState(r.Context(), pluginID)
	if err != nil {
		s.logger.Warn("load plugin before uninstall", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "读取插件状态失败")
		return
	}
	if !known {
		if _, installed, installErr := s.store.PluginInstallation(r.Context(), pluginID); installErr != nil {
			s.logger.Warn("load plugin installation before uninstall", "plugin", pluginID, "error", installErr)
			s.redirect(w, r, "", "读取安装记录失败")
			return
		} else if installed {
			known = true
		}
	}
	if !known && !s.pluginOnline(pluginID) {
		s.redirect(w, r, "", "没有这个插件的记录")
		return
	}
	if err := s.pluginUninstaller(r.Context(), pluginID, disposition); err != nil {
		s.logger.Warn("uninstall plugin", "plugin", pluginID, "error", err)
		s.redirect(w, r, "", "卸载失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.uninstall", pluginID, disposition)
	s.redirect(w, r, "已卸载插件（数据处置："+disposition+"）", "")
}
