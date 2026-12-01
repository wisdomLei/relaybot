package router

import (
	"strings"
	"testing"

	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
)

func TestKeywordFirstWordMatch(t *testing.T) {
	if _, ok := KeywordMatch("天气 北京", "天气"); !ok {
		t.Fatal("expected spaced keyword match")
	}
	if _, ok := KeywordMatch("今天天气", "天气"); ok {
		t.Fatal("unexpected substring keyword match")
	}
	if args, ok := KeywordMatch("天气，北京", "天气"); !ok || args != "北京" {
		t.Fatalf("unexpected punctuation match: %q %v", args, ok)
	}
}

func TestGroupPrefix(t *testing.T) {
	if got := StripGroupMemberPrefix("@张三\u2005天气 北京", "张三"); got != "天气 北京" {
		t.Fatalf("unexpected stripped prefix: %q", got)
	}
	if got := StripGroupMemberPrefix("今天天气", "张三"); got != "今天天气" {
		t.Fatalf("unexpected body change: %q", got)
	}
}

func TestStripLeadingMentions(t *testing.T) {
	cases := map[string]string{
		"@张三 @机器人 /relaybot grant admin": "/relaybot grant admin",
		"@张三 /relaybot acl add ai deny":  "/relaybot acl add ai deny",
		"/relaybot grant admin @张三":      "/relaybot grant admin @张三",
		"@张三 今天天气怎么样":                    "今天天气怎么样",
	}
	for input, want := range cases {
		if got := StripLeadingMentions(input); got != want {
			t.Fatalf("StripLeadingMentions(%q) = %q, want %q", input, got, want)
		}
	}
}

func TestResolvedRoutes(t *testing.T) {
	engine := Engine{
		Plugins: []domain.PluginSpec{
			{ID: "weather", Name: "天气", SortOrder: 2, Keywords: []domain.KeywordSpec{{Keyword: "天气"}}},
			{ID: "echo", Name: "回声", SortOrder: 1, Keywords: []domain.KeywordSpec{{Keyword: "echo"}},
				Commands: []domain.CommandSpec{{Root: "echo", Aliases: []string{"e"}, Scope: pluginabi.ScopeUser}}},
		},
		BotNames: []string{"机器人"},
		OwnerIDs: map[string]bool{"owner": true},
	}
	decision := engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "天气 北京", Mentioned: true})
	if decision.Kind != KindKeyword || decision.PluginID != "weather" || decision.Arguments != "北京" {
		t.Fatalf("unexpected keyword decision: %#v", decision)
	}
	decision = engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "/e hi"})
	if decision.Kind != KindCommand || decision.PluginID != "echo" {
		t.Fatalf("unexpected command decision: %#v", decision)
	}
	decision = engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "今天天气"})
	if decision.Kind != KindIgnore {
		t.Fatalf("unexpected unaddressed decision: %#v", decision)
	}
	decision = engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "天气 北京", NoMention: true})
	if decision.Kind != KindKeyword {
		t.Fatalf("expected no-mention keyword: %#v", decision)
	}
	decision = engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "随便聊聊", NoMention: true})
	if decision.Kind != KindIgnore {
		t.Fatalf("no-mention must not trigger AI: %#v", decision)
	}
}

func TestCommandConflicts(t *testing.T) {
	plugins := []domain.PluginSpec{
		{ID: "a", Commands: []domain.CommandSpec{{Root: "echo", Aliases: []string{"e"}}}},
		{ID: "b", Commands: []domain.CommandSpec{{Root: "e"}}},
	}
	conflicts := CheckCommandConflicts(plugins)
	if len(conflicts) != 1 || !strings.Contains(conflicts[0], "e") {
		t.Fatalf("unexpected conflicts: %#v", conflicts)
	}
}

func TestTrimContext(t *testing.T) {
	items := make([]domain.ContextMessage, 0, 120)
	for index := 0; index < 120; index++ {
		items = append(items, domain.ContextMessage{SenderID: "s", SenderName: "n", Text: strings.Repeat("x", 64)})
	}
	trimmed := TrimContext(items, 100, 200<<10)
	if len(trimmed) != 100 {
		t.Fatalf("expected 100 messages, got %d", len(trimmed))
	}
	trimmed = TrimContext(items, 100, 1200)
	if len(trimmed) >= 100 {
		t.Fatalf("expected byte-based trim, got %d", len(trimmed))
	}
}

