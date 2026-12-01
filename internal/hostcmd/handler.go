// Package hostcmd implements the host-owned /relaybot permission commands. It
// runs before plugin routing and never calls Core: every answer comes from
// SQLite, so a group whose plugins are disabled can still be repaired.
package hostcmd

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"relaybot/internal/directory"
	"relaybot/internal/domain"
	"relaybot/internal/perm"
	"relaybot/internal/router"
	"relaybot/internal/store"
)

// PluginToggler is the narrow supervisor surface needed for global on/off.
type PluginToggler interface {
	SetEnabled(ctx context.Context, id string, enabled bool) error
}

const cooldown = 2 * time.Second

type Request struct {
	UserID     string
	GroupID    string // current group, empty in private chats
	ChatType   string
	Tokens     []string // full slash tokens, including the root
	SenderName string
	// Mentions is the wxid list Core reported for this message. Commands that
	// target members act on every entry, so one message can cover several
	// people. It is authoritative; text "@name" copies are only decoration.
	Mentions []string
	// BotID is the bot's own wxid. It is removed from Mentions: triggering the
	// command by @-ing the bot must not make the bot the target.
	BotID string
	// BypassCooldown is set for AI tool calls: the tool loop caps the total
	// number of calls, so the per-user anti-spam window would only make a
	// multi-step request fail midway.
	BypassCooldown bool
}

type Handler struct {
	store    *store.Store
	plugins  PluginToggler
	resolver *perm.Resolver
	dir      directory.Resolver
	logger   *slog.Logger

	cooldown time.Duration

	mu   sync.Mutex
	last map[string]time.Time
}

// SetDirectory installs the group-name resolver. The host command handler does
// not import an adapter; the composition root injects the adapter's resolver.
func (h *Handler) SetDirectory(dir directory.Resolver) {
	h.dir = dir
}

func New(st *store.Store, plugins PluginToggler, resolver *perm.Resolver, logger *slog.Logger) *Handler {
	if logger == nil {
		logger = slog.Default()
	}
	return &Handler{
		store: st, plugins: plugins, resolver: resolver,
		logger:   logger.With("component", "hostcmd"),
		cooldown: cooldown,
		last:     make(map[string]time.Time),
	}
}

// Handle returns the reply text. It never returns an error: command failures
// are user-facing text, and internal errors are logged here.
func (h *Handler) Handle(ctx context.Context, req Request) string {
	if h == nil || h.store == nil {
		return "宿主命令不可用。"
	}
	if len(req.Tokens) == 0 || !router.IsHostRoot(req.Tokens[0]) {
		return h.helpText(perm.Identity{UserID: req.UserID, GroupID: req.GroupID}, req)
	}
	if !req.BypassCooldown && !h.allow(req.UserID) {
		return "操作太快，请 2 秒后再试。"
	}
	identity := perm.Identity{UserID: req.UserID, GroupID: req.GroupID, Groups: map[string]bool{}, Plugins: map[string]map[string]bool{}}
	if h.resolver != nil {
		resolved, err := h.resolver.Resolve(ctx, req.UserID, req.GroupID)
		if err != nil {
			h.logger.Warn("resolve identity", "error", err, "user", req.UserID)
			return "读取权限失败，请稍后再试。"
		}
		identity = resolved
	}
	args := req.Tokens[1:]
	if len(args) == 0 {
		return h.helpText(identity, req)
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "help", "帮助", "?":
		return h.helpText(identity, req)
	case "whoami", "我是谁":
		return h.whoami(ctx, identity, req)
	case "plugins", "插件":
		return h.listPlugins(ctx, identity, req, args[1:])
	case "perm", "策略":
		return h.perm(ctx, identity, req, args[1:])
	case "acl", "例外":
		return h.acl(ctx, identity, req, args[1:])
	case "grant", "授予":
		return h.grant(ctx, identity, req, args[1:], true)
	case "revoke", "撤销", "移除":
		return h.grant(ctx, identity, req, args[1:], false)
	case "plugin", "全局":
		return h.pluginToggle(ctx, identity, req, args[1:])
	default:
		return "未知宿主命令「" + args[0] + "」。\n" + h.helpText(identity, req)
	}
}

// Help returns the host command section for ordinary /help. It is empty for
// members without any management role, so plugin help stays uncluttered.
func (h *Handler) Help(ctx context.Context, userID, groupID string) string {
	if h == nil || h.store == nil {
		return ""
	}
	identity := perm.Identity{UserID: userID, GroupID: groupID, Groups: map[string]bool{}, Plugins: map[string]map[string]bool{}}
	if h.resolver != nil {
		resolved, err := h.resolver.Resolve(ctx, userID, groupID)
		if err == nil {
			identity = resolved
		}
	}
	if !identity.HasRole() {
		return ""
	}
	return h.helpText(identity, Request{UserID: userID, GroupID: groupID})
}

