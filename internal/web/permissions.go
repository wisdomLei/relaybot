package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"relaybot/internal/domain"
	"relaybot/internal/store"
)

// nameRefresher is implemented by the background name resolver. The button is
// hidden when the resolver is not wired (for example in unit tests).
type nameRefresher interface {
	EnqueueGroup(groupID string, manual bool) bool
}

type permissionsView struct {
	PluginID          string
	PluginName        string
	Plugins           []domain.Plugin
	GlobalEnabled     bool
	GlobalMention     string
	GlobalSet         bool
	Groups            []permissionGroup
	GroupOptions      []permissionOption
	NamesReady        bool
	GroupAdminCards   []groupAdminCard
	GroupAdminOptions []permissionOption
	MemberOptions     []permissionSubject
}

type groupAdminCard struct {
	ID     string
	Title  string
	Admins []permissionSubject
}

// permissionOption is one entry of a searchable picker.
type permissionOption struct {
	ID     string
	Title  string
	Search string // extra text the client-side filter matches (aliases + id)
}

type permissionGroup struct {
	ID           string
	Title        string
	Enabled      bool
	EnabledMode  string // inherit | on | off
	Mention      string
	MentionMode  string // inherit | require | never
	HasPolicy    bool
	NoMention    bool
	Admins       []permissionSubject
	PluginAdmins []permissionSubject
	Denied       []permissionSubject
	Allowed      []permissionSubject
	Members      []permissionSubject
}

// permissionSubject carries the ACL row ID for removable entries; admins use
// their username and leave RuleID zero.
type permissionSubject struct {
	ID     string
	Name   string
	RuleID int64
	// Search holds every name the member may be known by (in-group alias,
	// nickname, remark, wxid) so the picker can filter on any of them.
	Search string
}

func (s *Server) handlePermissions(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	data := s.baseData(r, session, "权限")
	data.Permissions = s.loadPermissions(r.Context(), strings.TrimSpace(r.URL.Query().Get("plugin")))
	// The browser updates the page by swapping this fragment after every save,
	// so a save no longer reloads the document and loses scroll/open state.
	if r.URL.Query().Get("fragment") == "1" {
		s.render(w, "permissions_content", data)
		return
	}
	s.render(w, "permissions.html", data)
}

