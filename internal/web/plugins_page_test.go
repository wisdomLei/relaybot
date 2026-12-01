package web

import (
	"bytes"
	"strings"
	"testing"

	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
)

func TestCommandCapsulesHaveNoHoverInteraction(t *testing.T) {
	pages, err := parseTemplates()
	if err != nil {
		t.Fatal(err)
	}
	var rendered bytes.Buffer
	if err := pages.ExecuteTemplate(&rendered, "head", pageData{Title: "插件", Version: "1.0.0"}); err != nil {
		t.Fatal(err)
	}
	html := rendered.String()
	// These are labels, not buttons: hovering may show help, but it must not
	// restyle the pill. The help card uses ::after so the keyword # and any
	// command glyph pseudo-element can never be overwritten.
	for _, selector := range []string{".cmd:hover", ".kw:hover", ".cmd[data-tip]:hover::before", ".kw[data-tip]:hover::before"} {
		if strings.Contains(html, selector) {
			t.Fatalf("capsule must not have a layout hover rule: %s", selector)
		}
	}
	if !strings.Contains(html, ".cmd[data-tip]:hover::after") || !strings.Contains(html, ".kw[data-tip]:hover::after") {
		t.Fatal("command usage tooltip is missing")
	}
	if !strings.Contains(html, `.kw::before { content: "#"`) {
		t.Fatal("keyword # prefix is missing")
	}
}

func TestCommandUsageTipIncludesArgumentsAndHelp(t *testing.T) {
	views := commandViews([]domain.CommandSpec{{
		Root: "sg", Scope: pluginabi.ScopeOwner,
		Path: []domain.CommandStep{{Name: "sg", Scope: pluginabi.ScopeOwner}, {Name: "add", Scope: pluginabi.ScopeOwner}},
		SchemaJSON: `{
			"Name": "add", "Help": "引用图片并携带标签，直接入库",
			"Arguments": [
				{"Name": "tags", "Positional": true, "Type": "string", "Required": true, "Repeated": true}
			]
		}`,
	}})
	if len(views) != 1 {
		t.Fatalf("views = %+v", views)
	}
	tip := strings.Join(views[0].TipLines, "\n")
	for _, want := range []string{"用法：/sg add <tags...>", "说明：引用图片并携带标签，直接入库", "权限：仅管理员"} {
		if !strings.Contains(tip, want) {
			t.Fatalf("tip is missing %q:\n%s", want, tip)
		}
	}
}

func TestCommandUsageTipShowsFlags(t *testing.T) {
	views := commandViews([]domain.CommandSpec{{
		Root: "sg", Path: []domain.CommandStep{{Name: "sg"}, {Name: "list"}},
		SchemaJSON: `{
			"Name": "list", "Help": "查看待审批记录",
			"Arguments": [
				{"Name": "all", "Short": "a", "Type": "bool"},
				{"Name": "target", "Positional": true, "Type": "string"}
			]
		}`,
	}})
	tip := strings.Join(views[0].TipLines, "\n")
	if !strings.Contains(tip, "用法：/sg list [-a/--all] [target]") {
		t.Fatalf("flag usage = %s", tip)
	}
	if strings.Contains(tip, "权限：仅管理员") {
		t.Fatalf("user command claimed admin scope: %s", tip)
	}
}

func TestManifestCommandViewsFallsBackToToolGroups(t *testing.T) {
	views := manifestCommandViews(`{
		"tool_groups": [
			{"id": "archive", "commands": [["sg", "add"], ["sg", "list"]]},
			{"id": "more", "commands": [["sg", "add"], ["sg", "y"]]}
		]
	}`)
	if len(views) != 3 {
		t.Fatalf("views = %+v", views)
	}
	if views[0].Display != "/sg add" || views[0].Root != "/sg" || views[0].Tail != "add" {
		t.Fatalf("first view = %+v", views[0])
	}
	if !views[0].Estimated || views[0].Owner {
		t.Fatalf("fallback command flags = %+v", views[0])
	}
	if views[2].Display != "/sg y" {
		t.Fatalf("deduplication or order changed: %+v", views)
	}
}

func TestManifestCommandViewsIgnoresInvalidManifest(t *testing.T) {
	if views := manifestCommandViews(`not json`); views != nil {
		t.Fatalf("views = %+v", views)
	}
	if views := manifestCommandViews(`{"tool_groups":[{"commands":[[]]}]}`); len(views) != 0 {
		t.Fatalf("empty paths produced views: %+v", views)
	}
}
