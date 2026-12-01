package web

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
	"relaybot/internal/pluginhost"
	"relaybot/internal/store"
	"strconv"
	"strings"
	"time"
)

type pluginView struct {
	Plugin       domain.Plugin
	Keywords     []domain.KeywordSpec
	Commands     []commandView
	Capabilities []capabilityView
	ACLText      string
	HasConsole   bool
	Source       string
	InstallKind  string
	UploadedAt   time.Time
	Overridden   bool
	CanReset     bool
	CanUninstall bool
	// GlobalEnabled is the plugin-wide permission switch. It is independent
	// from whether the supervised process is running.
	GlobalEnabled bool
	GlobalSet     bool
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	if r.URL.Path != "/" {
		http.NotFound(w, r)
		return
	}
	data := s.baseData(r, session, "总览")
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	data.Channels, data.ChannelsOnline = s.channelViews()
	if len(data.Channels) > 0 && data.ChannelsOnline < len(data.Channels) {
		// Replace the previous inline script, which the CSP always blocked.
		data.Refresh = 15
	}
	if stats, err := s.store.Stats(ctx); err == nil {
		data.Stats = stats
	}
	if list, err := s.store.ListPlugins(ctx); err == nil {
		data.PluginCount = len(list)
	}
	s.render(w, "dashboard.html", data)
}

func (s *Server) handlePlugins(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "插件")
	ctx := r.Context()
	list, err := s.store.ListPlugins(ctx)
	if err != nil {
		data.Error = s.publicError(err)
	}
	for _, plugin := range list {
		keywords, _ := s.store.PluginKeywords(ctx, plugin.ID)
		commands, _ := s.store.PluginCommands(ctx, plugin.ID)
		state := s.plugins.InstallState(plugin.ID)
		// Without an explicit global policy the process switch is the effective
		// state. A freshly installed plugin starts stopped, so the dot must be
		// grey until an admin turns it on instead of claiming it is globally
		// enabled while nothing can answer.
		globalEnabled, globalSet := plugin.Enabled, false
		if policy, found, err := s.store.GetPluginPolicy(ctx, plugin.ID, ""); err == nil && found {
			globalEnabled, globalSet = policy.Enabled, true
		}
		views := commandViews(commands)
		if len(views) == 0 {
			views = manifestCommandViews(plugin.ManifestJSON)
		}
		data.Plugins = append(data.Plugins, pluginView{
			Plugin: plugin, Keywords: keywords, Commands: views,
			Capabilities: pluginCapabilityViews(plugin),
			HasConsole:   strings.Contains(strings.ToLower(plugin.DescriptorJSON+plugin.ManifestJSON), domain.CapabilityAdmin),
			Source:       state.Source, InstallKind: state.InstallKind, UploadedAt: state.UploadedAt,
			Overridden: state.Overridden, CanReset: state.Overridden && !plugin.System,
			CanUninstall:  !plugin.Builtin && !plugin.System,
			GlobalEnabled: globalEnabled, GlobalSet: globalSet,
		})
	}
	s.render(w, "plugins.html", data)
}

func (s *Server) handlePluginEnable(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.pluginToggle(w, r, session, true)
}

func (s *Server) handlePluginDisable(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.pluginToggle(w, r, session, false)
}

func (s *Server) pluginToggle(w http.ResponseWriter, r *http.Request, session store.AdminSession, enabled bool) {
	id := r.PathValue("id")
	if err := s.plugins.SetEnabled(r.Context(), id, enabled); err != nil {
		s.redirect(w, r, "", s.publicError(err))
		return
	}
	action := "plugin.disable"
	if enabled {
		action = "plugin.enable"
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, action, id, "")
	s.redirect(w, r, "插件状态已更新", "")
}

func (s *Server) handlePluginGlobal(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	id := r.PathValue("id")
	record, found, err := s.store.GetPlugin(r.Context(), id)
	if err != nil || !found {
		s.respondAction(w, r, "", "插件不存在")
		return
	}
	enabled := formEnabled(r.FormValue("enabled"))
	mention := domain.MentionInherit
	if policy, found, err := s.store.GetPluginPolicy(r.Context(), id, ""); err == nil && found {
		mention = policy.Mention
	}
	if err := s.store.SetPluginPolicy(r.Context(), id, "", enabled, mention); err != nil {
		s.respondAction(w, r, "", s.publicError(err))
		return
	}
	message := "已全局启用"
	if !enabled {
		message = "已全局停用"
	}
	// The permission switch never stops the process, but an enabling action
	// should make sure a previously stopped plugin can actually answer.
	if enabled && s.plugins != nil {
		if !record.Enabled {
			if err := s.plugins.SetEnabled(r.Context(), id, true); err != nil {
				message += "，但插件进程启动失败：" + s.publicError(err)
			}
		} else if record.Status != "running" {
			if err := s.plugins.StartPlugin(r.Context(), id); err != nil {
				message += "，但插件进程启动失败：" + s.publicError(err)
			}
		}
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.global", id,
		"enabled="+strconv.FormatBool(enabled))
	s.respondAction(w, r, message, "")
}