func (s *Server) loadPermissions(ctx context.Context, requested string) permissionsView {
	view := permissionsView{
		GlobalEnabled: true, GlobalMention: domain.MentionRequire,
		NamesReady: s.names != nil,
	}
	plugins, err := s.store.ListPlugins(ctx)
	if err != nil || len(plugins) == 0 {
		return view
	}
	view.Plugins = plugins
	selected := plugins[0]
	for _, plugin := range plugins {
		if plugin.ID == requested {
			selected = plugin
			break
		}
	}
	view.PluginID = selected.ID
	view.PluginName = selected.Name

	policies, _ := s.store.ListPluginPolicies(ctx, selected.ID)
	policyByGroup := make(map[string]domain.PluginGroupPolicy, len(policies))
	for _, policy := range policies {
		if policy.GroupID == "" {
			view.GlobalEnabled = policy.Enabled
			view.GlobalMention = domain.NormalizeMention(policy.Mention)
			if view.GlobalMention == domain.MentionInherit {
				view.GlobalMention = domain.MentionRequire
			}
			view.GlobalSet = true
			continue
		}
		policyByGroup[policy.GroupID] = policy
	}

	conversations, _ := s.store.ListGroupConversations(ctx)
	conversationByID := make(map[string]domain.Conversation, len(conversations))
	order := make([]string, 0, len(conversations))
	appendGroup := func(id string) {
		id = strings.TrimSpace(id)
		if id == "" {
			return
		}
		if _, exists := conversationByID[id]; exists {
			return
		}
		conversationByID[id] = domain.Conversation{ID: id, ChatType: domain.ChatGroup}
		order = append(order, id)
	}
	for _, conversation := range conversations {
		appendGroup(conversation.ID)
		conversationByID[conversation.ID] = conversation
	}
	configured, _ := s.store.PolicyGroupIDs(ctx)
	for _, id := range configured {
		appendGroup(id)
	}
	// Group IDs learned from the adapter's contact cache let the picker offer
	// groups the bot has not received a message from yet.
	if groupContacts, err := s.store.GroupContactIDs(ctx); err == nil {
		for _, id := range groupContacts {
			appendGroup(s.normalizeGroupID(id))
		}
	}

	roles, _ := s.store.ListRoles(ctx, "")
	adminsByGroup := make(map[string][]string)
	for _, role := range roles {
		if strings.EqualFold(strings.TrimSpace(role.RoleName), "admin") {
			adminsByGroup[role.GroupID] = append(adminsByGroup[role.GroupID], role.Username)
		}
	}
	pluginGrants, _ := s.store.ListPluginAdmins(ctx, selected.ID, "")
	pluginAdminsByGroup := make(map[string][]string)
	for _, grant := range pluginGrants {
		pluginAdminsByGroup[grant.GroupID] = append(pluginAdminsByGroup[grant.GroupID], grant.Username)
	}
	rules, _ := s.store.ACLRules(ctx, selected.ID)
	rulesByGroup := make(map[string][]domain.ACLRule)
	for _, rule := range rules {
		if rule.Scope == "member" && rule.GroupID != "" {
			rulesByGroup[rule.GroupID] = append(rulesByGroup[rule.GroupID], rule)
		}
	}

	titleOf := func(id string) string {
		title := strings.TrimSpace(conversationByID[id].Title)
		if title == "" {
			title = s.subjectName(ctx, id, id)
		}
		return title
	}

	// Only groups with an explicit policy row render a card. All other groups
	// inherit the global switches, which is the page's default state.
	for _, groupID := range order {
		policy, hasPolicy := policyByGroup[groupID]
		if hasPolicy {
			group := s.permissionGroupCard(ctx, groupID, titleOf(groupID), policy, adminsByGroup, pluginAdminsByGroup, rulesByGroup)
			view.Groups = append(view.Groups, group)
			continue
		}
		title := titleOf(groupID)
		view.GroupOptions = append(view.GroupOptions, permissionOption{
			ID: groupID, Title: title, Search: strings.TrimSpace(title + " " + groupID),
		})
	}

	for _, groupID := range order {
		admins := adminsByGroup[groupID]
		if len(admins) == 0 {
			continue
		}
		card := groupAdminCard{ID: groupID, Title: titleOf(groupID)}
		for _, username := range admins {
			card.Admins = append(card.Admins, permissionSubject{
				ID: username, Name: s.subjectName(ctx, groupID, username),
			})
		}
		view.GroupAdminCards = append(view.GroupAdminCards, card)
		view.GroupAdminOptions = append(view.GroupAdminOptions, permissionOption{
			ID: groupID, Title: card.Title, Search: strings.TrimSpace(card.Title + " " + groupID),
		})
	}
	// Groups without admins still need to be selectable in the add form.
	seenOption := make(map[string]bool, len(view.GroupAdminOptions))
	for _, option := range view.GroupAdminOptions {
		seenOption[option.ID] = true
	}
	for _, groupID := range order {
		if seenOption[groupID] {
			continue
		}
		title := titleOf(groupID)
		view.GroupAdminOptions = append(view.GroupAdminOptions, permissionOption{
			ID: groupID, Title: title, Search: strings.TrimSpace(title + " " + groupID),
		})
	}
	sort.Slice(view.GroupAdminOptions, func(i, j int) bool {
		return view.GroupAdminOptions[i].Title < view.GroupAdminOptions[j].Title
	})
	if contacts, err := s.store.ContactOptions(ctx, 1000); err == nil {
		for _, contact := range contacts {
			name := nonEmptyText(contact.Name, contact.ID)
			view.MemberOptions = append(view.MemberOptions, permissionSubject{
				ID: contact.ID, Name: name,
				Search: strings.TrimSpace(contact.Name + " " + contact.ID),
			})
		}
	}
	return view
}

