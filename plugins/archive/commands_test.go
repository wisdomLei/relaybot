package main

import (
	"testing"

	"github.com/golemwx/sdk/command"
)

func TestCommandSchemaIsOwnerOnly(t *testing.T) {
	set, err := command.NewSet(New().Commands())
	if err != nil {
		t.Fatalf("new command set: %v", err)
	}
	schema := set.Schema()
	var root *command.Node
	for index := range schema.Roots {
		if schema.Roots[index].Name == "sg" {
			root = &schema.Roots[index]
			break
		}
	}
	if root == nil {
		t.Fatalf("sg root missing: %+v", schema.Roots)
	}
	if root.Scope != command.ScopeOwner {
		t.Fatalf("sg scope = %v, want owner", root.Scope)
	}
	names := make(map[string]bool)
	for _, child := range root.Children {
		names[child.Name] = true
		if child.Scope != command.ScopeOwner {
			t.Fatalf("%s scope = %v, want owner", child.Name, child.Scope)
		}
	}
	for _, want := range []string{"add", "list", "y", "n"} {
		if !names[want] {
			t.Fatalf("missing subcommand %q: %+v", want, root.Children)
		}
	}
}

func TestCommandParsing(t *testing.T) {
	set, err := command.NewSet(New().Commands())
	if err != nil {
		t.Fatalf("new command set: %v", err)
	}
	if _, err := set.Parse([]string{"sg", "y"}, false); err == nil {
		t.Fatal("non-owner should not parse an owner command")
	}
	for _, tokens := range [][]string{
		{"sg", "y"},
		{"sg", "y", "-a"},
		{"sg", "y", "240101120000abcd"},
		{"sg", "n", "风景"},
		{"sg", "list"},
		{"sg", "list", "-a"},
		{"sg", "add", "风景", "夏天"},
	} {
		call, err := set.Parse(tokens, true)
		if err != nil {
			t.Fatalf("parse %v: %v", tokens, err)
		}
		if !call.RequiresOwner() {
			t.Fatalf("%v should require owner", tokens)
		}
	}
}
