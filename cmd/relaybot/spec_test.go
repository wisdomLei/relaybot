package main

import (
	"bytes"
	"encoding/json"
	"regexp"
	"strings"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func TestWriteSpecJSON(t *testing.T) {
	var out bytes.Buffer
	if err := writeSpec(&out, []string{"--json"}); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	var document specDocument
	if err := json.Unmarshal(out.Bytes(), &document); err != nil {
		t.Fatalf("decode output: %v\n%s", err, out.String())
	}
	if document.Patterns.PluginID != protocol.PluginIDPattern {
		t.Fatalf("plugin id pattern = %q", document.Patterns.PluginID)
	}
	if document.Patterns.ToolName != protocol.ToolNamePattern {
		t.Fatalf("tool name pattern = %q", document.Patterns.ToolName)
	}
	for name, pattern := range map[string]string{
		"pluginId": document.Patterns.PluginID,
		"toolName": document.Patterns.ToolName,
		"semver":   document.Patterns.Semver,
	} {
		if _, err := regexp.Compile(pattern); err != nil {
			t.Fatalf("%s pattern does not compile: %v", name, err)
		}
	}
	if !regexp.MustCompile(document.Patterns.Semver).MatchString("1.2.3-rc.1+build") {
		t.Fatal("semver pattern rejects a valid version")
	}
	reserved := strings.Join(document.Trigger.Reserved, ",")
	if !strings.Contains(reserved, "bot") || !strings.Contains(reserved, "/bot") {
		t.Fatalf("reserved triggers = %v", document.Trigger.Reserved)
	}
	if document.Trigger.Rule == "" || document.Trigger.Match == "" {
		t.Fatal("trigger rule or match description is empty")
	}
}

func TestWriteSpecTable(t *testing.T) {
	var out bytes.Buffer
	if err := writeSpec(&out, nil); err != nil {
		t.Fatalf("write spec: %v", err)
	}
	text := out.String()
	for _, want := range []string{"plugin id", "tool name", "version", "trigger", "reserved"} {
		if !strings.Contains(text, want) {
			t.Fatalf("table output missing %q:\n%s", want, text)
		}
	}
}