func (s *Server) permissionGroupCard(ctx context.Context, groupID, title string,
	policy domain.PluginGroupPolicy, adminsByGroup, pluginAdminsByGroup map[string][]string,
	rulesByGroup map[string][]domain.ACLRule) permissionGroup {
	group := permissionGroup{
		ID: groupID, Title: title, HasPolicy: true,
		Enabled: policy.Enabled, Mention: policy.Mention,
		EnabledMode: "inherit", MentionMode: "inherit",
	}
	if policy.EnabledSet {
		if policy.Enabled {
			group.EnabledMode = "on"
		} else {
			group.EnabledMode = "off"
		}
	}
	if policy.Mention != domain.MentionInherit {
		group.MentionMode = policy.Mention
	}

	memberAliases, _ := s.store.RoomMemberAliases(ctx, groupID)
	memberNames := make(map[string]string, len(memberAliases))
	for _, member := range memberAliases {
		display := nonEmptyText(member.Remark, member.DisplayName, member.RoomNickname, member.ContactNickname, member.ID)
		memberNames[member.ID] = display
		if member.ID != "" {
			group.Members = append(group.Members, permissionSubject{
				ID: member.ID, Name: nonEmptyText(display, member.ID),
				Search: memberSearchText(member),
			})
		}
	}
	for _, username := range adminsByGroup[groupID] {
		group.Admins = append(group.Admins, permissionSubject{
			ID: username, Name: s.subjectName(ctx, groupID, username),
		})
	}
	for _, username := range pluginAdminsByGroup[groupID] {
		group.PluginAdmins = append(group.PluginAdmins, permissionSubject{
			ID: username, Name: s.subjectName(ctx, groupID, username),
		})
	}
	for _, rule := range rulesByGroup[groupID] {
		subject := permissionSubject{
			ID: rule.Subject, RuleID: rule.ID,
			Name: nonEmptyText(memberNames[rule.Subject], s.subjectName(ctx, groupID, rule.Subject), rule.Subject),
		}
		if strings.EqualFold(rule.Effect, "deny") {
			group.Denied = append(group.Denied, subject)
		} else {
			group.Allowed = append(group.Allowed, subject)
		}
	}
	if len(group.Members) > 400 {
		group.Members = group.Members[:400]
	}
	return group
}

// subjectName resolves a wxid to the name a user expects to see. Inside a
// group the order is remark > in-group alias > real nickname; elsewhere it is
// remark > nickname. It never returns an empty string for a non-empty subject.
func (s *Server) subjectName(ctx context.Context, groupID, username string) string {
	username = strings.TrimSpace(username)
	if username == "" {
		return ""
	}
	if groupID != "" {
		if name, found, err := s.store.RoomMemberName(ctx, groupID, username); err == nil && found {
			if name = strings.TrimSpace(name); name != "" {
				return name
			}
		}
	}
	nickname, remark, _, err := s.store.ContactProfile(ctx, username)
	if err == nil {
		if remark = strings.TrimSpace(remark); remark != "" {
			return remark
		}
		if nickname = strings.TrimSpace(nickname); nickname != "" {
			return nickname
		}
	}
	if name, _, found, err := s.store.Contact(ctx, username); err == nil && found {
		if name = strings.TrimSpace(name); name != "" {
			return name
		}
	}
	if groupID != "" {
		if members, err := s.store.ListRoomMembers(ctx, groupID); err == nil {
			for _, member := range members {
				if member.ID == username {
					if name := strings.TrimSpace(member.Name); name != "" {
						return name
					}
				}
			}
		}
	}
	return username
}

// memberSearchText joins every name a member may be found by. The picker shows
// one display name, but typing the contact nickname, the remark or the wxid
// should still find the member.
func memberSearchText(member domain.RoomMemberAlias) string {
	seen := make(map[string]bool, 5)
	parts := make([]string, 0, 5)
	for _, value := range []string{
		member.DisplayName, member.RoomNickname, member.ContactNickname, member.Remark, member.ID,
	} {
		value = strings.TrimSpace(value)
		if value == "" || seen[value] {
			continue
		}
		seen[value] = true
		parts = append(parts, value)
	}
	return strings.Join(parts, " ")
}