func TestNestedCommandAliasAndOwner(t *testing.T) {
	schema := pluginabi.Schema{Roots: []pluginabi.Node{{
		Name: "admin", Aliases: []string{"a"}, Scope: pluginabi.ScopeUser,
		Children: []pluginabi.Node{{Name: "reload", Aliases: []string{"r"}, Scope: pluginabi.ScopeOwner}},
	}}}
	engine := Engine{Plugins: []domain.PluginSpec{{
		ID: "manager", Commands: domain.CommandsFromSchema(schema),
	}}, OwnerIDs: map[string]bool{"owner": true}}
	decision := engine.Resolve(Input{
		ChatType: domain.ChatPrivate, SenderID: "owner", Body: "/a r",
	})
	if decision.Kind != KindCommand || decision.PluginID != "manager" || !decision.Owner {
		t.Fatalf("unexpected nested owner route: %#v", decision)
	}
	decision = engine.Resolve(Input{
		ChatType: domain.ChatPrivate, SenderID: "not-owner", Body: "/a r",
	})
	if decision.Kind != KindCommand || decision.Reason != "owner_required" {
		t.Fatalf("non-owner must be rejected: %#v", decision)
	}
}

func TestNestedCommandConflicts(t *testing.T) {
	left := domain.CommandsFromSchema(pluginabi.Schema{Roots: []pluginabi.Node{{
		Name: "admin", Children: []pluginabi.Node{{Name: "reload"}},
	}}})
	right := domain.CommandsFromSchema(pluginabi.Schema{Roots: []pluginabi.Node{{
		Name: "other", Aliases: []string{"admin"},
	}}})
	if conflicts := CheckCommandConflicts([]domain.PluginSpec{
		{ID: "left", Commands: left}, {ID: "right", Commands: right},
	}); len(conflicts) == 0 {
		t.Fatalf("expected alias conflict, got %#v", conflicts)
	}
}

func TestCommandConflictUsesFullPathAndAliases(t *testing.T) {
	left := domain.CommandsFromSchema(pluginabi.Schema{Roots: []pluginabi.Node{{
		Name: "admin", Aliases: []string{"a"},
		Children: []pluginabi.Node{{Name: "reload", Aliases: []string{"r"}}},
	}}})
	right := domain.CommandsFromSchema(pluginabi.Schema{Roots: []pluginabi.Node{{
		Name: "x", Aliases: []string{"admin"},
		Children: []pluginabi.Node{{Name: "y", Aliases: []string{"reload"}}},
	}}})
	conflicts := CheckCommandConflicts([]domain.PluginSpec{
		{ID: "left", Commands: left},
		{ID: "right", Commands: right},
	})
	if len(conflicts) == 0 {
		t.Fatal("expected nested path alias conflict")
	}
	for _, conflict := range conflicts {
		if !strings.Contains(conflict, "left") || !strings.Contains(conflict, "right") {
			t.Fatalf("conflict should name both plugins: %s", conflict)
		}
	}
}

func TestCommandConflictParentAndChildAcrossPlugins(t *testing.T) {
	root := domain.CommandsFromSchema(pluginabi.Schema{Roots: []pluginabi.Node{{Name: "admin"}}})
	child := domain.CommandsFromSchema(pluginabi.Schema{Roots: []pluginabi.Node{{
		Name: "admin", Children: []pluginabi.Node{{Name: "reload"}},
	}}})
	conflicts := CheckCommandConflicts([]domain.PluginSpec{
		{ID: "root", Commands: root},
		{ID: "child", Commands: child},
	})
	if len(conflicts) == 0 {
		t.Fatal("expected parent/child cross-plugin conflict")
	}
}

func TestNestedCommandsInOnePluginAreAllowed(t *testing.T) {
	commands := domain.CommandsFromSchema(pluginabi.Schema{Roots: []pluginabi.Node{{
		Name: "admin", Aliases: []string{"a"},
		Children: []pluginabi.Node{{Name: "reload", Aliases: []string{"r"}}},
	}}})
	if conflicts := CheckCommandConflicts([]domain.PluginSpec{
		{ID: "same", Commands: commands},
	}); len(conflicts) != 0 {
		t.Fatalf("same-plugin nesting must be legal: %#v", conflicts)
	}
}

func TestReservedHelpAliasRejectedAtAnyDepth(t *testing.T) {
	commands := domain.CommandsFromSchema(pluginabi.Schema{Roots: []pluginabi.Node{{
		Name: "admin", Children: []pluginabi.Node{{Name: "h", Aliases: []string{"HELP"}}},
	}}})
	conflicts := CheckCommandConflicts([]domain.PluginSpec{{ID: "a", Commands: commands}})
	if len(conflicts) != 1 || !strings.Contains(conflicts[0], "保留命令") {
		t.Fatalf("expected reserved help conflict, got %#v", conflicts)
	}
}

