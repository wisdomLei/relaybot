package engine

import (
	"testing"

	"relaybot/internal/domain"
)

func TestMergePluginSpecsOverridesAndAppends(t *testing.T) {
	base := []domain.PluginSpec{
		{
			ID: "echo", Name: "Echo (server)", SortOrder: 10, AIReady: true,
			Keywords:     []domain.KeywordSpec{{Keyword: "old"}},
			Capabilities: map[string]bool{domain.CapabilityKeyword: true},
		},
		{ID: "other", Name: "Other", SortOrder: 20},
	}
	remote := []domain.PluginSpec{
		{
			ID: "echo", Name: "Echo (dev)", AIReady: true,
			Keywords:     []domain.KeywordSpec{{Keyword: "echo"}},
			Commands:     []domain.CommandSpec{{Root: "echo"}},
			Capabilities: map[string]bool{domain.CapabilityKeyword: true},
		},
		{
			ID: "app", Name: "App", SortOrder: 0,
			Capabilities: map[string]bool{domain.CapabilityKeyword: true},
		},
	}

	merged := mergePluginSpecs(base, remote)
	if len(merged) != 3 {
		t.Fatalf("merged length = %d, want 3", len(merged))
	}
	if merged[0].ID != "echo" {
		t.Fatalf("first id = %q", merged[0].ID)
	}
	if merged[0].Name != "Echo (dev)" {
		t.Fatalf("remote did not override name: %+v", merged[0])
	}
	if merged[0].SortOrder != 10 {
		t.Fatalf("sort order = %d, want the local 10", merged[0].SortOrder)
	}
	if merged[0].AIReady {
		t.Fatal("remote plugins must never be AIReady")
	}
	if len(merged[0].Commands) != 1 || merged[0].Commands[0].Root != "echo" {
		t.Fatalf("commands were not merged: %+v", merged[0].Commands)
	}
	if len(merged[0].Keywords) != 1 || merged[0].Keywords[0].Keyword != "echo" {
		t.Fatalf("keywords were not merged: %+v", merged[0].Keywords)
	}
	if merged[1].ID != "other" || merged[1].SortOrder != 20 {
		t.Fatalf("local plugin changed: %+v", merged[1])
	}
	if merged[2].ID != "app" || merged[2].SortOrder != 1001 {
		t.Fatalf("appended plugin mismatch: %+v", merged[2])
	}

	// The inputs must stay untouched so a later DB-backed refresh is clean.
	if base[0].Name != "Echo (server)" || len(base[0].Keywords) != 1 || base[0].Keywords[0].Keyword != "old" {
		t.Fatalf("base slice was mutated: %+v", base[0])
	}
	if len(base) != 2 || len(remote) != 2 {
		t.Fatal("input lengths changed")
	}
}

func TestMergePluginSpecsWithoutRemote(t *testing.T) {
	base := []domain.PluginSpec{{ID: "echo", SortOrder: 1}}
	merged := mergePluginSpecs(base, nil)
	if len(merged) != 1 || merged[0].ID != "echo" {
		t.Fatalf("unexpected merge result: %+v", merged)
	}
}
