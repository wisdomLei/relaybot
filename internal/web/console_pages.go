package web

import (
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"relaybot/internal/domain"
	"relaybot/internal/store"
)

type consoleView struct {
	PluginID        string
	PluginName      string
	Scope           string
	Status          string
	Tag             string
	ScopeTitle      string
	Scopes          []domain.AdminScope
	Tags            []domain.AdminTag
	Entries         []domain.AdminEntryView
	Total           int
	Page            int
	PageSize        int
	Pages           int
	TotalRecords    int
	PendingRecords  int
	ApprovedRecords int
	ReturnURL       string
	PrevURL         string
	NextURL         string
	Error           string

	// Self-rendered workbench (console.mode = "html").
	HTMLMode     bool
	FrameURL     string
	ConsoleTitle string
}

const consolePageSize = 24

func (s *Server) handlePluginConsole(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	id := r.PathValue("id")
	plugin, found, err := s.store.GetPlugin(r.Context(), id)
	if err != nil || !found {
		s.redirect(w, r, "", "插件不存在")
		return
	}
	if console, ok := manifestConsole(plugin); ok {
		query := r.URL.RawQuery
		if len(query) > consoleQueryLimit {
			query = query[:consoleQueryLimit]
		}
		frameURL := "/plugins/" + url.PathEscape(id) + "/console/ui"
		if query != "" {
			frameURL += "?" + query
		}
		view := consoleView{
			PluginID: id, PluginName: plugin.Name, HTMLMode: true,
			FrameURL:     frameURL,
			ConsoleTitle: nonEmptyText(strings.TrimSpace(console.Title), plugin.Name+" 工作台"),
		}
		w.Header().Set("Cache-Control", "no-store")
		data := s.baseData(r, session, view.ConsoleTitle)
		data.Console = view
		s.render(w, "console_frame.html", data)
		return
	}
	query := r.URL.Query()
	view := consoleView{
		PluginID: id, PluginName: plugin.Name,
		Scope:    strings.TrimSpace(query.Get("scope")),
		Status:   normalizeConsoleStatus(query.Get("status")),
		Tag:      strings.TrimSpace(query.Get("tag")),
		Page:     parseConsolePage(query.Get("page")),
		PageSize: consolePageSize,
	}
	scopes, err := s.pluginAdmin(r.Context(), id, domain.AdminRequest{Action: "scopes"})
	if err != nil {
		view.Error = s.publicError(err)
	} else {
		view.Scopes = scopes.Scopes
		view.Tags = scopes.Tags
		for _, scope := range scopes.Scopes {
			view.TotalRecords += scope.Approved + scope.Pending
			view.PendingRecords += scope.Pending
			view.ApprovedRecords += scope.Approved
			if view.Scope != "" && scope.ID == view.Scope {
				view.ScopeTitle = nonEmptyText(scope.Title, scope.ID)
			}
		}
	}
	if view.Scope == "" {
		view.ScopeTitle = "全部会话"
	} else if view.ScopeTitle == "" {
		view.ScopeTitle = view.Scope
	}
	if view.Error == "" {
		entries, loadErr := s.loadConsoleEntries(r, id, view)
		if loadErr != nil {
			view.Error = s.publicError(loadErr)
		} else {
			view.Total = entries.Total
			view.Pages = pageCount(entries.Total, view.PageSize)
			if view.Page > view.Pages {
				view.Page = view.Pages
				entries, loadErr = s.loadConsoleEntries(r, id, view)
				if loadErr != nil {
					view.Error = s.publicError(loadErr)
				}
			}
			view.Entries = entries.Entries
		}
	}
	view.ReturnURL = consoleURL(id, view.Scope, view.Status, view.Tag, view.Page)
	if view.Page > 1 {
		view.PrevURL = consoleURL(id, view.Scope, view.Status, view.Tag, view.Page-1)
	}
	if view.Page < view.Pages {
		view.NextURL = consoleURL(id, view.Scope, view.Status, view.Tag, view.Page+1)
	}
	s.enrichConsoleNames(r.Context(), &view)
	data := s.baseData(r, session, plugin.Name+" 控制台")
	data.Console = view
	s.render(w, "console.html", data)
}

func (s *Server) loadConsoleEntries(r *http.Request, pluginID string, view consoleView) (domain.AdminResponse, error) {
	offset := (view.Page - 1) * view.PageSize
	if offset < 0 {
		offset = 0
	}
	return s.pluginAdmin(r.Context(), pluginID, domain.AdminRequest{
		Action: "entries", Scope: view.Scope, Status: view.Status, Tag: view.Tag,
		Limit: view.PageSize, Offset: offset,
	})
}

func (s *Server) handlePluginConsoleDecision(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	entryID := strings.TrimSpace(r.FormValue("entry_id"))
	s.runConsoleAction(w, r, session, strings.TrimSpace(r.FormValue("action")), []string{entryID})
}

