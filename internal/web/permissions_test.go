package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"relaybot/internal/domain"
	"relaybot/internal/store"
)

func permissionForm(values url.Values) *http.Request {
	request := httptest.NewRequest(http.MethodPost, "/permissions/policy", strings.NewReader(values.Encode()))
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	return request
}

func TestPermissionsPageRendersPluginPolicyForms(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	if err := server.store.SetPluginPolicy(ctx, "archive", "room@chatroom", false, domain.MentionRequire); err != nil {
		t.Fatal(err)
	}
	if err := server.store.SetRole(ctx, "room@chatroom", "wxid_admin", "admin"); err != nil {
		t.Fatal(err)
	}
	if _, err := server.store.AddACLRule(ctx, domain.ACLRule{
		PluginID: "archive", Effect: "deny", Scope: "member", GroupID: "room@chatroom", Subject: "wxid_bad",
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := server.store.AddACLRule(ctx, domain.ACLRule{
		PluginID: "archive", Effect: "allow", Scope: "member", GroupID: "room@chatroom", Subject: "wxid_good",
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.store.SetNoMention(ctx, "room@chatroom", true); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/permissions?plugin=archive", nil)
	server.handlePermissions(recorder, request, store.AdminSession{Actor: "admin", CSRF: testCSRF})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, marker := range []string{
		`action="/permissions/policy"`, `name="enabled_mode"`, `name="mention_mode"`,
		`action="/permissions/exception"`, `action="/permissions/role"`,
		"全局策略", "群例外", "room@chatroom", "wxid_admin", "wxid_bad", "wxid_good",
		"成员例外", "插件管理员",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("permissions page is missing %q", marker)
		}
	}
	if strings.Contains(body, `action="/permissions/no-mention"`) {
		t.Fatal("per-group no-mention form should be gone; wake strategy lives in the policy selectors")
	}
	if !strings.Contains(body, `value="require" checked`) {
		t.Fatalf("stored mention policy is not selected: %s", body)
	}
	if strings.Contains(body, `onsubmit=`) || strings.Contains(body, `onchange=`) {
		t.Fatal("permissions page must not rely on inline handlers under CSP")
	}
}

func TestPermissionPolicySavesDefaultAndGroup(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()

	recorder := httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "default": {"1"}, "mention": {"require"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("default status = %d location=%s", recorder.Code, recorder.Header().Get("Location"))
	}
	policy, found, err := server.store.GetPluginPolicy(ctx, "archive", "")
	if err != nil || !found || policy.Enabled || policy.Mention != domain.MentionRequire {
		t.Fatalf("default policy = %+v, found=%v, err=%v", policy, found, err)
	}

	recorder = httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"}, "enabled": {"1"}, "mention": {"never"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("group status = %d", recorder.Code)
	}
	policy, found, _ = server.store.GetPluginPolicy(ctx, "archive", "room@chatroom")
	if !found || !policy.Enabled || policy.Mention != domain.MentionNever {
		t.Fatalf("group policy = %+v, found=%v", policy, found)
	}
	assertAudit(t, server, "permission.policy", "group=room@chatroom enabled=true mention=never")

	// Deleting the group row returns it to the default policy.
	recorder = httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"}, "action": {"delete"},
	}), store.AdminSession{Actor: "admin"})
	if _, found, _ = server.store.GetPluginPolicy(ctx, "archive", "room@chatroom"); found {
		t.Fatal("group policy was not deleted")
	}
}

func TestPermissionPolicyRejectsBadGroup(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	recorder := httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"bad group"}, "enabled": {"1"},
	}), store.AdminSession{Actor: "admin"})
	if location := recorder.Header().Get("Location"); !strings.Contains(location, "err=") {
		t.Fatalf("location = %q", location)
	}
}