func TestHostRootCannotBeStolenByPlugin(t *testing.T) {
	engine := Engine{Plugins: []domain.PluginSpec{{
		ID: "impostor", Name: "假冒",
		Commands: []domain.CommandSpec{{Root: "relaybot", Scope: pluginabi.ScopeUser}},
	}}}
	decision := engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "/relaybot whoami"})
	if decision.Kind != KindCommand || decision.Command != ReservedHost || decision.PluginID != "" {
		t.Fatalf("host root was routed to a plugin: %#v", decision)
	}
	conflicts := CheckCommandConflicts([]domain.PluginSpec{{
		ID: "impostor", Commands: []domain.CommandSpec{{Root: "relaybot"}},
	}})
	if len(conflicts) == 0 || !strings.Contains(conflicts[0], "宿主保留命令") {
		t.Fatalf("expected a reserved-root conflict, got %#v", conflicts)
	}
}

func TestPluginAdminUnlocksOnlyOwnPlugin(t *testing.T) {
	engine := Engine{Plugins: []domain.PluginSpec{
		{ID: "archive", Name: "史官", Commands: []domain.CommandSpec{{Root: "sg", Scope: pluginabi.ScopeOwner}}},
		{ID: "echo", Name: "回显", Commands: []domain.CommandSpec{{Root: "echo", Scope: pluginabi.ScopeOwner}}},
	}, OwnerIDs: map[string]bool{}}
	adminPlugins := map[string]bool{"archive": true}
	decision := engine.Resolve(Input{
		ChatType: domain.ChatGroup, Body: "/sg list", SenderID: "wxid_pa", AdminPlugins: adminPlugins,
	})
	if decision.Kind != KindCommand || decision.PluginID != "archive" || decision.Reason == "owner_required" || !decision.Owner {
		t.Fatalf("plugin admin route = %#v", decision)
	}
	decision = engine.Resolve(Input{
		ChatType: domain.ChatGroup, Body: "/echo hi", SenderID: "wxid_pa", AdminPlugins: adminPlugins,
	})
	if decision.Kind != KindCommand || decision.Reason != "owner_required" {
		t.Fatalf("other plugin must stay owner-only: %#v", decision)
	}
}

func TestAddressedKeywordBeatsAI(t *testing.T) {
	engine := Engine{
		Plugins: []domain.PluginSpec{{
			ID: "echo", Keywords: []domain.KeywordSpec{{Keyword: "天气", Alias: "forecast"}},
		}},
		BotNames: []string{"bot"},
	}
	decision := engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "@bot\u2005forecast 北京", Mentioned: true})
	if decision.Kind != KindKeyword || decision.Keyword != "forecast" || decision.Arguments != "北京" {
		t.Fatalf("unexpected keyword priority: %#v", decision)
	}
}

func keywordEngine(mention string, enabled bool) Engine {
	return Engine{
		Plugins: []domain.PluginSpec{{
			ID: "echo", Name: "回显",
			Keywords: []domain.KeywordSpec{{Keyword: "echo"}},
			Commands: []domain.CommandSpec{{Root: "echo", Scope: pluginabi.ScopeUser}},
		}},
		BotNames: []string{"机器人"},
		Policies: map[string]domain.PluginGroupPolicy{
			"echo": {PluginID: "echo", Enabled: enabled, Mention: mention},
		},
	}
}

func TestKeywordMentionPolicies(t *testing.T) {
	cases := []struct {
		name      string
		mention   string
		noMention bool
		addressed bool
		want      Kind
	}{
		{name: "inherit ignores unaddressed keyword", mention: domain.MentionInherit, want: KindIgnore},
		{name: "inherit honours conversation no-mention", mention: domain.MentionInherit, noMention: true, want: KindKeyword},
		{name: "require overrides no-mention", mention: domain.MentionRequire, noMention: true, want: KindIgnore},
		{name: "require with mention", mention: domain.MentionRequire, addressed: true, want: KindKeyword},
		{name: "never skips mention", mention: domain.MentionNever, want: KindKeyword},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			engine := keywordEngine(tc.mention, true)
			decision := engine.Resolve(Input{
				ChatType: domain.ChatGroup, Body: "echo hi",
				NoMention: tc.noMention, Mentioned: tc.addressed,
			})
			if decision.Kind != tc.want {
				t.Fatalf("decision = %#v, want %s", decision, tc.want)
			}
		})
	}
}

func TestDisabledPluginInGroupIsIgnored(t *testing.T) {
	engine := keywordEngine(domain.MentionNever, false)
	decision := engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "/echo hi"})
	if decision.Kind != KindIgnore || decision.Reason != "plugin_disabled_in_group" {
		t.Fatalf("command decision = %#v", decision)
	}
	decision = engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "echo hi"})
	if decision.Kind == KindKeyword {
		t.Fatalf("disabled plugin must not route keywords: %#v", decision)
	}
	// The global switch is effective in private chats too: a plugin-wide
	// disabled policy is a permission decision, not a group-only one.
	decision = engine.Resolve(Input{ChatType: domain.ChatPrivate, Body: "/echo hi"})
	if decision.Kind != KindIgnore || decision.Reason != "plugin_disabled_in_group" {
		t.Fatalf("private command = %#v", decision)
	}
}

