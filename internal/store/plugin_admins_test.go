package store

import (
	"context"
	"path/filepath"
	"testing"

	"relaybot/internal/domain"
)

func TestPluginAdminsLifecycle(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	if err := st.UpsertPlugin(ctx, domain.Plugin{ID: "archive", Name: "史官", Version: "1"}); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPluginAdmin(ctx, "archive", "g1@chatroom", "wxid_a"); err != nil {
		t.Fatal(err)
	}
	// Duplicate grants collapse instead of failing.
	if err := st.SetPluginAdmin(ctx, "archive", "g1@chatroom", "wxid_a"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetPluginAdmin(ctx, "archive", "g2@chatroom", "wxid_b"); err != nil {
		t.Fatal(err)
	}
	grants, err := st.ListPluginAdmins(ctx, "archive", "")
	if err != nil || len(grants) != 2 {
		t.Fatalf("grants = %+v err=%v", grants, err)
	}
	one, err := st.ListPluginAdmins(ctx, "archive", "g1@chatroom")
	if err != nil || len(one) != 1 || one[0].Username != "wxid_a" {
		t.Fatalf("group grants = %+v err=%v", one, err)
	}
	byUser, err := st.PluginAdminGroups(ctx, "wxid_a")
	if err != nil || len(byUser) != 1 || byUser[0].GroupID != "g1@chatroom" {
		t.Fatalf("by user = %+v err=%v", byUser, err)
	}
	if err := st.DeletePluginAdmin(ctx, "archive", "g1@chatroom", "wxid_a"); err != nil {
		t.Fatal(err)
	}
	if grants, _ := st.ListPluginAdmins(ctx, "archive", "g1@chatroom"); len(grants) != 0 {
		t.Fatalf("grant was not deleted: %+v", grants)
	}
	// Deleting the plugin cascades to its grants.
	if err := st.DeletePlugin(ctx, "archive"); err != nil {
		t.Fatal(err)
	}
	if grants, _ := st.ListPluginAdmins(ctx, "archive", ""); len(grants) != 0 {
		t.Fatalf("grants survived plugin deletion: %+v", grants)
	}
}

func TestGroupAdminGroupsAndContactSearch(t *testing.T) {
	st, err := Open(filepath.Join(t.TempDir(), "relaybot.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = st.Close() }()
	ctx := context.Background()
	if err := st.SetRole(ctx, "g1@chatroom", "wxid_u", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRole(ctx, "g2@chatroom", "wxid_u", "admin"); err != nil {
		t.Fatal(err)
	}
	if err := st.SetRole(ctx, "g1@chatroom", "wxid_other", "admin"); err != nil {
		t.Fatal(err)
	}
	groups, err := st.GroupAdminGroups(ctx, "wxid_u")
	if err != nil || len(groups) != 2 {
		t.Fatalf("groups = %#v err=%v", groups, err)
	}
	if err := st.UpsertContactProfile(ctx, "wxid_x", "小王", "王哥", "contact"); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"小王", "王哥"} {
		matches, err := st.FindContactsByName(ctx, query)
		if err != nil || len(matches) != 1 || matches[0] != "wxid_x" {
			t.Fatalf("FindContactsByName(%q) = %#v err=%v", query, matches, err)
		}
	}
}
