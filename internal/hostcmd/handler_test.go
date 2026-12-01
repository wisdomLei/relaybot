package hostcmd

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"relaybot/internal/directory"
	"relaybot/internal/domain"
	"relaybot/internal/perm"
	"relaybot/internal/router"
	"relaybot/internal/store"
)

type fakeToggler struct {
	calls []struct {
		id      string
		enabled bool
	}
}

func (f *fakeToggler) SetEnabled(_ context.Context, id string, enabled bool) error {
	f.calls = append(f.calls, struct {
		id      string
		enabled bool
	}{id, enabled})
	return nil
}

type hostEnv struct {
	handler *Handler
	store   *store.Store
	toggler *fakeToggler
}

type testGroupPolicy struct{}

func (testGroupPolicy) NormalizeGroupID(value string) string {
	value = strings.TrimSpace(value)
	const suffix = "@chatroom"
	if len(value) > len(suffix) && strings.EqualFold(value[len(value)-len(suffix):], suffix) {
		return value[:len(value)-len(suffix)] + suffix
	}
	return value
}

func (testGroupPolicy) IsGroupID(value string) bool {
	return strings.HasSuffix(strings.ToLower(strings.TrimSpace(value)), "@chatroom")
}

func (testGroupPolicy) IsMemberID(value string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(value)), "wxid_")
}