func (h *Handler) allow(userID string) bool {
	if strings.TrimSpace(userID) == "" {
		return true
	}
	if h.cooldown <= 0 {
		return true
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	now := time.Now()
	if len(h.last) > 1000 {
		for key, at := range h.last {
			if now.Sub(at) > 10*h.cooldown {
				delete(h.last, key)
			}
		}
	}
	if last, ok := h.last[userID]; ok && now.Sub(last) < h.cooldown {
		return false
	}
	h.last[userID] = now
	return true
}

type helpEntry struct {
	usage string
	desc  string
	allow func(perm.Identity) bool
}

func (h *Handler) helpText(identity perm.Identity, req Request) string {
	entries := []helpEntry{
		{"/relaybot whoami", "查看我在这里的角色", func(perm.Identity) bool { return true }},
		{"/relaybot plugins [群]", "查看各插件在群内的开关与唤醒策略", perm.Identity.HasRole},
		{"/relaybot perm get <插件> [群]", "查看插件在群内的策略", perm.Identity.HasRole},
		{"/relaybot perm set <插件> <on|off|inherit|require|never> [群]", "设置群内插件策略", perm.Identity.HasRole},
		{"/relaybot perm default <插件> <on|off|inherit|require|never>", "设置插件全局默认策略", isAdmin},
		{"/relaybot acl list <插件> [群]", "查看成员例外", perm.Identity.HasRole},
		{"/relaybot acl add <插件> <allow|deny> [@成员...] [群]", "添加成员例外", perm.Identity.HasRole},
		{"/relaybot acl remove <插件> [@成员...] [群]", "移除成员例外", perm.Identity.HasRole},
		{"/relaybot grant admin [@成员...]", "授予机器人管理员（仅 owner）", isOwner},
		{"/relaybot revoke admin [@成员...]", "撤销机器人管理员（仅 owner）", isOwner},
		{"/relaybot grant group-admin [@成员...] [群]", "授予群管理员", isAdmin},
		{"/relaybot revoke group-admin [@成员...] [群]", "撤销群管理员", isAdmin},
		{"/relaybot grant plugin-admin [@成员...] <插件> [群]", "授予插件管理员", canManagePluginAdmin},
		{"/relaybot revoke plugin-admin [@成员...] <插件> [群]", "撤销插件管理员", canManagePluginAdmin},
		{"/relaybot plugin enable <插件>", "全局启用插件（仅 owner）", isOwner},
		{"/relaybot plugin disable <插件>", "全局停用插件（仅 owner）", isOwner},
	}
	var lines []string
	for _, entry := range entries {
		if entry.allow(identity) {
			lines = append(lines, entry.usage+" - "+entry.desc)
		}
	}
	if len(lines) == 0 {
		return "你在本群没有管理权限。\n仅支持：/relaybot whoami"
	}
	header := "宿主命令（/relaybot 或 /权限）："
	if req.GroupID == "" {
		header += "\n私聊中使用群作用域命令时，必须带上群名称或群 ID。"
	}
	return header + "\n" + strings.Join(lines, "\n")
}

func isOwner(identity perm.Identity) bool { return identity.Owner }
func isAdmin(identity perm.Identity) bool { return identity.Owner || identity.Admin }

func canManagePluginAdmin(identity perm.Identity) bool {
	if identity.Owner || identity.Admin {
		return true
	}
	// Group admins may hand out the narrow role inside their own group.
	return len(identity.Groups) > 0
}

func (h *Handler) whoami(ctx context.Context, identity perm.Identity, req Request) string {
	var lines []string
	switch {
	case identity.Owner:
		lines = append(lines, "你是机器人主人（owner），拥有全部权限。")
	case identity.Admin:
		lines = append(lines, "你是机器人管理员（admin），可管理系统级与群聊插件权限，但不能全局启停插件或增删 owner/admin。")
	default:
		if identity.GroupID != "" && identity.GroupAdmin(identity.GroupID) {
			lines = append(lines, "你是本群群管理员，可管理本群全部插件的策略与例外。")
		}
		plugins := pluginsAdminIn(identity, identity.GroupID)
		if len(plugins) > 0 {
			lines = append(lines, "你是本群插件管理员，可管理："+strings.Join(plugins, "、")+"。")
		}
	}
	if !identity.Owner && !identity.Admin && len(identity.Groups) > 0 {
		var groups []string
		for group := range identity.Groups {
			groups = append(groups, h.groupLabel(ctx, group))
		}
		lines = append(lines, "你管理的群："+strings.Join(groups, "、"))
	}
	if !identity.Owner && !identity.Admin {
		var grants []string
		for group, plugins := range identity.Plugins {
			for plugin := range plugins {
				grants = append(grants, h.groupLabel(ctx, group)+"/"+plugin)
			}
		}
		if len(grants) > 0 {
			lines = append(lines, "插件管理员授权："+strings.Join(grants, "、"))
		}
	}
	if len(lines) == 0 {
		if req.GroupID != "" {
			return "你在本群没有管理角色。"
		}
		return "你没有管理角色。"
	}
	return strings.Join(lines, "\n")
}

func pluginsAdminIn(identity perm.Identity, groupID string) []string {
	var result []string
	for plugin := range identity.Plugins[groupID] {
		result = append(result, plugin)
	}
	return result
}

func (h *Handler) listPlugins(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	const usage = "/relaybot plugins [群]"
	if !identity.HasRole() {
		return deny("查看插件状态", usage)
	}
	group, problem := h.targetGroup(ctx, req, first(args))
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	plugins, err := h.store.ListPlugins(ctx)
	if err != nil {
		return h.internal("读取插件列表", err)
	}
	policies, err := h.store.EffectivePluginPolicies(ctx, group.ID)
	if err != nil {
		return h.internal("读取插件策略", err)
	}
	var lines []string
	lines = append(lines, "群："+group.name())
	for _, plugin := range plugins {
		policy, ok := policies[plugin.ID]
		enabled, mention := true, domain.MentionInherit
		if ok {
			enabled, mention = policy.Enabled, policy.Mention
		}
		lines = append(lines, "- "+pluginName(plugin)+"："+policyText(enabled, mention))
	}
	if len(plugins) == 0 {
		lines = append(lines, "还没有安装插件。")
	}
	return strings.Join(lines, "\n")
}

func (h *Handler) perm(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	if len(args) == 0 {
		return "用法：/relaybot perm get|set|default <插件> [值] [群]"
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "get", "查看":
		return h.permGet(ctx, identity, req, args[1:])
	case "set", "设置":
		return h.permSet(ctx, identity, req, args[1:])
	case "default", "默认":
		return h.permDefault(ctx, identity, req, args[1:])
	default:
		return "未知 perm 子命令「" + args[0] + "」。用法：/relaybot perm get|set|default <插件> [值] [群]"
	}
}

func (h *Handler) permGet(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	const usage = "/relaybot perm get <插件> [群]"
	if len(args) < 1 {
		return "缺少插件。\n用法：" + usage
	}
	plugin, problem := h.resolvePlugin(ctx, args[0])
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	group, problem := h.targetGroup(ctx, req, arg(args, 1))
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionGroupPolicy, perm.Scope{GroupID: group.ID, PluginID: plugin.ID}) {
		return deny("查看该插件此群策略", usage)
	}
	lines := []string{pluginName(plugin) + " 在 " + group.name() + "："}
	if policy, found, err := h.store.GetPluginPolicy(ctx, plugin.ID, group.ID); err != nil {
		return h.internal("读取群策略", err)
	} else if found {
		lines = append(lines, "群策略："+policyText(policy.Enabled, policy.Mention))
	} else {
		lines = append(lines, "群策略：未单独设置，跟随系统默认")
	}
	if policy, found, err := h.store.GetPluginPolicy(ctx, plugin.ID, ""); err != nil {
		return h.internal("读取默认策略", err)
	} else if found {
		lines = append(lines, "系统默认："+policyText(policy.Enabled, policy.Mention))
	} else {
		lines = append(lines, "系统默认：启用 · 跟随会话")
	}
	return strings.Join(lines, "\n")
}