func (s *Server) handlePluginReorder(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	raw := strings.TrimSpace(r.FormValue("order"))
	if raw == "" {
		s.respondAction(w, r, "", "排序列表不能为空")
		return
	}
	seen := make(map[string]bool)
	ids := make([]string, 0, 16)
	for _, part := range strings.Split(raw, ",") {
		id := strings.TrimSpace(part)
		if id == "" || seen[id] {
			continue
		}
		if _, found, err := s.store.GetPlugin(r.Context(), id); err != nil || !found {
			s.respondAction(w, r, "", "插件不存在："+id)
			return
		}
		seen[id] = true
		ids = append(ids, id)
	}
	if err := s.store.SetPluginSortOrders(r.Context(), ids); err != nil {
		s.respondAction(w, r, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.reorder", "", strings.Join(ids, ","))
	s.respondAction(w, r, "排序已保存", "")
}

// respondAction answers fetch-style callers with JSON and plain form posts with
// a redirect, so the same handler works with and without JavaScript.
func (s *Server) respondAction(w http.ResponseWriter, r *http.Request, message, problem string) {
	if wantsJSON(r) {
		payload := map[string]any{"ok": problem == ""}
		if message != "" {
			payload["message"] = message
		}
		if problem != "" {
			payload["error"] = problem
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	s.redirect(w, r, message, problem)
}

func (s *Server) handlePluginReload(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	id := r.PathValue("id")
	if err := s.plugins.Reload(r.Context(), id); err != nil {
		s.respondAction(w, r, "", "热重载失败："+s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.reload", id, "")
	s.respondAction(w, r, "插件已热重载", "")
}

func (s *Server) handlePluginUploadNew(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.uploadPlugin(w, r, session, "")
}

func (s *Server) handlePluginUploadExisting(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	s.uploadPlugin(w, r, session, r.PathValue("id"))
}

func (s *Server) uploadPlugin(w http.ResponseWriter, r *http.Request, session store.AdminSession, expectID string) {
	file, header, err := r.FormFile("file")
	if err != nil {
		s.respondAction(w, r, "", "请选择插件 zip 或 exe 文件")
		return
	}
	defer file.Close()
	kind, err := pluginUploadKind(file)
	if err != nil {
		s.respondAction(w, r, "", err.Error())
		return
	}
	if expectID == "" && kind == pluginhost.InstallKindExe {
		s.respondAction(w, r, "", "安装新插件请上传 zip 包")
		return
	}
	ctx := r.Context()
	var result pluginhost.InstallResult
	if kind == pluginhost.InstallKindZip {
		result, err = s.plugins.InstallZip(ctx, expectID, file, header.Size)
	} else {
		result, err = s.plugins.ReplaceExecutable(ctx, expectID, file, header.Size)
	}
	if err != nil {
		_ = s.store.AddAudit(ctx, session.Actor, "plugin.upload.failed", expectID, "kind="+string(kind))
		s.respondAction(w, r, "", pluginUploadError(err))
		return
	}
	action := "plugin.update"
	if result.Action == "installed" {
		action = "plugin.install"
	}
	detail := fmt.Sprintf("kind=%s version=%s sha=%s", kind, result.Version, shortHash(result.SHA256))
	_ = s.store.AddAudit(ctx, session.Actor, action, result.PluginID, detail)
	s.respondAction(w, r, pluginUploadMessage(result), "")
}

func (s *Server) handlePluginReset(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	id := r.PathValue("id")
	result, err := s.plugins.ResetToBuiltin(r.Context(), id)
	if err != nil {
		s.respondAction(w, r, "", pluginUploadError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.reset", id, "version="+result.Version)
	s.respondAction(w, r, "已还原内置版本", "")
}

func (s *Server) handlePluginUninstall(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	id := r.PathValue("id")
	if err := s.plugins.Uninstall(r.Context(), id); err != nil {
		s.respondAction(w, r, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.uninstall", id, "")
	s.respondAction(w, r, "插件已卸载（数据目录已保留）", "")
}

func pluginUploadKind(file io.ReadSeeker) (pluginhost.InstallKind, error) {
	header := make([]byte, 4)
	read, _ := io.ReadFull(file, header)
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return "", errors.New("无法读取上传文件")
	}
	if read >= 2 && header[0] == 'M' && header[1] == 'Z' {
		return pluginhost.InstallKindExe, nil
	}
	if read >= 2 && header[0] == 'P' && header[1] == 'K' {
		return pluginhost.InstallKindZip, nil
	}
	return "", errors.New("只支持 .zip 或 .exe 插件包")
}

func pluginUploadMessage(result pluginhost.InstallResult) string {
	switch result.Action {
	case "installed":
		return "插件已安装（默认停用），请在列表中启用"
	case "reset":
		return "已还原内置版本"
	}
	if !result.Restarted {
		return "插件已更新到 v" + result.Version + "（当前停用，启用后生效）"
	}
	return "插件已更新到 v" + result.Version + " 并已重启"
}

func pluginUploadError(err error) string {
	if err == nil {
		return ""
	}
	var rollback *pluginhost.RollbackError
	if errors.As(err, &rollback) {
		return truncateText("更新失败，已回滚到上一版本："+err.Error(), 300)
	}
	return truncateText(err.Error(), 300)
}

func shortHash(hash string) string {
	if len(hash) <= 12 {
		return hash
	}
	return hash[:12]
}

func truncateText(value string, limit int) string {
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit]) + "…"
}

func (s *Server) handlePluginSettings(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	id := r.PathValue("id")
	record, found, err := s.store.GetPlugin(r.Context(), id)
	if err != nil || !found {
		s.respondAction(w, r, "", "插件不存在")
		return
	}
	order, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("sort_order")))
	timeout, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("timeout_seconds")))
	concurrency, _ := strconv.Atoi(strings.TrimSpace(r.FormValue("concurrency")))
	// The permission switch is a separate form now; keep the process lifecycle
	// flag unless an explicit enabled field came with this request.
	enabled := record.Enabled
	if r.Form.Has("enabled") || r.FormValue("enabled_present") != "" {
		enabled = formEnabled(r.FormValue("enabled"))
	}
	if err := s.plugins.UpdateSettings(r.Context(), id, order, timeout, concurrency, enabled); err != nil {
		s.respondAction(w, r, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.settings", id, "")
	s.respondAction(w, r, "插件设置已保存", "")
}

func (s *Server) handlePluginKeywords(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	id := r.PathValue("id")
	if _, found, err := s.store.GetPlugin(r.Context(), id); err != nil || !found {
		s.redirect(w, r, "", "插件不存在")
		return
	}
	var keywords []domain.KeywordSpec
	for _, line := range strings.Split(r.FormValue("keywords"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		keyword, alias, _ := strings.Cut(line, "|")
		keyword = strings.TrimSpace(keyword)
		if keyword == "" {
			continue
		}
		keywords = append(keywords, domain.KeywordSpec{Keyword: keyword, Alias: strings.TrimSpace(alias)})
	}
	if err := s.store.ReplacePluginKeywords(r.Context(), id, keywords); err != nil {
		s.redirect(w, r, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.keywords", id, "")
	s.redirect(w, r, "关键字已保存", "")
}

func (s *Server) handlePluginACL(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	id := r.PathValue("id")
	if _, found, err := s.store.GetPlugin(r.Context(), id); err != nil || !found {
		s.redirect(w, r, "", "插件不存在")
		return
	}
	var rules []domain.ACLRule
	for number, line := range strings.Split(r.FormValue("acl"), "\n") {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			continue
		}
		if len(fields) < 2 {
			s.redirect(w, r, "", "ACL 第 "+strconv.Itoa(number+1)+" 行格式无效")
			return
		}
		effect, scope := strings.ToLower(fields[0]), strings.ToLower(fields[1])
		if effect != "allow" && effect != "deny" {
			s.redirect(w, r, "", "ACL effect 只能是 allow 或 deny")
			return
		}
		switch scope {
		case "group", "member", "role":
		default:
			s.redirect(w, r, "", "ACL scope 只能是 group、member 或 role")
			return
		}
		rule := domain.ACLRule{PluginID: id, Effect: effect, Scope: scope}
		if len(fields) > 2 {
			rule.GroupID = fields[2]
		}
		if len(fields) > 3 {
			rule.Subject = fields[3]
		}
		rules = append(rules, rule)
	}
	if err := s.store.ReplaceACLRules(r.Context(), id, rules); err != nil {
		s.redirect(w, r, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "plugin.acl", id, "")
	s.redirect(w, r, "权限规则已保存", "")
}

// pluginAdmin invokes a plugin's generic admin capability.
func (s *Server) pluginAdmin(ctx context.Context, pluginID string, request domain.AdminRequest) (domain.AdminResponse, error) {
	if s.admin == nil {
		return domain.AdminResponse{}, errors.New("插件控制器不可用")
	}
	request.Version = "1"
	payload, err := json.Marshal(request)
	if err != nil {
		return domain.AdminResponse{}, err
	}
	result, err := s.admin.CallAdmin(ctx, pluginID, pluginabi.CapabilityRequest{
		Name: domain.CapabilityAdmin, ContentType: "application/json", Payload: payload,
	})
	if err != nil {
		return domain.AdminResponse{}, err
	}
	var response domain.AdminResponse
	if err := json.Unmarshal(result.Payload, &response); err != nil {
		return response, errors.New("插件返回了无效的控制台数据")
	}
	if !response.OK {
		if response.Error == "" {
			response.Error = "插件拒绝了控制台请求"
		}
		return response, errors.New(response.Error)
	}
	return response, nil
}