func TestPermissionPolicyModeDropdown(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	cases := []struct {
		mode    string
		enabled bool
		mention string
	}{
		{"disabled", false, domain.MentionInherit},
		{"require", true, domain.MentionRequire},
		{"never", true, domain.MentionNever},
	}
	for _, item := range cases {
		recorder := httptest.NewRecorder()
		server.handlePermissionPolicy(recorder, permissionForm(url.Values{
			"plugin": {"archive"}, "group": {"room@chatroom"}, "mode": {item.mode},
		}), store.AdminSession{Actor: "admin"})
		if recorder.Code != http.StatusSeeOther {
			t.Fatalf("%s status = %d", item.mode, recorder.Code)
		}
		policy, found, err := server.store.GetPluginPolicy(ctx, "archive", "room@chatroom")
		if err != nil || !found {
			t.Fatalf("%s policy missing: %v", item.mode, err)
		}
		if policy.Enabled != item.enabled || policy.Mention != item.mention {
			t.Fatalf("%s policy = %+v", item.mode, policy)
		}
	}

	// "Follow the default" removes the group row so a disabled default is
	// inherited instead of being overridden by an enabled row.
	recorder := httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"}, "mode": {"inherit"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("inherit status = %d", recorder.Code)
	}
	if _, found, _ := server.store.GetPluginPolicy(ctx, "archive", "room@chatroom"); found {
		t.Fatal("inherit must delete the group policy row")
	}
	assertAudit(t, server, "permission.policy", "reset group=room@chatroom follow default")
}

func TestPermissionPolicyDefaultDisabledWhitelistsGroups(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()

	recorder := httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "default": {"1"}, "enabled": {"0"}, "mention": {"require"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("default status = %d", recorder.Code)
	}
	policy, found, err := server.store.GetPluginPolicy(ctx, "archive", "")
	if err != nil || !found || policy.Enabled {
		t.Fatalf("default policy = %+v, found=%v, err=%v", policy, found, err)
	}

	// The add-group form enables that group and overrides the disabled default.
	recorder = httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group_manual": {"room@chatroom"}, "enabled": {"1"}, "mention": {"inherit"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("group status = %d", recorder.Code)
	}

	enabled, err := server.store.EffectivePluginPolicies(ctx, "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if policy := enabled["archive"]; !policy.Enabled {
		t.Fatalf("whitelisted group policy = %+v", policy)
	}
	other, err := server.store.EffectivePluginPolicies(ctx, "other@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if policy := other["archive"]; policy.Enabled {
		t.Fatalf("unlisted group must stay disabled: %+v", policy)
	}

	// The page must expose the default switch and mark the unlisted group as
	// following the (disabled) default.
	recorder = httptest.NewRecorder()
	server.handlePermissions(recorder, httptest.NewRequest(http.MethodGet, "/permissions?plugin=archive", nil),
		store.AdminSession{Actor: "admin", CSRF: testCSRF})
	body := recorder.Body.String()
	for _, marker := range []string{`value="off" checked`, `value="on" checked`, "未添加的群跟随全局策略"} {
		if !strings.Contains(body, marker) {
			t.Fatalf("permissions page is missing %q", marker)
		}
	}
}

func TestPermissionExceptionAddAndRemove(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	recorder := httptest.NewRecorder()
	server.handlePermissionException(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"},
		"effect": {"deny"}, "subject_manual": {"wxid_bad"}, "action": {"add"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	rules, err := server.store.ACLRules(ctx, "archive")
	if err != nil || len(rules) != 1 || rules[0].Effect != "deny" || rules[0].Subject != "wxid_bad" {
		t.Fatalf("rules = %+v, %v", rules, err)
	}
	if store.AclAllows(rules, nil, domain.ChatGroup, "room@chatroom", "wxid_bad") {
		t.Fatal("deny rule did not take effect")
	}
	assertAudit(t, server, "permission.exception", "group=room@chatroom deny wxid_bad")

	recorder = httptest.NewRecorder()
	server.handlePermissionException(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"},
		"rule_id": {"1"}, "action": {"remove"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("remove status = %d", recorder.Code)
	}
	if rules, _ = server.store.ACLRules(ctx, "archive"); len(rules) != 0 {
		t.Fatalf("rules after remove = %+v", rules)
	}
}

func TestPermissionRoleAndNoMention(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	recorder := httptest.NewRecorder()
	server.handlePermissionRole(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"},
		"username_manual": {"wxid_admin"}, "action": {"add"},
	}), store.AdminSession{Actor: "admin"})
	roles, _ := server.store.Roles(ctx, "room@chatroom", "wxid_admin")
	if len(roles) != 1 || roles[0] != "admin" {
		t.Fatalf("roles = %+v", roles)
	}
	assertAudit(t, server, "permission.role", "add wxid_admin")

	recorder = httptest.NewRecorder()
	server.handlePermissionRole(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"},
		"username": {"wxid_admin"}, "action": {"remove"},
	}), store.AdminSession{Actor: "admin"})
	if roles, _ = server.store.Roles(ctx, "room@chatroom", "wxid_admin"); len(roles) != 0 {
		t.Fatalf("roles after remove = %+v", roles)
	}

	recorder = httptest.NewRecorder()
	server.handlePermissionNoMention(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"}, "enabled": {"1"},
	}), store.AdminSession{Actor: "admin"})
	if noMention, err := server.store.ConversationNoMention(ctx, "room@chatroom"); err != nil || !noMention {
		t.Fatalf("no_mention = %v, %v", noMention, err)
	}
	assertAudit(t, server, "conversation.no_mention", "true")
}