func (h *Handler) permSet(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	const usage = "/relaybot perm set <插件> <on|off|inherit|require|never> [群]"
	if len(args) < 2 {
		return "缺少插件或策略值。\n用法：" + usage
	}
	plugin, problem := h.resolvePlugin(ctx, args[0])
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	mode, ok := parseMode(args[1])
	if !ok {
		return "策略值只能是 on、off、inherit、require 或 never。\n用法：" + usage
	}
	group, problem := h.targetGroup(ctx, req, arg(args, 2))
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionGroupPolicy, perm.Scope{GroupID: group.ID, PluginID: plugin.ID}) {
		return deny("设置该插件此群策略", usage)
	}
	if mode.followDefault {
		// No row means "follow the system default", including a disabled
		// default. Writing an enabled row instead would silently override it.
		if err := h.store.DeletePluginPolicy(ctx, plugin.ID, group.ID); err != nil {
			return h.internal("清除群策略", err)
		}
		h.audit(ctx, req, identity, "perm.policy", plugin.ID, fmt.Sprintf(
			"group=%s plugin=%s follow=default source=%s", group.ID, plugin.ID, source(req)))
		return pluginName(plugin) + " 在 " + group.name() + " 已恢复为跟随系统默认。"
	}
	if err := h.store.SetPluginPolicy(ctx, plugin.ID, group.ID, mode.enabled, mode.mention); err != nil {
		return h.internal("保存群策略", err)
	}
	h.audit(ctx, req, identity, "perm.policy", plugin.ID, fmt.Sprintf(
		"group=%s plugin=%s enabled=%t mention=%s source=%s", group.ID, plugin.ID, mode.enabled, mode.mention, source(req)))
	return pluginName(plugin) + " 在 " + group.name() + " 已设为 " + policyText(mode.enabled, mode.mention) + "。"
}

func (h *Handler) permDefault(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	const usage = "/relaybot perm default <插件> <on|off|inherit|require|never>"
	if len(args) < 2 {
		return "缺少插件或策略值。\n用法：" + usage
	}
	plugin, problem := h.resolvePlugin(ctx, args[0])
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	mode, ok := parseMode(args[1])
	if !ok {
		return "策略值只能是 on、off、inherit、require 或 never。\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionSystemPolicy, perm.Scope{PluginID: plugin.ID}) {
		return deny("设置系统级默认策略", usage)
	}
	if mode.followDefault {
		// "inherit" at the top level means removing the explicit default row,
		// which returns every group without its own row to the built-in
		// enabled policy.
		if err := h.store.DeletePluginPolicy(ctx, plugin.ID, ""); err != nil {
			return h.internal("清除默认策略", err)
		}
		h.audit(ctx, req, identity, "perm.policy", plugin.ID, fmt.Sprintf(
			"group=default plugin=%s follow=builtin source=%s", plugin.ID, source(req)))
		return pluginName(plugin) + " 的系统默认策略已清除，恢复为内置默认（启用 · 跟随会话）。"
	}
	if err := h.store.SetPluginPolicy(ctx, plugin.ID, "", mode.enabled, mode.mention); err != nil {
		return h.internal("保存默认策略", err)
	}
	h.audit(ctx, req, identity, "perm.policy", plugin.ID, fmt.Sprintf(
		"group=default plugin=%s enabled=%t mention=%s source=%s", plugin.ID, mode.enabled, mode.mention, source(req)))
	return pluginName(plugin) + " 的系统默认策略已设为 " + policyText(mode.enabled, mode.mention) + "。"
}

