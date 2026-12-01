package store

import (
	"context"
	"testing"

	"relaybot/internal/domain"
)

func TestPluginGroupPolicyMergesGroupOverDefault(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	if err := store.UpsertPlugin(ctx, domain.Plugin{ID: "echo", Name: "回显", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPluginPolicy(ctx, "echo", "", false, domain.MentionRequire); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPluginPolicy(ctx, "echo", "one@chatroom", true, domain.MentionNever); err != nil {
		t.Fatal(err)
	}

	effective, err := store.EffectivePluginPolicies(ctx, "one@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	policy := effective["echo"]
	if !policy.Enabled || policy.Mention != domain.MentionNever || policy.GroupID != "one@chatroom" {
		t.Fatalf("group row must replace the default row: %+v", policy)
	}

	effective, err = store.EffectivePluginPolicies(ctx, "two@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	policy = effective["echo"]
	if policy.Enabled || policy.Mention != domain.MentionRequire || policy.GroupID != "" {
		t.Fatalf("unconfigured group must use the default row: %+v", policy)
	}

	rows, err := store.ListPluginPolicies(ctx, "echo")
	if err != nil || len(rows) != 2 {
		t.Fatalf("list policies = %+v, %v", rows, err)
	}
	if rows[0].GroupID != "" {
		t.Fatalf("default row must be listed first: %+v", rows)
	}

	if err := store.DeletePluginPolicy(ctx, "echo", "one@chatroom"); err != nil {
		t.Fatal(err)
	}
	effective, _ = store.EffectivePluginPolicies(ctx, "one@chatroom")
	if policy := effective["echo"]; policy.Enabled || policy.GroupID != "" {
		t.Fatalf("deleted group row must fall back to default: %+v", policy)
	}
}

func TestPluginPolicyUnknownMentionNormalisesToInherit(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	if err := store.UpsertPlugin(ctx, domain.Plugin{ID: "echo", Name: "回显", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPluginPolicy(ctx, "echo", "room@chatroom", true, "sometimes"); err != nil {
		t.Fatal(err)
	}
	effective, err := store.EffectivePluginPolicies(ctx, "room@chatroom")
	if err != nil {
		t.Fatal(err)
	}
	if effective["echo"].Mention != domain.MentionInherit {
		t.Fatalf("mention = %q", effective["echo"].Mention)
	}
}

func TestDeleteRole(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	if err := store.SetRole(ctx, "room@chatroom", "wxid_a", "admin"); err != nil {
		t.Fatal(err)
	}
	roles, err := store.Roles(ctx, "room@chatroom", "wxid_a")
	if err != nil || len(roles) != 1 || roles[0] != "admin" {
		t.Fatalf("roles = %+v, %v", roles, err)
	}
	if err := store.DeleteRole(ctx, "room@chatroom", "wxid_a", "admin"); err != nil {
		t.Fatal(err)
	}
	roles, _ = store.Roles(ctx, "room@chatroom", "wxid_a")
	if len(roles) != 0 {
		t.Fatalf("roles after delete = %+v", roles)
	}
}

func TestACLRuleAddAndDelete(t *testing.T) {
	ctx := context.Background()
	store := testStore(t)
	if err := store.UpsertPlugin(ctx, domain.Plugin{ID: "echo", Name: "回显", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	id, err := store.AddACLRule(ctx, domain.ACLRule{
		PluginID: "echo", Effect: "deny", Scope: "member",
		GroupID: "room@chatroom", Subject: "wxid_a",
	})
	if err != nil || id <= 0 {
		t.Fatalf("add rule = %d, %v", id, err)
	}
	rules, _ := store.ACLRules(ctx, "echo")
	if len(rules) != 1 || rules[0].Subject != "wxid_a" {
		t.Fatalf("rules = %+v", rules)
	}
	// An ID belonging to another plugin must not be removable.
	if err := store.DeleteACLRule(ctx, "other", id); err != nil {
		t.Fatal(err)
	}
	if rules, _ = store.ACLRules(ctx, "echo"); len(rules) != 1 {
		t.Fatalf("rule was deleted through another plugin: %+v", rules)
	}
	if err := store.DeleteACLRule(ctx, "echo", id); err != nil {
		t.Fatal(err)
	}
	if rules, _ = store.ACLRules(ctx, "echo"); len(rules) != 0 {
		t.Fatalf("rule was not deleted: %+v", rules)
	}
}