func newHostEnv(t *testing.T) *hostEnv {
	t.Helper()
	st, err := store.Open(filepath.Join(t.TempDir(), "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ctx := context.Background()
	for _, plugin := range []domain.Plugin{
		{ID: "archive", Name: "史官", Version: "1"},
		{ID: "echo", Name: "回显", Version: "1"},
	} {
		if err := st.UpsertPlugin(ctx, plugin); err != nil {
			t.Fatal(err)
		}
	}
	for id, title := range map[string]string{
		"g1@chatroom": "工作群",
		"g2@chatroom": "工作群",
		"g3@chatroom": "闲聊群",
	} {
		if err := st.SetNoMention(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		if err := st.SetConversationTitle(ctx, id, title); err != nil {
			t.Fatal(err)
		}
	}
	if err := st.UpsertRoomMemberProfile(ctx, "g1@chatroom", "wxid_user", "张三", "张三"); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertRoomMemberProfile(ctx, "g1@chatroom", "wxid_admin", "李四", "李四"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRole(ctx, "g1@chatroom", "wxid_admin", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "owner_ids", "wxid_owner"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "admin_ids", "wxid_admin2"); err != nil {
		t.Fatal(err)
	}
	toggler := &fakeToggler{}
	resolver := perm.NewResolver(st)
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	handler := New(st, toggler, resolver, logger)
	handler.SetDirectory(directory.New(st, testGroupPolicy{}))
	handler.cooldown = 0
	return &hostEnv{handler: handler, store: st, toggler: toggler}
}

func hostRequest(user, group, body string) Request {
	tokens, _ := router.SlashTokens(body)
	return Request{UserID: user, GroupID: group, Tokens: tokens, ChatType: domain.ChatGroup}
}

func TestHelpFiltersByRole(t *testing.T) {
	env := newHostEnv(t)
	plain := env.handler.Handle(context.Background(), hostRequest("wxid_plain", "g1@chatroom", "/relaybot help"))
	if !strings.Contains(plain, "whoami") || strings.Contains(plain, "grant admin") {
		t.Fatalf("plain member help = %q", plain)
	}
	owner := env.handler.Handle(context.Background(), hostRequest("wxid_owner", "g1@chatroom", "/relaybot help"))
	for _, marker := range []string{"grant admin", "plugin enable", "perm default"} {
		if !strings.Contains(owner, marker) {
			t.Fatalf("owner help missing %q: %q", marker, owner)
		}
	}
}

func TestWhoamiReportsOwner(t *testing.T) {
	env := newHostEnv(t)
	text := env.handler.Handle(context.Background(), hostRequest("wxid_owner", "g1@chatroom", "/权限 whoami"))
	if !strings.Contains(text, "owner") {
		t.Fatalf("whoami = %q", text)
	}
}

func TestGroupAdminSetsPolicyInOwnGroup(t *testing.T) {
	env := newHostEnv(t)
	text := env.handler.Handle(context.Background(), hostRequest("wxid_admin", "g1@chatroom", "/relaybot perm set echo off"))
	if !strings.Contains(text, "停用") {
		t.Fatalf("reply = %q", text)
	}
	policy, found, err := env.store.GetPluginPolicy(context.Background(), "echo", "g1@chatroom")
	if err != nil || !found || policy.Enabled {
		t.Fatalf("policy = %+v found=%v err=%v", policy, found, err)
	}
}

func TestPermInheritAndDefaultWhitelist(t *testing.T) {
	env := newHostEnv(t)
	ctx := context.Background()
	if err := env.store.UpsertPlugin(ctx, domain.Plugin{ID: "ai", Name: "智能助手", Version: "1"}); err != nil {
		t.Fatal(err)
	}

	// Only selected groups may use the plugin: disable the default first.
	text := env.handler.Handle(ctx, hostRequest("wxid_owner", "", "/relaybot perm default ai off"))
	if !strings.Contains(text, "停用") {
		t.Fatalf("default off reply = %q", text)
	}
	policy, found, err := env.store.GetPluginPolicy(ctx, "ai", "")
	if err != nil || !found || policy.Enabled {
		t.Fatalf("default policy = %+v found=%v err=%v", policy, found, err)
	}

	env.handler.Handle(ctx, hostRequest("wxid_owner", "", "/relaybot perm set ai on 闲聊群"))
	effective, err := env.store.EffectivePluginPolicies(ctx, "g3@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if policy := effective["ai"]; !policy.Enabled {
		t.Fatalf("whitelisted group = %+v", policy)
	}
	effective, _ = env.store.EffectivePluginPolicies(ctx, "g2@chatroom")
	if policy := effective["ai"]; policy.Enabled {
		t.Fatalf("unlisted group must follow the disabled default: %+v", policy)
	}

	// "inherit" removes the group row and returns to the disabled default.
	env.handler.Handle(ctx, hostRequest("wxid_owner", "", "/relaybot perm set ai inherit 闲聊群"))
	if _, found, _ := env.store.GetPluginPolicy(ctx, "ai", "g3@chatroom"); found {
		t.Fatal("inherit must delete the group policy row")
	}
	effective, _ = env.store.EffectivePluginPolicies(ctx, "g3@chatroom")
	if policy := effective["ai"]; policy.Enabled {
		t.Fatalf("inherited group = %+v", policy)
	}

	// Removing the default row restores the built-in enabled policy.
	env.handler.Handle(ctx, hostRequest("wxid_owner", "", "/relaybot perm default ai inherit"))
	effective, _ = env.store.EffectivePluginPolicies(ctx, "g3@chatroom")
	if _, found := effective["ai"]; found {
		t.Fatalf("default row must be removed: %+v", effective["ai"])
	}
}

func TestGroupAdminCannotCrossGroup(t *testing.T) {
	env := newHostEnv(t)
	text := env.handler.Handle(context.Background(), hostRequest("wxid_admin", "g1@chatroom", "/relaybot perm set echo off 闲聊群"))
	if !strings.Contains(text, "权限不足") {
		t.Fatalf("cross-group reply = %q", text)
	}
}

func TestPrivateRequiresGroup(t *testing.T) {
	env := newHostEnv(t)
	request := hostRequest("wxid_owner", "", "/relaybot perm set echo off")
	text := env.handler.Handle(context.Background(), request)
	if !strings.Contains(text, "私聊中必须指定群") {
		t.Fatalf("private reply = %q", text)
	}
}

func TestGroupNameResolution(t *testing.T) {
	env := newHostEnv(t)
	request := hostRequest("wxid_owner", "", "/relaybot perm set echo never 闲聊群")
	text := env.handler.Handle(context.Background(), request)
	if !strings.Contains(text, "闲聊群") || strings.Contains(text, "g3@chatroom") {
		t.Fatalf("resolved reply = %q", text)
	}
	if _, found, _ := env.store.GetPluginPolicy(context.Background(), "echo", "g3@chatroom"); !found {
		t.Fatal("policy for the resolved group was not saved")
	}

	ambiguous := env.handler.Handle(context.Background(), hostRequest("wxid_owner", "", "/relaybot perm set echo never 工作群"))
	if !strings.Contains(ambiguous, "匹配到 2 个群") || !strings.Contains(ambiguous, "g1@chatroom") || !strings.Contains(ambiguous, "g2@chatroom") {
		t.Fatalf("ambiguous reply = %q", ambiguous)
	}

	notFound := env.handler.Handle(context.Background(), hostRequest("wxid_owner", "", "/relaybot perm set echo never 不存在的群"))
	if !strings.Contains(notFound, "未找到群") {
		t.Fatalf("not-found reply = %q", notFound)
	}
}

func TestAtMentionResolvesMember(t *testing.T) {
	env := newHostEnv(t)
	text := env.handler.Handle(context.Background(), hostRequest("wxid_admin", "g1@chatroom", "/relaybot grant plugin-admin @张三 archive"))
	if !strings.Contains(text, "张三") {
		t.Fatalf("reply = %q", text)
	}
	grants, err := env.store.ListPluginAdmins(context.Background(), "archive", "g1@chatroom")
	if err != nil || len(grants) != 1 || grants[0].Username != "wxid_user" {
		t.Fatalf("grants = %+v err=%v", grants, err)
	}
}

func TestGrantReplyKeepsInternalIDsOutOfTheChat(t *testing.T) {
	env := newHostEnv(t)
	request := hostRequest("wxid_owner", "g1@chatroom", "/relaybot grant plugin-admin wxid_user archive")
	text := env.handler.Handle(context.Background(), request)
	for _, leaked := range []string{"wxid_user", "archive", "g1@chatroom"} {
		if strings.Contains(text, leaked) {
			t.Fatalf("reply leaks %q: %q", leaked, text)
		}
	}
	for _, wanted := range []string{"张三", "史官", "工作群"} {
		if !strings.Contains(text, wanted) {
			t.Fatalf("reply is missing %q: %q", wanted, text)
		}
	}
	if count := strings.Count(text, "工作群"); count != 1 {
		t.Fatalf("the group title must appear once, got %d: %q", count, text)
	}
}

func TestMentionListTargetsEveryMember(t *testing.T) {
	env := newHostEnv(t)
	ctx := context.Background()
	request := hostRequest("wxid_owner", "g1@chatroom", "/relaybot grant group-admin")
	request.Mentions = []string{"wxid_bot", "wxid_user", "wxid_admin"}
	request.BotID = "wxid_bot"
	text := env.handler.Handle(ctx, request)
	if !strings.Contains(text, "张三") || !strings.Contains(text, "李四") {
		t.Fatalf("reply should list both members: %q", text)
	}
	if strings.Contains(text, "wxid_bot") {
		t.Fatalf("the bot itself must not be a target: %q", text)
	}
	for _, member := range []string{"wxid_user", "wxid_admin"} {
		roles, err := env.store.Roles(ctx, "g1@chatroom", member)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, role := range roles {
			if role == "admin" {
				found = true
			}
		}
		if !found {
			t.Fatalf("%s was not made a group admin: %v", member, roles)
		}
	}
	botRoles, _ := env.store.Roles(ctx, "g1@chatroom", "wxid_bot")
	if len(botRoles) != 0 {
		t.Fatalf("bot roles = %v", botRoles)
	}
}

func TestMentionListShiftsTypedArguments(t *testing.T) {
	env := newHostEnv(t)
	ctx := context.Background()
	request := hostRequest("wxid_admin", "g1@chatroom", "/relaybot grant plugin-admin @张三 archive")
	request.Mentions = []string{"wxid_admin2"}
	request.BotID = "wxid_bot"
	text := env.handler.Handle(ctx, request)
	if !strings.Contains(text, "史官") || !strings.Contains(text, "工作群") {
		t.Fatalf("reply = %q", text)
	}
	grants, err := env.store.ListPluginAdmins(ctx, "archive", "g1@chatroom")
	if err != nil || len(grants) != 1 || grants[0].Username != "wxid_admin2" {
		t.Fatalf("the mention list must win over the typed @name: %+v err=%v", grants, err)
	}
}

func TestACLAddUsesEveryMention(t *testing.T) {
	env := newHostEnv(t)
	ctx := context.Background()
	request := hostRequest("wxid_admin", "g1@chatroom", "/relaybot acl add archive deny")
	request.Mentions = []string{"wxid_bot", "wxid_user", "wxid_admin2"}
	request.BotID = "wxid_bot"
	text := env.handler.Handle(ctx, request)
	if !strings.Contains(text, "张三") || !strings.Contains(text, "禁止名单") {
		t.Fatalf("reply = %q", text)
	}
	rules, err := env.store.ACLRules(ctx, "archive")
	if err != nil {
		t.Fatal(err)
	}
	subjects := make(map[string]bool)
	for _, rule := range rules {
		if rule.GroupID == "g1@chatroom" {
			subjects[rule.Subject] = true
		}
	}
	if !subjects["wxid_user"] || !subjects["wxid_admin2"] || subjects["wxid_bot"] {
		t.Fatalf("acl subjects = %v", subjects)
	}
}

func TestPluginAdminOnlyManagesOwnPlugin(t *testing.T) {
	env := newHostEnv(t)
	ctx := context.Background()
	if err := env.store.SetPluginAdmin(ctx, "archive", "g1@chatroom", "wxid_pa"); err != nil {
		t.Fatal(err)
	}
	denied := env.handler.Handle(ctx, hostRequest("wxid_pa", "g1@chatroom", "/relaybot perm set echo off"))
	if !strings.Contains(denied, "权限不足") {
		t.Fatalf("other plugin reply = %q", denied)
	}
	allowed := env.handler.Handle(ctx, hostRequest("wxid_pa", "g1@chatroom", "/relaybot perm set archive off"))
	if !strings.Contains(allowed, "停用") {
		t.Fatalf("own plugin reply = %q", allowed)
	}
}

func TestAdminCannotGrantAdmin(t *testing.T) {
	env := newHostEnv(t)
	text := env.handler.Handle(context.Background(), hostRequest("wxid_admin2", "g1@chatroom", "/relaybot grant admin wxid_user"))
	if !strings.Contains(text, "权限不足") {
		t.Fatalf("reply = %q", text)
	}
	stored, _, _ := env.store.GetSetting(context.Background(), "admin_ids")
	if strings.Contains(stored, "wxid_user") {
		t.Fatalf("admin_ids = %q", stored)
	}
}

func TestGlobalToggleIsOwnerOnly(t *testing.T) {
	env := newHostEnv(t)
	denied := env.handler.Handle(context.Background(), hostRequest("wxid_admin2", "g1@chatroom", "/relaybot plugin disable echo"))
	if !strings.Contains(denied, "权限不足") {
		t.Fatalf("admin reply = %q", denied)
	}
	allowed := env.handler.Handle(context.Background(), hostRequest("wxid_owner", "g1@chatroom", "/relaybot plugin disable echo"))
	if !strings.Contains(allowed, "已停用") {
		t.Fatalf("owner reply = %q", allowed)
	}
	if len(env.toggler.calls) != 1 || env.toggler.calls[0].id != "echo" || env.toggler.calls[0].enabled {
		t.Fatalf("toggler calls = %+v", env.toggler.calls)
	}
}

func TestCooldown(t *testing.T) {
	env := newHostEnv(t)
	env.handler.cooldown = 2 * time.Second
	ctx := context.Background()
	first := env.handler.Handle(ctx, hostRequest("wxid_owner", "g1@chatroom", "/relaybot whoami"))
	if strings.Contains(first, "操作太快") {
		t.Fatalf("first call cooled down: %q", first)
	}
	second := env.handler.Handle(ctx, hostRequest("wxid_owner", "g1@chatroom", "/relaybot whoami"))
	if !strings.Contains(second, "操作太快") {
		t.Fatalf("second call = %q", second)
	}
}