func (h *Handler) acl(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	if len(args) == 0 {
		return "用法：/relaybot acl list|add|remove <插件> …"
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "list", "查看":
		return h.aclList(ctx, identity, req, args[1:])
	case "add", "添加":
		return h.aclAdd(ctx, identity, req, args[1:])
	case "remove", "移除", "删除":
		return h.aclRemove(ctx, identity, req, args[1:])
	default:
		return "未知 acl 子命令「" + args[0] + "」。用法：/relaybot acl list|add|remove <插件> …"
	}
}

func (h *Handler) aclList(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	const usage = "/relaybot acl list <插件> [群]"
	if len(args) < 1 {
		return "缺少插件。\n用法：" + usage
	}
	plugin, problem := h.resolvePlugin(ctx, args[0])
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	group, problem := h.targetGroup(ctx, req, arg(args, 1))
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionGroupPolicy, perm.Scope{GroupID: group.ID, PluginID: plugin.ID}) {
		return deny("查看该插件此群例外", usage)
	}
	rules, err := h.store.ACLRules(ctx, plugin.ID)
	if err != nil {
		return h.internal("读取例外", err)
	}
	var lines []string
	for _, rule := range rules {
		if rule.Scope != "member" || rule.GroupID != group.ID {
			continue
		}
		name := h.subjectName(ctx, group.ID, rule.Subject)
		label := "禁止"
		if strings.EqualFold(rule.Effect, "allow") {
			label = "仅允许"
		}
		lines = append(lines, "- "+label+" "+name)
	}
	if len(lines) == 0 {
		return pluginName(plugin) + " 在 " + group.name() + " 没有成员例外。"
	}
	return pluginName(plugin) + " 在 " + group.name() + " 的成员例外：\n" + strings.Join(lines, "\n")
}

func (h *Handler) aclAdd(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	const usage = "/relaybot acl add <插件> <allow|deny> [@成员...] [群]"
	mentioned := h.mentionedMembers(req)
	if len(mentioned) > 0 {
		// Core gave us the exact wxids; drop the visible "@name" words so the
		// group slot stays at a predictable position.
		args = h.stripMentionArgs(req, args)
	}
	if len(args) < 2 {
		return "缺少参数。\n用法：" + usage
	}
	plugin, problem := h.resolvePlugin(ctx, args[0])
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	effect := strings.ToLower(strings.TrimSpace(args[1]))
	if effect != "allow" && effect != "deny" {
		return "例外类型只能是 allow 或 deny。\n用法：" + usage
	}
	typedMember := ""
	var groupQuery string
	if len(mentioned) > 0 {
		groupQuery = arg(args, 2)
	} else {
		if len(args) < 3 {
			return "缺少成员。请 @ 要处理的成员，或直接写成员 ID。\n用法：" + usage
		}
		typedMember = args[2]
		groupQuery = arg(args, 3)
	}
	group, problem := h.targetGroup(ctx, req, groupQuery)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionGroupPolicy, perm.Scope{GroupID: group.ID, PluginID: plugin.ID}) {
		return deny("设置该插件此群例外", usage)
	}
	members, problem := h.memberTargets(ctx, req, group.ID, typedMember)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	for _, member := range members {
		if _, err := h.store.AddACLRule(ctx, domain.ACLRule{
			PluginID: plugin.ID, Effect: effect, Scope: "member", GroupID: group.ID, Subject: member,
		}); err != nil {
			return h.internal("保存例外", err)
		}
		h.audit(ctx, req, identity, "perm.acl", plugin.ID, fmt.Sprintf(
			"group=%s plugin=%s effect=%s subject=%s source=%s", group.ID, plugin.ID, effect, member, source(req)))
	}
	names := h.memberNames(ctx, group.ID, members)
	if effect == "allow" {
		return "已把 " + names + " 加入「" + pluginName(plugin) + "」在 " + group.name() + " 的仅允许名单（其他成员将不再可用）。"
	}
	return "已把 " + names + " 加入「" + pluginName(plugin) + "」在 " + group.name() + " 的禁止名单。"
}

