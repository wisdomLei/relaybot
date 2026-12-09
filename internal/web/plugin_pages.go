package web

import (
	"context"
	"net/http"
	"net/url"
	"strings"

	"github.com/wisdomLei/relaybot/internal/store"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// pluginPageViews reads one plugin's stored pages. online decides availability:
// an offline plugin keeps its rows for display but every link is disabled.
func (s *Server) pluginPageViews(ctx context.Context, pluginID string, online bool) []PluginPageView {
	rows, err := s.store.PluginPages(ctx, pluginID)
	if err != nil {
		s.logger.Warn("load plugin pages", "plugin", pluginID, "error", err)
		return nil
	}
	result := make([]PluginPageView, 0, len(rows))
	for _, page := range rows {
		title := strings.TrimSpace(page.Title)
		if title == "" {
			title = page.PageID
		}
		result = append(result, PluginPageView{
			ID: page.PageID, Title: title, Icon: page.Icon, URL: page.URL,
			Available: online && page.Available && page.URL != "",
		})
	}
	return result
}

// pluginPageAddresses lists the host's own listeners for the open-time safety
// check. Registration already refuses these, but a row can predate a config
// change, so the redirect route checks again.
func (s *Server) pluginPageAddresses() []string {
	addresses := []string{}
	for _, value := range []string{s.boundAddr, s.cfg.ListenAddr, s.cfg.PublicBaseURL} {
		if strings.TrimSpace(value) != "" {
			addresses = append(addresses, value)
		}
	}
	return addresses
}

// handlePluginPageOpen redirects the administrator to one registered plugin
// page. The host only links: it never embeds or proxies the page. An
// unavailable page goes back to /plugins with a notice.
func (s *Server) handlePluginPageOpen(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := strings.TrimSpace(r.PathValue("pluginId"))
	pageID := strings.TrimSpace(r.PathValue("pageId"))
	page, found, err := s.store.PluginPage(r.Context(), pluginID, pageID)
	if err != nil {
		s.logger.Warn("load plugin page", "plugin", pluginID, "page", pageID, "error", err)
		redirectPluginPages(w, r, "读取插件页面失败")
		return
	}
	if !found || !page.Available || page.URL == "" || !s.pluginOnline(pluginID) ||
		protocol.ValidatePageURL(page.URL) != nil ||
		protocol.PageURLTargetsHost(page.URL, s.pluginPageAddresses()) {
		redirectPluginPages(w, r, "插件页面不可用")
		return
	}
	if err := s.store.AddAudit(r.Context(), session.Actor, "plugin.page.open", pluginID, "page="+pageID); err != nil {
		s.logger.Warn("audit plugin page open", "plugin", pluginID, "page", pageID, "error", err)
	}
	http.Redirect(w, r, page.URL, http.StatusFound)
}

func redirectPluginPages(w http.ResponseWriter, r *http.Request, message string) {
	http.Redirect(w, r, "/plugins?err="+url.QueryEscape(message), http.StatusSeeOther)
}