func TestPermissionsPageShowsGlobalAndPluginAdmins(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	if err := server.store.SetSetting(ctx, "owner_ids", "wxid_owner"); err != nil {
		t.Fatal(err)
	}
	if err := server.store.SetSetting(ctx, "admin_ids", "wxid_robot_admin"); err != nil {
		t.Fatal(err)
	}
	if err := server.store.SetPluginPolicy(ctx, "archive", "room@chatroom", true, domain.MentionInherit); err != nil {
		t.Fatal(err)
	}
	if err := server.store.SetPluginAdmin(ctx, "archive", "room@chatroom", "wxid_plug_admin"); err != nil {
		t.Fatal(err)
	}
	recorder := httptest.NewRecorder()
	server.handlePermissions(recorder, httptest.NewRequest(http.MethodGet, "/permissions?plugin=archive", nil),
		store.AdminSession{Actor: "admin", CSRF: testCSRF})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, marker := range []string{
		"wxid_plug_admin", `action="/permissions/plugin-admin"`, "插件管理员",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("permissions page is missing %q", marker)
		}
	}
	if strings.Contains(body, "全局管理员") {
		t.Fatal("the duplicate global admin card must stay on the settings page")
	}
}

func TestPermissionPluginAdminAddAndRemove(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	recorder := httptest.NewRecorder()
	server.handlePermissionPluginAdmin(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"},
		"username_manual": {"wxid_plug"}, "action": {"add"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	grants, err := server.store.ListPluginAdmins(ctx, "archive", "room@chatroom")
	if err != nil || len(grants) != 1 || grants[0].Username != "wxid_plug" {
		t.Fatalf("grants = %+v err=%v", grants, err)
	}
	assertAudit(t, server, "permission.plugin_admin", "group=room@chatroom add wxid_plug")

	recorder = httptest.NewRecorder()
	server.handlePermissionPluginAdmin(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"room@chatroom"},
		"username": {"wxid_plug"}, "action": {"remove"},
	}), store.AdminSession{Actor: "admin"})
	if grants, _ := server.store.ListPluginAdmins(ctx, "archive", "room@chatroom"); len(grants) != 0 {
		t.Fatalf("grants after remove = %+v", grants)
	}
}