func (h *Handler) aclRemove(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	const usage = "/relaybot acl remove <插件> [@成员...] [群]"
	mentioned := h.mentionedMembers(req)
	if len(mentioned) > 0 {
		args = h.stripMentionArgs(req, args)
	}
	if len(args) < 1 {
		return "缺少参数。\n用法：" + usage
	}
	plugin, problem := h.resolvePlugin(ctx, args[0])
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	typedMember := ""
	var groupQuery string
	if len(mentioned) > 0 {
		groupQuery = arg(args, 1)
	} else {
		if len(args) < 2 {
			return "缺少成员。请 @ 要处理的成员，或直接写成员 ID。\n用法：" + usage
		}
		typedMember = args[1]
		groupQuery = arg(args, 2)
	}
	group, problem := h.targetGroup(ctx, req, groupQuery)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionGroupPolicy, perm.Scope{GroupID: group.ID, PluginID: plugin.ID}) {
		return deny("移除该插件此群例外", usage)
	}
	members, problem := h.memberTargets(ctx, req, group.ID, typedMember)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	rules, err := h.store.ACLRules(ctx, plugin.ID)
	if err != nil {
		return h.internal("读取例外", err)
	}
	var removed []string
	for _, member := range members {
		count := 0
		for _, rule := range rules {
			if rule.Scope != "member" || rule.GroupID != group.ID || rule.Subject != member {
				continue
			}
			if err := h.store.DeleteACLRule(ctx, plugin.ID, rule.ID); err != nil {
				return h.internal("删除例外", err)
			}
			count++
		}
		if count == 0 {
			continue
		}
		removed = append(removed, member)
		h.audit(ctx, req, identity, "perm.acl", plugin.ID, fmt.Sprintf(
			"group=%s plugin=%s removed=%s source=%s", group.ID, plugin.ID, member, source(req)))
	}
	if len(removed) == 0 {
		return "没有找到 " + h.memberNames(ctx, group.ID, members) + " 在「" + pluginName(plugin) + "」的 " + group.name() + " 成员例外。"
	}
	return "已移除 " + h.memberNames(ctx, group.ID, removed) + " 在「" + pluginName(plugin) + "」的 " + group.name() + " 成员例外。"
}

func (h *Handler) grant(ctx context.Context, identity perm.Identity, req Request, args []string, grant bool) string {
	if len(args) == 0 {
		return "用法：/relaybot grant|revoke admin|group-admin|plugin-admin [@成员...] …"
	}
	verb := "grant"
	if !grant {
		verb = "revoke"
	}
	switch strings.ToLower(strings.TrimSpace(args[0])) {
	case "admin":
		return h.grantAdmin(ctx, identity, req, args[1:], grant, verb)
	case "group-admin", "群管理员":
		return h.grantGroupAdmin(ctx, identity, req, args[1:], grant, verb)
	case "plugin-admin", "插件管理员":
		return h.grantPluginAdmin(ctx, identity, req, args[1:], grant, verb)
	default:
		return "未知角色「" + args[0] + "」。可用：admin、group-admin、plugin-admin"
	}
}

func (h *Handler) grantAdmin(ctx context.Context, identity perm.Identity, req Request, args []string, add bool, verb string) string {
	const usage = "/relaybot grant|revoke admin [@成员...]"
	mentioned := h.mentionedMembers(req)
	if len(mentioned) > 0 {
		args = h.stripMentionArgs(req, args)
	}
	typedMember := ""
	if len(mentioned) == 0 {
		if len(args) < 1 {
			return "缺少成员。请 @ 要处理的成员，或直接写成员 ID。\n用法：" + usage
		}
		typedMember = args[0]
	}
	if !perm.Can(identity, perm.ActionAdminManage, perm.Scope{}) {
		return deny("设置机器人管理员", usage)
	}
	members, problem := h.memberTargets(ctx, req, req.GroupID, typedMember)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	set := perm.ParseIDs(h.setting(ctx, "admin_ids"))
	for _, member := range members {
		if add {
			set[member] = true
		} else {
			delete(set, member)
		}
	}
	if err := h.store.SetSetting(ctx, "admin_ids", perm.JoinIDs(set)); err != nil {
		return h.internal("保存机器人管理员", err)
	}
	for _, member := range members {
		h.audit(ctx, req, identity, "perm."+verb, member, fmt.Sprintf(
			"role=admin source=%s", source(req)))
	}
	names := h.memberNames(ctx, req.GroupID, members)
	if add {
		return "已授予 " + names + " 机器人管理员。"
	}
	return "已撤销 " + names + " 机器人管理员。"
}

func (h *Handler) grantGroupAdmin(ctx context.Context, identity perm.Identity, req Request, args []string, add bool, verb string) string {
	const usage = "/relaybot grant|revoke group-admin [@成员...] [群]"
	mentioned := h.mentionedMembers(req)
	if len(mentioned) > 0 {
		args = h.stripMentionArgs(req, args)
	}
	typedMember := ""
	var groupQuery string
	if len(mentioned) > 0 {
		groupQuery = arg(args, 0)
	} else {
		if len(args) < 1 {
			return "缺少成员。请 @ 要处理的成员，或直接写成员 ID。\n用法：" + usage
		}
		typedMember = args[0]
		groupQuery = arg(args, 1)
	}
	group, problem := h.targetGroup(ctx, req, groupQuery)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionGroupAdmin, perm.Scope{GroupID: group.ID}) {
		return deny("设置群管理员", usage)
	}
	members, problem := h.memberTargets(ctx, req, group.ID, typedMember)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	for _, member := range members {
		var err error
		if add {
			err = h.store.SetRole(ctx, group.ID, member, "admin")
		} else {
			err = h.store.DeleteRole(ctx, group.ID, member, "admin")
		}
		if err != nil {
			return h.internal("更新群管理员", err)
		}
		h.audit(ctx, req, identity, "perm."+verb, member, fmt.Sprintf(
			"role=group-admin group=%s source=%s", group.ID, source(req)))
	}
	names := h.memberNames(ctx, group.ID, members)
	if add {
		return "已授予 " + names + " 在「" + group.name() + "」的群管理员。"
	}
	return "已撤销 " + names + " 在「" + group.name() + "」的群管理员。"
}