func (s *Server) handlePermissionPluginAdmin(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := strings.TrimSpace(r.FormValue("plugin"))
	if !s.permissionPlugin(w, r, pluginID) {
		return
	}
	groupID := s.normalizeGroupID(strings.TrimSpace(r.FormValue("group")))
	if !s.validGroupID(groupID) {
		s.redirectPermissions(w, r, pluginID, "", "请选择群")
		return
	}
	username := strings.TrimSpace(r.FormValue("username"))
	if manual := strings.TrimSpace(r.FormValue("username_manual")); manual != "" {
		username = manual
	}
	if username == "" || len(username) > 128 {
		s.redirectPermissions(w, r, pluginID, "", "请选择或填写成员 ID")
		return
	}
	action := strings.ToLower(strings.TrimSpace(r.FormValue("action")))
	var err error
	if action == "remove" {
		err = s.store.DeletePluginAdmin(r.Context(), pluginID, groupID, username)
		action = "remove"
	} else {
		err = s.store.SetPluginAdmin(r.Context(), pluginID, groupID, username)
		action = "add"
	}
	if err != nil {
		s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "permission.plugin_admin", pluginID,
		"group="+groupID+" "+action+" "+username)
	s.redirectPermissions(w, r, pluginID, "插件管理员已更新", "")
}

func (s *Server) handlePermissionPolicy(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := strings.TrimSpace(r.FormValue("plugin"))
	if !s.permissionPlugin(w, r, pluginID) {
		return
	}
	groupID := strings.TrimSpace(r.FormValue("group"))
	if manual := strings.TrimSpace(r.FormValue("group_manual")); manual != "" {
		groupID = manual
	}
	groupID = s.normalizeGroupID(groupID)
	if groupID == "" && r.FormValue("default") == "" {
		s.redirectPermissions(w, r, pluginID, "", "请输入群 ID，或使用全局策略表单")
		return
	}
	if groupID != "" && !s.validGroupID(groupID) {
		s.redirectPermissions(w, r, pluginID, "", "群 ID 格式无效")
		return
	}
	if strings.EqualFold(r.FormValue("action"), "delete") {
		if err := s.store.DeleteGroupException(r.Context(), pluginID, groupID); err != nil {
			s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
			return
		}
		_ = s.store.AddAudit(r.Context(), session.Actor, "permission.policy", pluginID,
			"delete group="+nonEmptyText(groupID, "default"))
		s.redirectPermissions(w, r, pluginID, "已删除该群例外策略", "")
		return
	}

	// New segmented controls send enabled_mode and mention_mode, where the
	// "inherit" value means "follow the global switch" rather than a boolean.
	if mode := strings.ToLower(strings.TrimSpace(r.FormValue("enabled_mode"))); mode != "" {
		mentionMode := strings.ToLower(strings.TrimSpace(r.FormValue("mention_mode")))
		if mentionMode != domain.MentionRequire && mentionMode != domain.MentionNever {
			mentionMode = domain.MentionInherit
		}
		if groupID == "" {
			// The global card always stores both switches explicitly.
			enabled := mode != "off"
			if err := s.store.SetPluginPolicy(r.Context(), pluginID, "", enabled, normalizeDefaultMention(mentionMode)); err != nil {
				s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
				return
			}
			_ = s.store.AddAudit(r.Context(), session.Actor, "permission.policy", pluginID,
				"default enabled="+strconv.FormatBool(enabled)+" mention="+normalizeDefaultMention(mentionMode))
			s.redirectPermissions(w, r, pluginID, "全局策略已保存", "")
			return
		}
		var enabled *bool
		switch mode {
		case "on":
			value := true
			enabled = &value
		case "off":
			value := false
			enabled = &value
		}
		if err := s.store.SetPluginPolicyOverride(r.Context(), pluginID, groupID, enabled, mentionMode); err != nil {
			s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
			return
		}
		detail := "group=" + groupID + " enabled=" + nonEmptyText(mode, "inherit") + " mention=" + mentionMode
		_ = s.store.AddAudit(r.Context(), session.Actor, "permission.policy", pluginID, detail)
		s.redirectPermissions(w, r, pluginID, "群例外策略已保存", "")
		return
	}

	// Compatibility path for the older single-dropdown form.
	enabled := formEnabled(r.FormValue("enabled"))
	mention := domain.NormalizeMention(r.FormValue("mention"))
	if mode := strings.ToLower(strings.TrimSpace(r.FormValue("mode"))); mode != "" {
		switch mode {
		case "disabled":
			enabled, mention = false, domain.MentionInherit
		case "inherit":
			if groupID != "" {
				if err := s.store.DeletePluginPolicy(r.Context(), pluginID, groupID); err != nil {
					s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
					return
				}
				_ = s.store.AddAudit(r.Context(), session.Actor, "permission.policy", pluginID,
					"reset group="+groupID+" follow default")
				s.redirectPermissions(w, r, pluginID, "群策略已跟随系统默认", "")
				return
			}
			enabled, mention = true, domain.MentionInherit
		case "never":
			enabled, mention = true, domain.MentionNever
		default:
			enabled, mention = true, domain.MentionRequire
		}
	}
	if err := s.store.SetPluginPolicy(r.Context(), pluginID, groupID, enabled, mention); err != nil {
		s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
		return
	}
	detail := "group=" + nonEmptyText(groupID, "default") + " enabled=" + strconv.FormatBool(enabled) + " mention=" + mention
	_ = s.store.AddAudit(r.Context(), session.Actor, "permission.policy", pluginID, detail)
	s.redirectPermissions(w, r, pluginID, "群策略已保存", "")
}

