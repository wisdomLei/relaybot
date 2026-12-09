package web

import (
	"context"
	"net/http"
	"sort"
	"strings"

	"github.com/wisdomLei/relaybot/internal/store"
)

// loadPluginToolGrants fills each online plugin's callee view: the other online
// plugins whose tools it may receive, with the current grant state per tool.
func (s *Server) loadPluginToolGrants(ctx context.Context, plugins []PluginView) {
	online := make(map[string]*PluginView, len(plugins))
	for index := range plugins {
		view := &plugins[index]
		if view.Registered && len(view.Tools) > 0 {
			online[view.ID] = view
		}
	}
	for index := range plugins {
		callee := &plugins[index]
		if !callee.Registered || len(callee.Tools) == 0 {
			continue
		}
		grants, err := s.store.PluginToolGrants(ctx, callee.ID)
		if err != nil {
			s.logger.Warn("load plugin tool grants", "plugin", callee.ID, "error", err)
			continue
		}
		granted := make(map[string]map[string]bool, len(grants))
		for _, grant := range grants {
			if granted[grant.CallerPlugin] == nil {
				granted[grant.CallerPlugin] = make(map[string]bool)
			}
			granted[grant.CallerPlugin][grant.Tool] = true
		}
		var callers []ToolGrantCallerView
		for callerID, caller := range online {
			if callerID == callee.ID {
				continue
			}
			entry := ToolGrantCallerView{CallerID: callerID, CallerName: caller.DisplayName}
			whole := true
			for _, tool := range caller.Tools {
				allowed := granted[callerID][tool.Name]
				if !allowed {
					whole = false
				}
				entry.Tools = append(entry.Tools, ToolGrantToolView{
					Name: tool.Name, Description: tool.Description, Granted: allowed,
				})
			}
			entry.Whole = whole && len(entry.Tools) > 0
			callers = append(callers, entry)
		}
		sort.Slice(callers, func(i, j int) bool { return callers[i].CallerID < callers[j].CallerID })
		callee.ToolGrants = callers
	}
}

// handlePluginToolGrant toggles one (caller, callee, tool) authorization.
func (s *Server) handlePluginToolGrant(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	calleeID := strings.TrimSpace(r.PathValue("pluginId"))
	callerID := strings.TrimSpace(r.FormValue("caller"))
	tool := strings.TrimSpace(r.FormValue("tool"))
	granted := r.FormValue("granted") == "1"
	if calleeID == "" || callerID == "" || tool == "" || callerID == calleeID {
		s.redirect(w, r, "", "缺少调用方或工具")
		return
	}
	callee := s.pluginViewByID(calleeID)
	if callee == nil || !callee.Registered {
		s.redirect(w, r, "", "被调用的插件不在线")
		return
	}
	caller := s.pluginViewByID(callerID)
	if caller == nil || !caller.Registered {
		s.redirect(w, r, "", "调用方插件不在线")
		return
	}
	if granted && !hasTool(caller, tool) {
		s.redirect(w, r, "", "调用方没有这个工具")
		return
	}
	if granted {
		if err := s.store.GrantPluginTool(r.Context(), callerID, calleeID, tool, session.Actor); err != nil {
			s.logger.Warn("grant plugin tool", "caller", callerID, "callee", calleeID, "tool", tool, "error", err)
			s.redirect(w, r, "", "保存授权失败")
			return
		}
		_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.tool.grant", calleeID, callerID+"."+tool)
		s.redirect(w, r, "已授权", "")
		return
	}
	if err := s.store.RevokePluginTool(r.Context(), callerID, calleeID, tool); err != nil {
		s.logger.Warn("revoke plugin tool", "caller", callerID, "callee", calleeID, "tool", tool, "error", err)
		s.redirect(w, r, "", "撤销授权失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.tool.revoke", calleeID, callerID+"."+tool)
	s.redirect(w, r, "已撤销", "")
}

// handlePluginToolGrantWhole grants or revokes every tool one caller currently
// declares. A later tool is not covered by an earlier whole-plugin grant.
func (s *Server) handlePluginToolGrantWhole(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	calleeID := strings.TrimSpace(r.PathValue("pluginId"))
	callerID := strings.TrimSpace(r.FormValue("caller"))
	granted := r.FormValue("granted") == "1"
	if calleeID == "" || callerID == "" || callerID == calleeID {
		s.redirect(w, r, "", "缺少调用方")
		return
	}
	callee := s.pluginViewByID(calleeID)
	if callee == nil || !callee.Registered {
		s.redirect(w, r, "", "被调用的插件不在线")
		return
	}
	caller := s.pluginViewByID(callerID)
	if caller == nil || !caller.Registered {
		s.redirect(w, r, "", "调用方插件不在线")
		return
	}
	if granted {
		tools := make([]string, 0, len(caller.Tools))
		for _, tool := range caller.Tools {
			tools = append(tools, tool.Name)
		}
		if len(tools) == 0 {
			s.redirect(w, r, "", "调用方没有工具")
			return
		}
		if err := s.store.GrantPluginTools(r.Context(), callerID, calleeID, tools, session.Actor); err != nil {
			s.logger.Warn("grant all plugin tools", "caller", callerID, "callee", calleeID, "error", err)
			s.redirect(w, r, "", "保存授权失败")
			return
		}
		_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.tool.grant.whole", calleeID,
			callerID+" tools="+strings.Join(tools, ","))
		s.redirect(w, r, "已授权整个插件当前的工具", "")
		return
	}
	if err := s.store.RevokePluginTools(r.Context(), callerID, calleeID); err != nil {
		s.logger.Warn("revoke all plugin tools", "caller", callerID, "callee", calleeID, "error", err)
		s.redirect(w, r, "", "撤销授权失败")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.tool.revoke.whole", calleeID, callerID)
	s.redirect(w, r, "已撤销整个插件的授权", "")
}

func (s *Server) pluginViewByID(pluginID string) *PluginView {
	for _, view := range s.pluginViews() {
		if view.ID == pluginID {
			found := view
			return &found
		}
	}
	return nil
}

func hasTool(view *PluginView, name string) bool {
	for _, tool := range view.Tools {
		if tool.Name == name {
			return true
		}
	}
	return false
}