func (h *Handler) grantPluginAdmin(ctx context.Context, identity perm.Identity, req Request, args []string, add bool, verb string) string {
	const usage = "/relaybot grant|revoke plugin-admin [@成员...] <插件> [群]"
	mentioned := h.mentionedMembers(req)
	if len(mentioned) > 0 {
		args = h.stripMentionArgs(req, args)
	}
	typedMember := ""
	var pluginQuery, groupQuery string
	if len(mentioned) > 0 {
		if len(args) < 1 {
			return "缺少插件。\n用法：" + usage
		}
		pluginQuery = args[0]
		groupQuery = arg(args, 1)
	} else {
		if len(args) < 2 {
			return "缺少成员或插件。请 @ 要处理的成员，或直接写成员 ID。\n用法：" + usage
		}
		typedMember = args[0]
		pluginQuery = args[1]
		groupQuery = arg(args, 2)
	}
	group, problem := h.targetGroup(ctx, req, groupQuery)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	plugin, problem := h.resolvePlugin(ctx, pluginQuery)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionPluginAdmin, perm.Scope{GroupID: group.ID, PluginID: plugin.ID}) {
		return deny("设置插件管理员", usage)
	}
	members, problem := h.memberTargets(ctx, req, group.ID, typedMember)
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	for _, member := range members {
		var err error
		if add {
			err = h.store.SetPluginAdmin(ctx, plugin.ID, group.ID, member)
		} else {
			err = h.store.DeletePluginAdmin(ctx, plugin.ID, group.ID, member)
		}
		if err != nil {
			return h.internal("更新插件管理员", err)
		}
		h.audit(ctx, req, identity, "perm."+verb, member, fmt.Sprintf(
			"role=plugin-admin group=%s plugin=%s source=%s", group.ID, plugin.ID, source(req)))
	}
	names := h.memberNames(ctx, group.ID, members)
	if add {
		return "已授予 " + names + " 在「" + group.name() + "」的「" + pluginName(plugin) + "」插件管理员。"
	}
	return "已撤销 " + names + " 在「" + group.name() + "」的「" + pluginName(plugin) + "」插件管理员。"
}

func (h *Handler) pluginToggle(ctx context.Context, identity perm.Identity, req Request, args []string) string {
	const usage = "/relaybot plugin enable|disable <插件>"
	if len(args) < 2 {
		return "缺少参数。\n用法：" + usage
	}
	action := strings.ToLower(strings.TrimSpace(args[0]))
	var enabled bool
	switch action {
	case "enable", "启用", "on":
		enabled = true
	case "disable", "停用", "off":
		enabled = false
	default:
		return "未知操作「" + args[0] + "」。用法：" + usage
	}
	plugin, problem := h.resolvePlugin(ctx, args[1])
	if problem != "" {
		return problem + "\n用法：" + usage
	}
	if !perm.Can(identity, perm.ActionPluginToggle, perm.Scope{PluginID: plugin.ID}) {
		return deny("全局启停插件", usage)
	}
	if h.plugins == nil {
		return "插件控制不可用，请在面板操作。"
	}
	if err := h.plugins.SetEnabled(ctx, plugin.ID, enabled); err != nil {
		return h.internal("切换插件状态", err)
	}
	h.audit(ctx, req, identity, "perm.policy", plugin.ID, fmt.Sprintf(
		"group=global plugin=%s enabled=%t source=%s", plugin.ID, enabled, source(req)))
	state := "已启用"
	if !enabled {
		state = "已停用"
	}
	return pluginName(plugin) + state + "。"
}

// --- resolution helpers ---

type targetGroup struct {
	ID    string
	Title string
}

// name is the chat-facing label. Internal IDs stay out of replies whenever a
// title is known; the ID is only a fallback for conversations without one.
func (g targetGroup) name() string {
	if title := strings.TrimSpace(g.Title); title != "" && title != g.ID {
		return title
	}
	return g.ID
}

func (h *Handler) targetGroup(ctx context.Context, req Request, query string) (targetGroup, string) {
	query = strings.TrimSpace(query)
	if query == "" {
		if req.GroupID == "" {
			return targetGroup{}, "私聊中必须指定群名称或群 ID"
		}
		return targetGroup{ID: req.GroupID, Title: h.conversationTitle(ctx, req.GroupID)}, ""
	}
	if h.dir == nil {
		return targetGroup{}, "群目录不可用，请直接使用群 ID"
	}
	match, err := h.dir.ResolveGroup(ctx, query)
	if err != nil {
		return targetGroup{}, h.groupProblem(err, query)
	}
	title := strings.TrimSpace(match.Title)
	if title == "" {
		title = match.ID
	}
	return targetGroup{ID: match.ID, Title: title}, ""
}