func normalizeDefaultMention(mode string) string {
	if mode == domain.MentionNever {
		return domain.MentionNever
	}
	return domain.MentionRequire
}

func (s *Server) handlePermissionRole(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := strings.TrimSpace(r.FormValue("plugin"))
	groupID := s.normalizeGroupID(strings.TrimSpace(r.FormValue("group")))
	username := strings.TrimSpace(r.FormValue("username"))
	if manual := strings.TrimSpace(r.FormValue("username_manual")); manual != "" {
		username = manual
	}
	if !s.validGroupID(groupID) {
		s.redirectPermissions(w, r, pluginID, "", "请选择群")
		return
	}
	if username == "" || len(username) > 128 {
		s.redirectPermissions(w, r, pluginID, "", "请填写成员 ID")
		return
	}
	var err error
	action := strings.ToLower(strings.TrimSpace(r.FormValue("action")))
	switch action {
	case "remove":
		err = s.store.DeleteRole(r.Context(), groupID, username, "admin")
		action = "remove"
	default:
		err = s.store.SetRole(r.Context(), groupID, username, "admin")
		action = "add"
	}
	if err != nil {
		s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "permission.role", groupID, action+" "+username)
	s.redirectPermissions(w, r, pluginID, "群管理员已更新", "")
}

func (s *Server) handlePermissionException(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := strings.TrimSpace(r.FormValue("plugin"))
	if !s.permissionPlugin(w, r, pluginID) {
		return
	}
	groupID := s.normalizeGroupID(strings.TrimSpace(r.FormValue("group")))
	if !s.validGroupID(groupID) {
		s.redirectPermissions(w, r, pluginID, "", "请选择群")
		return
	}
	action := strings.ToLower(strings.TrimSpace(r.FormValue("action")))
	if action == "remove" {
		ruleID, err := strconv.ParseInt(strings.TrimSpace(r.FormValue("rule_id")), 10, 64)
		if err != nil || ruleID <= 0 {
			s.redirectPermissions(w, r, pluginID, "", "规则不存在")
			return
		}
		if err := s.store.DeleteACLRule(r.Context(), pluginID, ruleID); err != nil {
			s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
			return
		}
		_ = s.store.AddAudit(r.Context(), session.Actor, "permission.exception", pluginID,
			"group="+groupID+" rule="+strconv.FormatInt(ruleID, 10))
		s.redirectPermissions(w, r, pluginID, "例外已移除", "")
		return
	}
	subject := strings.TrimSpace(r.FormValue("subject"))
	if manual := strings.TrimSpace(r.FormValue("subject_manual")); manual != "" {
		subject = manual
	}
	if subject == "" || len(subject) > 128 {
		s.redirectPermissions(w, r, pluginID, "", "请选择或填写成员 ID")
		return
	}
	effect := strings.ToLower(strings.TrimSpace(r.FormValue("effect")))
	if effect != "allow" && effect != "deny" {
		s.redirectPermissions(w, r, pluginID, "", "例外类型只能是允许或禁止")
		return
	}
	if _, err := s.store.AddACLRule(r.Context(), domain.ACLRule{
		PluginID: pluginID, Effect: effect, Scope: "member", GroupID: groupID, Subject: subject,
	}); err != nil {
		s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "permission.exception", pluginID,
		"group="+groupID+" "+effect+" "+subject)
	if effect == "allow" {
		s.redirectPermissions(w, r, pluginID, "已加入仅允许名单（其他成员将不再可用）", "")
		return
	}
	s.redirectPermissions(w, r, pluginID, "已加入禁止名单", "")
}