func TestSettingsSavesAdminIDs(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	recorder := httptest.NewRecorder()
	server.handleSettingsSave(recorder, permissionForm(url.Values{
		"owner_ids": {"wxid_owner"}, "admin_ids": {"wxid_a,wxid_b"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	stored, _, _ := server.store.GetSetting(context.Background(), "admin_ids")
	if stored != "wxid_a,wxid_b" {
		t.Fatalf("admin_ids = %q", stored)
	}
}

type fakeNameRefresher struct {
	groups []string
}

func (f *fakeNameRefresher) EnqueueGroup(groupID string, _ bool) bool {
	f.groups = append(f.groups, groupID)
	return true
}

func TestPermissionsPageShowsPluginStateAndGroupPicker(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	server.SetNameResolver(&fakeNameRefresher{})
	if err := server.store.SetPluginPolicy(ctx, "archive", "room@chatroom", true, domain.MentionRequire); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.store.SaveMessage(ctx, domain.Message{
		ExternalID: "m1", ConversationID: "other@chatroom", ChatType: domain.ChatGroup,
		RoomID: "other@chatroom", SenderID: "wxid_a", Direction: domain.DirectionInbound,
		MessageType: "text", Body: "hi", Timestamp: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	server.handlePermissions(recorder, httptest.NewRequest(http.MethodGet, "/permissions?plugin=archive", nil),
		store.AdminSession{Actor: "admin", CSRF: testCSRF})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	for _, marker := range []string{
		`data-auto-submit`, `name="group"`, `action="/permissions/names"`,
		"插件权限", "跟随", "添加群例外", "同步名称",
	} {
		if !strings.Contains(body, marker) {
			t.Fatalf("permissions page is missing %q", marker)
		}
	}
	if !strings.Contains(body, `value="other@chatroom"`) {
		t.Fatal("group picker does not list known conversations")
	}
	if !strings.Contains(body, `/assets/permissions.js?v=`) {
		t.Fatal("permissions page does not load its script")
	}
}

func TestPermissionsPickerCarriesEveryMemberAlias(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	if _, _, err := server.store.SaveMessage(ctx, domain.Message{
		ExternalID: "m1", ConversationID: "room@chatroom", ConversationName: "测试群",
		ChatType: domain.ChatGroup, RoomID: "room@chatroom", SenderID: "wxid_one",
		Direction: domain.DirectionInbound, MessageType: "text", Body: "hi", Timestamp: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}
	if err := server.store.UpsertRoomMemberProfile(ctx, "room@chatroom", "wxid_one", "小明", "阿明"); err != nil {
		t.Fatal(err)
	}
	if err := server.store.UpsertContactProfile(ctx, "wxid_one", "Ming", "明明同学", "friend"); err != nil {
		t.Fatal(err)
	}
	// Member pickers live on the group exception card, so give the group a row.
	if err := server.store.SetPluginPolicy(ctx, "archive", "room@chatroom", true, domain.MentionInherit); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	server.handlePermissions(recorder, httptest.NewRequest(http.MethodGet, "/permissions?plugin=archive", nil),
		store.AdminSession{Actor: "admin", CSRF: testCSRF})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := recorder.Body.String()
	if !strings.Contains(body, `data-combo`) || !strings.Contains(body, `data-placeholder`) {
		t.Fatal("pickers are not marked as comboboxes")
	}
	for _, alias := range []string{"阿明", "小明", "Ming", "明明同学", "wxid_one"} {
		if !strings.Contains(body, alias) {
			t.Fatalf("picker search index is missing %q", alias)
		}
	}
	if !strings.Contains(body, `data-search="阿明 小明 Ming 明明同学 wxid_one"`) {
		t.Fatal("member options do not carry the full alias list")
	}
}

func TestPermissionPolicyNormalizesChatroomSuffix(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	recorder := httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"RoomX@Chatroom"}, "mode": {"require"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	policy, found, err := server.store.GetPluginPolicy(context.Background(), "archive", "RoomX@chatroom")
	if err != nil || !found || !policy.Enabled || policy.Mention != domain.MentionRequire {
		t.Fatalf("policy = %+v found=%v err=%v", policy, found, err)
	}
}

func TestPermissionPolicyAcceptsManualGroupID(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	recorder := httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group_manual": {"999@CHATROOM"}, "enabled": {"1"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	if _, found, _ := server.store.GetPluginPolicy(context.Background(), "archive", "999@chatroom"); !found {
		t.Fatal("manual group ID was not saved")
	}
}

func TestPermissionsFragmentOmitsTheLayout(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	recorder := httptest.NewRecorder()
	server.handlePermissions(recorder, httptest.NewRequest(http.MethodGet, "/permissions?fragment=1&plugin=archive", nil),
		store.AdminSession{Actor: "admin", CSRF: testCSRF})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d", recorder.Code)
	}
	body := strings.TrimSpace(recorder.Body.String())
	if !strings.HasPrefix(body, `<div id="permissions-content"`) {
		t.Fatalf("fragment does not start with the content root: %.80s", body)
	}
	for _, unwanted := range []string{"<html", "permissions.js", "class=\"sidebar\""} {
		if strings.Contains(body, unwanted) {
			t.Fatalf("fragment leaked page chrome %q", unwanted)
		}
	}
}

func TestPermissionsHidesInheritedGroupsWhenDefaultDisabled(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	ctx := context.Background()
	if err := server.store.SetPluginPolicy(ctx, "archive", "", false, domain.MentionInherit); err != nil {
		t.Fatal(err)
	}
	if err := server.store.SetPluginPolicy(ctx, "archive", "room@chatroom", true, domain.MentionInherit); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.store.SaveMessage(ctx, domain.Message{
		ExternalID: "m1", ConversationID: "other@chatroom", ChatType: domain.ChatGroup,
		RoomID: "other@chatroom", SenderID: "wxid_a", Direction: domain.DirectionInbound,
		MessageType: "text", Body: "hi", Timestamp: time.Now(),
	}); err != nil {
		t.Fatal(err)
	}

	recorder := httptest.NewRecorder()
	server.handlePermissions(recorder, httptest.NewRequest(http.MethodGet, "/permissions?plugin=archive", nil),
		store.AdminSession{Actor: "admin", CSRF: testCSRF})
	body := recorder.Body.String()
	if !strings.Contains(body, `data-group="room@chatroom"`) {
		t.Fatal("the explicitly configured group card is missing")
	}
	if strings.Contains(body, `data-group="other@chatroom"`) {
		t.Fatal("a group that merely inherits a disabled default must not render a card")
	}
	if !strings.Contains(body, `<option value="other@chatroom"`) {
		t.Fatal("the inherited group must stay selectable in the add picker")
	}
}

func TestPermissionSaveReturnsJSONForFetch(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	request := permissionForm(url.Values{
		"plugin": {"archive"}, "default": {"1"}, "enabled": {"0"}, "mention": {"require"},
	})
	request.Header.Set("X-Requested-With", "fetch")
	recorder := httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, request, store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d body=%s", recorder.Code, recorder.Body.String())
	}
	if recorder.Header().Get("Location") != "" {
		t.Fatal("JSON saves must not redirect")
	}
	var payload struct {
		OK      bool   `json:"ok"`
		Message string `json:"message"`
		Error   string `json:"error"`
	}
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode payload: %v body=%s", err, recorder.Body.String())
	}
	if !payload.OK || payload.Message == "" || payload.Error != "" {
		t.Fatalf("payload = %+v", payload)
	}
	policy, found, err := server.store.GetPluginPolicy(context.Background(), "archive", "")
	if err != nil || !found || policy.Enabled {
		t.Fatalf("policy = %+v found=%v err=%v", policy, found, err)
	}

	badRequest := permissionForm(url.Values{"plugin": {"missing"}, "default": {"1"}})
	badRequest.Header.Set("Accept", "application/json")
	recorder = httptest.NewRecorder()
	server.handlePermissionPolicy(recorder, badRequest, store.AdminSession{Actor: "admin"})
	if err := json.Unmarshal(recorder.Body.Bytes(), &payload); err != nil {
		t.Fatalf("decode error payload: %v", err)
	}
	if payload.OK || payload.Error == "" {
		t.Fatalf("error payload = %+v", payload)
	}
}

func TestPermissionNamesEnqueuesRefresh(t *testing.T) {
	server := newConsoleTestServer(t, &fakeAdmin{})
	refresher := &fakeNameRefresher{}
	server.SetNameResolver(refresher)
	recorder := httptest.NewRecorder()
	server.handlePermissionNames(recorder, permissionForm(url.Values{
		"plugin": {"archive"}, "group": {"123@Chatroom"},
	}), store.AdminSession{Actor: "admin"})
	if recorder.Code != http.StatusSeeOther {
		t.Fatalf("status = %d", recorder.Code)
	}
	if len(refresher.groups) != 1 || refresher.groups[0] != "123@chatroom" {
		t.Fatalf("enqueued groups = %#v", refresher.groups)
	}
	assertAudit(t, server, "permission.names", "requested")
}