func (h *Handler) groupProblem(err error, query string) string {
	var lookup *directory.LookupError
	if errors.As(err, &lookup) {
		if len(lookup.Matches) == 0 {
			return "未找到群「" + query + "」。请先在群里发一条消息，或直接使用群 ID。"
		}
		var lines []string
		lines = append(lines, "「"+query+"」匹配到 "+fmt.Sprint(len(lookup.Matches))+" 个群：")
		for index, match := range lookup.Matches {
			title := strings.TrimSpace(match.Title)
			if title == "" {
				title = match.ID
			}
			lines = append(lines, fmt.Sprintf("%d. %s  %s", index+1, title, match.ID))
		}
		lines = append(lines, "请改用上表中的群 ID 重试。")
		return strings.Join(lines, "\n")
	}
	return h.internal("解析群名", err)
}

// conversationTitle returns the stored title of a conversation, without the ID.
func (h *Handler) conversationTitle(ctx context.Context, groupID string) string {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return ""
	}
	if conversation, found, err := h.store.GetConversation(ctx, groupID); err == nil && found {
		return strings.TrimSpace(conversation.Title)
	}
	return ""
}

func (h *Handler) groupLabel(ctx context.Context, groupID string) string {
	groupID = strings.TrimSpace(groupID)
	if groupID == "" {
		return ""
	}
	if title := h.conversationTitle(ctx, groupID); title != "" {
		return title + "（" + groupID + "）"
	}
	return groupID
}

// pluginName is the chat-facing label. The internal plugin ID is only used
// when a plugin has no display name.
func pluginName(plugin domain.Plugin) string {
	if name := strings.TrimSpace(plugin.Name); name != "" {
		return name
	}
	return plugin.ID
}

func (h *Handler) resolvePlugin(ctx context.Context, query string) (domain.Plugin, string) {
	query = strings.TrimSpace(query)
	if query == "" {
		return domain.Plugin{}, "缺少插件。"
	}
	plugins, err := h.store.ListPlugins(ctx)
	if err != nil {
		return domain.Plugin{}, h.internal("读取插件列表", err)
	}
	for _, plugin := range plugins {
		if strings.EqualFold(plugin.ID, query) {
			return plugin, ""
		}
	}
	var exact []domain.Plugin
	for _, plugin := range plugins {
		if strings.EqualFold(strings.TrimSpace(plugin.Name), query) {
			exact = append(exact, plugin)
		}
	}
	if len(exact) == 1 {
		return exact[0], ""
	}
	if len(exact) > 1 {
		return domain.Plugin{}, "插件名「" + query + "」存在多个匹配，请改用插件 ID。"
	}
	var prefix []domain.Plugin
	lower := strings.ToLower(query)
	for _, plugin := range plugins {
		if strings.HasPrefix(strings.ToLower(plugin.ID), lower) ||
			strings.HasPrefix(strings.ToLower(strings.TrimSpace(plugin.Name)), lower) {
			prefix = append(prefix, plugin)
		}
	}
	switch len(prefix) {
	case 1:
		return prefix[0], ""
	case 0:
		return domain.Plugin{}, "未找到插件「" + query + "」。"
	default:
		var ids []string
		for _, plugin := range prefix {
			ids = append(ids, plugin.Name+"（"+plugin.ID+"）")
		}
		return domain.Plugin{}, "插件「" + query + "」匹配到多个，请写完整：" + strings.Join(ids, "、")
	}
}

// mentionedMembers returns the trusted @ list Core reported for the message,
// minus the bot itself. Triggering a command by @-ing the bot must not turn the
// bot into the command's target.
func (h *Handler) mentionedMembers(req Request) []string {
	if len(req.Mentions) == 0 {
		return nil
	}
	bot := strings.TrimSpace(req.BotID)
	seen := make(map[string]bool, len(req.Mentions))
	members := make([]string, 0, len(req.Mentions))
	for _, raw := range req.Mentions {
		id := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(raw), "@"))
		if id == "" || (bot != "" && id == bot) || seen[id] {
			continue
		}
		seen[id] = true
		members = append(members, id)
	}
	return members
}

// stripMentionArgs removes the visible "@name" words when Core already supplied
// the mention list. They are copies of Mentions; keeping them would shift later
// positional arguments such as the plugin or group name.
func (h *Handler) stripMentionArgs(req Request, args []string) []string {
	if len(h.mentionedMembers(req)) == 0 {
		return args
	}
	kept := make([]string, 0, len(args))
	for _, item := range args {
		if strings.HasPrefix(strings.TrimSpace(item), "@") {
			continue
		}
		kept = append(kept, item)
	}
	return kept
}

// memberTargets resolves who a member-taking command applies to. The mention
// list wins: every @-ed member is a target. Only when the message has no real
// mention do we fall back to the typed argument, which keeps older commands and
// AI tool calls working.
func (h *Handler) memberTargets(ctx context.Context, req Request, groupID, typed string) ([]string, string) {
	if members := h.mentionedMembers(req); len(members) > 0 {
		return members, ""
	}
	typed = strings.TrimSpace(typed)
	if typed == "" {
		return nil, "缺少成员。请在消息里 @ 要处理的成员，或直接写成员 ID。"
	}
	member, problem := h.resolveMember(ctx, typed, groupID)
	if problem != "" {
		return nil, problem
	}
	return []string{member}, ""
}