func (s *Server) handlePermissionNoMention(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := strings.TrimSpace(r.FormValue("plugin"))
	groupID := s.normalizeGroupID(strings.TrimSpace(r.FormValue("group")))
	if !s.validGroupID(groupID) {
		s.redirectPermissions(w, r, pluginID, "", "请选择群")
		return
	}
	enabled := r.FormValue("enabled") != ""
	if err := s.store.SetNoMention(r.Context(), groupID, enabled); err != nil {
		s.redirectPermissions(w, r, pluginID, "", s.publicError(err))
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "conversation.no_mention", groupID,
		strconv.FormatBool(enabled))
	s.redirectPermissions(w, r, pluginID, "会话默认已更新", "")
}

func (s *Server) handlePermissionNames(w http.ResponseWriter, r *http.Request, session store.AdminSession) {
	pluginID := strings.TrimSpace(r.FormValue("plugin"))
	groupID := s.normalizeGroupID(strings.TrimSpace(r.FormValue("group")))
	if !s.validGroupID(groupID) {
		s.redirectPermissions(w, r, pluginID, "", "请选择群")
		return
	}
	if s.names == nil {
		s.redirectPermissions(w, r, pluginID, "", "名称读取服务不可用")
		return
	}
	if !s.names.EnqueueGroup(groupID, true) {
		s.redirectPermissions(w, r, pluginID, "", "名称读取队列已满，请稍后再试")
		return
	}
	_ = s.store.AddAudit(r.Context(), session.Actor, "permission.names", groupID, "requested")
	s.redirectPermissions(w, r, pluginID, "已加入名称读取队列（适配器批量接口限频，稍后会分次更新）", "")
}

func (s *Server) permissionPlugin(w http.ResponseWriter, r *http.Request, pluginID string) bool {
	if pluginID == "" {
		s.redirectPermissions(w, r, "", "", "请选择插件")
		return false
	}
	if _, found, err := s.store.GetPlugin(r.Context(), pluginID); err != nil || !found {
		s.redirectPermissions(w, r, pluginID, "", "插件不存在")
		return false
	}
	return true
}

// formEnabled reads a boolean form field. Radio/select forms send "1" or "0";
// older forms only sent the field when checked, so an empty value stays false.
func formEnabled(value string) bool {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "", "0", "false", "off", "no":
		return false
	default:
		return true
	}
}

func (s *Server) normalizeGroupID(value string) string {
	if s == nil || s.dir == nil {
		return strings.TrimSpace(value)
	}
	return s.dir.NormalizeGroupID(value)
}

func (s *Server) isGroupID(value string) bool {
	if s == nil || s.dir == nil {
		return strings.TrimSpace(value) != ""
	}
	return s.dir.IsGroupID(value)
}

func (s *Server) validGroupID(value string) bool {
	value = s.normalizeGroupID(value)
	if value == "" || len(value) > 128 {
		return false
	}
	if strings.ContainsAny(value, " \t\r\n\x00") {
		return false
	}
	// The injected adapter policy decides which IDs are valid for its channel.
	return s.isGroupID(value)
}

// wantsJSON reports whether the request came from the page's own fetch code.
// Plain form posts keep the redirect behaviour, so a browser without
// JavaScript still works.
func wantsJSON(r *http.Request) bool {
	return strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Requested-With")), "fetch") ||
		strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
}

func (s *Server) redirectPermissions(w http.ResponseWriter, r *http.Request, pluginID, message, problem string) {
	// The permissions page saves through fetch so a save never reloads the
	// document. A JSON answer keeps the same handler usable for both paths.
	if wantsJSON(r) {
		payload := map[string]any{"ok": problem == "", "plugin": pluginID}
		if message != "" {
			payload["message"] = message
		}
		if problem != "" {
			payload["error"] = problem
		}
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(payload)
		return
	}
	values := url.Values{}
	if pluginID != "" {
		values.Set("plugin", pluginID)
	}
	if message != "" {
		values.Set("msg", message)
	}
	if problem != "" {
		values.Set("err", problem)
	}
	target := "/permissions"
	if encoded := values.Encode(); encoded != "" {
		target += "?" + encoded
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}