func (s *Server) handlePluginConsoleBatch(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	_ = r.ParseForm()
	s.runConsoleAction(w, r, session, strings.TrimSpace(r.FormValue("action")), consoleEntryIDs(r.PostForm["entry_id"]))
}

func (s *Server) handlePluginConsoleTags(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := r.PathValue("id")
	entryID := strings.TrimSpace(r.FormValue("entry_id"))
	tags := strings.Fields(r.FormValue("tags"))
	if entryID == "" || len(tags) == 0 {
		s.redirectConsole(w, r, pluginID, "", "记录编号和标签都不能为空")
		return
	}
	response, err := s.pluginAdmin(r.Context(), pluginID, domain.AdminRequest{
		Action: "tags", ID: entryID, Tags: tags, Actor: session.Actor,
	})
	if err != nil {
		s.redirectConsole(w, r, pluginID, "", s.publicError(err))
		return
	}
	if !response.OK {
		s.redirectConsole(w, r, pluginID, "", nonEmptyText(response.Error, "更新标签失败"))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.console.tags", pluginID, entryID)
	s.redirectConsole(w, r, pluginID, nonEmptyText(response.Message, "标签已更新"), "")
}

func (s *Server) runConsoleAction(w http.ResponseWriter, r *http.Request, session store.AdminSession, action string, ids []string) {
	pluginID := r.PathValue("id")
	switch action {
	case "approve", "reject", "delete":
	default:
		s.redirectConsole(w, r, pluginID, "", "未知的控制台操作")
		return
	}
	if len(ids) == 0 {
		s.redirectConsole(w, r, pluginID, "", "请至少选择一条记录")
		return
	}
	if len(ids) > 100 {
		s.redirectConsole(w, r, pluginID, "", "一次最多处理 100 条记录")
		return
	}
	request := domain.AdminRequest{Action: action, Actor: session.Actor}
	if len(ids) == 1 {
		request.ID = ids[0]
	} else {
		request.IDs = ids
	}
	response, err := s.pluginAdmin(r.Context(), pluginID, request)
	if err != nil {
		s.redirectConsole(w, r, pluginID, "", s.publicError(err))
		return
	}
	if !response.OK {
		s.redirectConsole(w, r, pluginID, "", nonEmptyText(response.Error, "操作失败"))
		return
	}
	auditAction := "plugin.console." + action
	detail := ids[0]
	if len(ids) > 1 {
		auditAction = "plugin.console.batch." + action
		detail = fmt.Sprintf("%d 条", len(ids))
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, auditAction, pluginID, detail)
	s.redirectConsole(w, r, pluginID, nonEmptyText(response.Message, "操作完成"), "")
}

func (s *Server) redirectConsole(w http.ResponseWriter, r *http.Request, pluginID, message, problem string) {
	target := sanitizeConsoleReturn(pluginID, r.FormValue("return"))
	if parsed, err := url.Parse(target); err == nil {
		query := parsed.Query()
		if message != "" {
			query.Set("msg", message)
		}
		if problem != "" {
			query.Set("err", problem)
		}
		parsed.RawQuery = query.Encode()
		target = parsed.String()
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func sanitizeConsoleReturn(pluginID, raw string) string {
	fallback := consoleURL(pluginID, "", "", "", 1)
	raw = strings.TrimSpace(raw)
	if raw == "" || len(raw) > 1024 {
		return fallback
	}
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme != "" || parsed.Host != "" {
		return fallback
	}
	if parsed.Path != "/plugins/"+pluginID+"/console" {
		return fallback
	}
	query := parsed.Query()
	return consoleURL(pluginID,
		strings.TrimSpace(query.Get("scope")),
		normalizeConsoleStatus(query.Get("status")),
		strings.TrimSpace(query.Get("tag")),
		parseConsolePage(query.Get("page")))
}

func consoleEntryIDs(values []string) []string {
	ids := make([]string, 0, len(values))
	seen := make(map[string]bool, len(values))
	for _, value := range values {
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(value), "#"))
		if id == "" || len(id) > 128 || seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}
	return ids
}

func normalizeConsoleStatus(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "pending", "approved":
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return ""
	}
}

func parseConsolePage(value string) int {
	page, err := strconv.Atoi(strings.TrimSpace(value))
	if err != nil || page < 1 {
		return 1
	}
	if page > 10000 {
		return 10000
	}
	return page
}

func pageCount(total, pageSize int) int {
	if total <= 0 || pageSize <= 0 {
		return 1
	}
	return (total + pageSize - 1) / pageSize
}

func consoleURL(pluginID, scope, status, tag string, page int) string {
	values := url.Values{}
	for key, value := range map[string]string{"scope": scope, "status": status, "tag": tag} {
		if value != "" {
			values.Set(key, value)
		}
	}
	if page > 1 {
		values.Set("page", strconv.Itoa(page))
	}
	target := "/plugins/" + url.PathEscape(pluginID) + "/console"
	if encoded := values.Encode(); encoded != "" {
		target += "?" + encoded
	}
	return target
}
