package perm

import (
	"context"
	"path/filepath"
	"testing"

	"relaybot/internal/domain"
	"relaybot/internal/store"
)

func TestCanCapabilityMatrix(t *testing.T) {
	owner := Identity{Owner: true}
	admin := Identity{Admin: true}
	groupAdmin := Identity{Groups: map[string]bool{"g@chatroom": true}}
	pluginAdmin := Identity{Plugins: map[string]map[string]bool{"g@chatroom": {"archive": true}}}
	plain := Identity{}

	cases := []struct {
		name     string
		identity Identity
		action   Action
		scope    Scope
		want     bool
	}{
		{"owner toggles globally", owner, ActionPluginToggle, Scope{}, true},
		{"admin cannot toggle globally", admin, ActionPluginToggle, Scope{}, false},
		{"group admin cannot toggle globally", groupAdmin, ActionPluginToggle, Scope{}, false},
		{"owner manages admins", owner, ActionAdminManage, Scope{}, true},
		{"admin cannot create admins", admin, ActionAdminManage, Scope{}, false},
		{"admin sets system default", admin, ActionSystemPolicy, Scope{PluginID: "archive"}, true},
		{"group admin cannot set system default", groupAdmin, ActionSystemPolicy, Scope{PluginID: "archive"}, false},
		{"admin manages any group and plugin", admin, ActionGroupPolicy, Scope{GroupID: "other@chatroom", PluginID: "echo"}, true},
		{"group admin manages own group any plugin", groupAdmin, ActionGroupPolicy, Scope{GroupID: "g@chatroom", PluginID: "echo"}, true},
		{"group admin cannot cross group", groupAdmin, ActionGroupPolicy, Scope{GroupID: "other@chatroom", PluginID: "echo"}, false},
		{"plugin admin manages own plugin", pluginAdmin, ActionGroupPolicy, Scope{GroupID: "g@chatroom", PluginID: "archive"}, true},
		{"plugin admin cannot manage other plugin", pluginAdmin, ActionGroupPolicy, Scope{GroupID: "g@chatroom", PluginID: "echo"}, false},
		{"plugin admin cannot cross group", pluginAdmin, ActionGroupPolicy, Scope{GroupID: "other@chatroom", PluginID: "archive"}, false},
		{"group admin cannot create group admins", groupAdmin, ActionGroupAdmin, Scope{GroupID: "g@chatroom"}, false},
		{"admin creates group admins", admin, ActionGroupAdmin, Scope{GroupID: "g@chatroom"}, true},
		{"group admin creates plugin admins in own group", groupAdmin, ActionPluginAdmin, Scope{GroupID: "g@chatroom"}, true},
		{"group admin cannot create plugin admins elsewhere", groupAdmin, ActionPluginAdmin, Scope{GroupID: "other@chatroom"}, false},
		{"plugin admin cannot create plugin admins", pluginAdmin, ActionPluginAdmin, Scope{GroupID: "g@chatroom"}, false},
		{"admin creates plugin admins anywhere", admin, ActionPluginAdmin, Scope{GroupID: "other@chatroom"}, true},
		{"plain member can do nothing", plain, ActionGroupPolicy, Scope{GroupID: "g@chatroom", PluginID: "echo"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := Can(tc.identity, tc.action, tc.scope); got != tc.want {
				t.Fatalf("Can(%s) = %v, want %v", tc.name, got, tc.want)
			}
		})
	}
}

func TestParseIDs(t *testing.T) {
	set := ParseIDs("wxid_a, wxid_b，wxid_c; wxid_d\nwxid_e")
	for _, id := range []string{"wxid_a", "wxid_b", "wxid_c", "wxid_d", "wxid_e"} {
		if !set[id] {
			t.Fatalf("missing %q in %#v", id, set)
		}
	}
	if got := JoinIDs(ParseIDs("b,a")); got != "a,b" {
		t.Fatalf("JoinIDs = %q", got)
	}
}

func TestResolverScopesRolesToConversation(t *testing.T) {
	st, err := store.Open(filepath.Join(t.TempDir(), "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	if err := st.UpsertPlugin(ctx, domain.Plugin{ID: "archive", Name: "史官", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRole(ctx, "g1@chatroom", "wxid_u", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRole(ctx, "g2@chatroom", "wxid_u", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPluginAdmin(ctx, "archive", "g1@chatroom", "wxid_v"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "owner_ids", "wxid_o"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetSetting(ctx, "admin_ids", "wxid_a"); err != nil {
		t.Fatal(err)
	}
	resolver := NewResolver(st)

	inside, err := resolver.Resolve(ctx, "wxid_u", "g1@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if !inside.GroupAdmin("g1@chatroom") || inside.GroupAdmin("g2@chatroom") {
		t.Fatalf("group roles must stay inside the conversation: %#v", inside)
	}

	private, err := resolver.Resolve(ctx, "wxid_u", "")
	if err != nil {
		t.Fatal(err)
	}
	if !private.GroupAdmin("g1@chatroom") || !private.GroupAdmin("g2@chatroom") {
		t.Fatalf("private chat should expose every administered group: %#v", private)
	}

	pluginPrivate, err := resolver.Resolve(ctx, "wxid_v", "")
	if err != nil {
		t.Fatal(err)
	}
	if !pluginPrivate.PluginAdmin("g1@chatroom", "archive") {
		t.Fatalf("private plugin admin grant missing: %#v", pluginPrivate)
	}
	if pluginPrivate.PluginAdmin("g2@chatroom", "archive") {
		t.Fatalf("plugin grant leaked to another group: %#v", pluginPrivate)
	}

	owner, err := resolver.Resolve(ctx, "wxid_o", "")
	if err != nil {
		t.Fatal(err)
	}
	if !owner.Owner || owner.Admin {
		t.Fatalf("owner identity = %#v", owner)
	}
	admin, err := resolver.Resolve(ctx, "wxid_a", "g1@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if !admin.Admin || admin.Owner {
		t.Fatalf("admin identity = %#v", admin)
	}
}