// memberNames renders members as their display names joined for one reply.
// Internal wxids are never echoed into the chat: the audit log keeps them.
func (h *Handler) memberNames(ctx context.Context, groupID string, members []string) string {
	parts := make([]string, 0, len(members))
	for _, member := range members {
		parts = append(parts, h.subjectName(ctx, groupID, member))
	}
	return strings.Join(parts, "、")
}

func (h *Handler) resolveMember(ctx context.Context, query, groupID string) (string, string) {
	query = strings.TrimSpace(query)
	query = strings.TrimSpace(strings.TrimPrefix(query, "@"))
	query = strings.TrimSpace(strings.TrimRight(query, " "))
	query = strings.TrimSpace(strings.TrimPrefix(query, "@"))
	query = strings.TrimSpace(query)
	if query == "" {
		return "", "缺少成员。"
	}
	if groupID != "" {
		members, err := h.store.ListRoomMembersResolved(ctx, groupID)
		if err != nil {
			return "", h.internal("读取群成员", err)
		}
		for _, member := range members {
			if member.ID == query {
				return member.ID, ""
			}
		}
		var matches []string
		seen := make(map[string]bool)
		for _, member := range members {
			if !strings.EqualFold(strings.TrimSpace(member.Name), query) {
				continue
			}
			if !seen[member.ID] {
				seen[member.ID] = true
				matches = append(matches, member.ID)
			}
		}
		if len(matches) == 1 {
			return matches[0], ""
		}
		if len(matches) > 1 {
			return "", "「" + query + "」存在多个匹配，请改用成员 ID：" + strings.Join(matches, "、")
		}
	}
	contacts, err := h.store.FindContactsByName(ctx, query)
	if err != nil {
		return "", h.internal("读取联系人", err)
	}
	switch len(contacts) {
	case 1:
		return contacts[0], ""
	case 0:
	default:
		return "", "「" + query + "」存在多个匹配，请改用成员 ID：" + strings.Join(contacts, "、")
	}
	if h.looksLikeID(query) {
		return query, ""
	}
	return "", "未找到成员「" + query + "」。请使用成员 ID，或先把该成员加入本群。"
}

func (h *Handler) subjectName(ctx context.Context, groupID, username string) string {
	username = strings.TrimSpace(username)
	if username == "" {
		return ""
	}
	if groupID != "" {
		if name, found, err := h.store.RoomMemberName(ctx, groupID, username); err == nil && found {
			if name = strings.TrimSpace(name); name != "" {
				return name
			}
		}
	}
	if nickname, remark, found, err := h.store.ContactProfile(ctx, username); err == nil && found {
		if remark = strings.TrimSpace(remark); remark != "" {
			return remark
		}
		if nickname = strings.TrimSpace(nickname); nickname != "" {
			return nickname
		}
	}
	if name, _, found, err := h.store.Contact(ctx, username); err == nil && found {
		if name = strings.TrimSpace(name); name != "" {
			return name
		}
	}
	return username
}

// --- small helpers ---

type policyMode struct {
	enabled       bool
	mention       string
	followDefault bool
}

func parseMode(raw string) (policyMode, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "on", "enable", "enabled", "启用", "打开":
		return policyMode{enabled: true, mention: domain.MentionInherit}, true
	case "off", "disable", "disabled", "停用", "关闭":
		return policyMode{enabled: false, mention: domain.MentionInherit}, true
	case "inherit", "跟随", "默认", "跟随默认":
		return policyMode{enabled: true, mention: domain.MentionInherit, followDefault: true}, true
	case "require", "需要唤醒", "需要@", "at", "@":
		return policyMode{enabled: true, mention: domain.MentionRequire}, true
	case "never", "不需要唤醒", "免@", "无需唤醒":
		return policyMode{enabled: true, mention: domain.MentionNever}, true
	}
	return policyMode{}, false
}

func policyText(enabled bool, mention string) string {
	if !enabled {
		return "停用"
	}
	switch domain.NormalizeMention(mention) {
	case domain.MentionRequire:
		return "启用 · 需要唤醒"
	case domain.MentionNever:
		return "启用 · 不需要唤醒"
	default:
		return "启用 · 跟随会话"
	}
}

func source(req Request) string {
	if strings.TrimSpace(req.GroupID) == "" {
		return "private"
	}
	return "group"
}

func (h *Handler) looksLikeID(query string) bool {
	if h == nil || h.dir == nil {
		return false
	}
	return h.dir.IsMemberID(query)
}

func deny(what, usage string) string {
	return "权限不足，无法" + what + "。\n用法：" + usage
}

func (h *Handler) internal(what string, err error) string {
	h.logger.Warn("host command failed", "operation", what, "error", err)
	return what + "失败，请稍后再试。"
}

func (h *Handler) audit(ctx context.Context, req Request, identity perm.Identity, action, subject, detail string) {
	_ = identity
	if err := h.store.AddAudit(ctx, req.UserID, action, subject, detail); err != nil {
		h.logger.Warn("write audit", "error", err, "action", action)
	}
}

func (h *Handler) setting(ctx context.Context, key string) string {
	value, _, err := h.store.GetSetting(ctx, key)
	if err != nil {
		return ""
	}
	return value
}

func arg(args []string, index int) string {
	if index < 0 || index >= len(args) {
		return ""
	}
	return args[index]
}

func first(args []string) string { return arg(args, 0) }