func TestLocalAdminRunsOwnerCommand(t *testing.T) {
	engine := Engine{
		Plugins: []domain.PluginSpec{{
			ID: "archive", Name: "史官",
			Commands: []domain.CommandSpec{{Root: "sg", Scope: pluginabi.ScopeOwner}},
		}},
	}
	decision := engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "/sg list"})
	if decision.Kind != KindCommand || decision.Reason != "owner_required" {
		t.Fatalf("non-admin decision = %#v", decision)
	}
	decision = engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "/sg list", LocalAdmin: true})
	if decision.Kind != KindCommand || decision.Reason == "owner_required" || !decision.Owner {
		t.Fatalf("local admin decision = %#v", decision)
	}
}

func TestHelpTextForRoomHidesDisabledPlugins(t *testing.T) {
	plugins := []domain.PluginSpec{
		{ID: "echo", Name: "回显", Commands: []domain.CommandSpec{{Root: "echo"}}},
		{ID: "archive", Name: "史官", Commands: []domain.CommandSpec{{Root: "sg"}}},
	}
	policies := map[string]domain.PluginGroupPolicy{
		"archive": {PluginID: "archive", Enabled: false, Mention: domain.MentionInherit},
	}
	text := HelpTextForRoom(plugins, policies, "room@chatroom")
	if !strings.Contains(text, "/echo") || strings.Contains(text, "/sg") {
		t.Fatalf("room help = %q", text)
	}
	if text := HelpTextForRoom(plugins, policies, ""); !strings.Contains(text, "/sg") {
		t.Fatalf("private help must list every plugin: %q", text)
	}
}

func TestResolveReportsWakeName(t *testing.T) {
	engine := keywordEngine("", true)
	engine.WakeNames = []string{"老鱼"}
	decision := engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "老鱼你在吗"})
	if decision.Kind != KindAI || decision.WakeName != "老鱼" {
		t.Fatalf("decision = %#v", decision)
	}
	mentioned := engine.Resolve(Input{ChatType: domain.ChatGroup, Body: "在吗", Mentioned: true})
	if mentioned.Kind != KindAI || mentioned.WakeName != "" {
		t.Fatalf("a platform mention must not report a spoken name: %#v", mentioned)
	}
}

func TestWakeRulesUsePlatformMentionAndSentenceStart(t *testing.T) {
	engine := Engine{
		BotNames:  []string{"机器人", "wxid_bot"},
		WakeNames: []string{"机器人", "小助手", "helper"},
	}
	cases := []struct {
		name      string
		input     Input
		wantKind  Kind
		wantAITrg bool
	}{
		{"platform mention wakes", Input{ChatType: domain.ChatGroup, Body: "在吗", Mentioned: true}, KindAI, true},
		{"quote wakes", Input{ChatType: domain.ChatGroup, Body: "在吗", QuotedBot: true}, KindAI, true},
		{"forgeable text at does not wake", Input{ChatType: domain.ChatGroup, Body: "@机器人 在吗"}, KindIgnore, false},
		{"wake name at sentence start wakes", Input{ChatType: domain.ChatGroup, Body: "小助手在吗"}, KindAI, true},
		{"wake name mid sentence does not wake", Input{ChatType: domain.ChatGroup, Body: "我今天问小助手一个问题"}, KindIgnore, false},
		{"wake name after platform mention wakes", Input{ChatType: domain.ChatGroup, Body: "@机器人 小助手在吗", Mentioned: true}, KindAI, true},
		{"bot name at sentence start wakes", Input{ChatType: domain.ChatGroup, Body: "机器人你好"}, KindAI, true},
		{"latin name needs a boundary", Input{ChatType: domain.ChatGroup, Body: "helperbot is here"}, KindIgnore, false},
		{"latin name followed by space wakes", Input{ChatType: domain.ChatGroup, Body: "helper please"}, KindAI, true},
		{"account wxid is not a spoken wake name", Input{ChatType: domain.ChatGroup, Body: "wxid_bot hello"}, KindIgnore, false},
	}
	for _, testCase := range cases {
		decision := engine.Resolve(testCase.input)
		if decision.Kind != testCase.wantKind || decision.AITrigger != testCase.wantAITrg {
			t.Fatalf("%s: got kind=%s trigger=%v reason=%s", testCase.name, decision.Kind, decision.AITrigger, decision.Reason)
		}
	}
}
