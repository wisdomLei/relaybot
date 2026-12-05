package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

func TestWriteLimitsJSON(t *testing.T) {
	var out bytes.Buffer
	if err := writeLimits(&out, []string{"--json"}); err != nil {
		t.Fatalf("write limits: %v", err)
	}
	var document struct {
		HostCommit string `json:"hostCommit"`
		Entries    []struct {
			ID        string `json:"id"`
			Value     int    `json:"value"`
			Unit      string `json:"unit"`
			Origin    string `json:"origin"`
			Stability string `json:"stability"`
			Source    string `json:"source"`
			AppliesTo string `json:"appliesTo"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(out.Bytes(), &document); err != nil {
		t.Fatalf("decode output: %v\n%s", err, out.String())
	}
	if len(document.Entries) != 23 {
		t.Fatalf("entries = %d, want 23", len(document.Entries))
	}
	if document.Entries[0].ID != "package.maxBytes" || document.Entries[0].Value != 256<<20 {
		t.Fatalf("first entry = %+v", document.Entries[0])
	}
	for _, entry := range document.Entries {
		if entry.ID == "" || entry.Unit == "" || entry.Origin != "host" {
			t.Fatalf("incomplete entry %+v", entry)
		}
	}
	// hostCommit is empty in some build environments (no VCS stamp); the key
	// must still be present so the SDK diff sees a stable shape.
	if !strings.Contains(out.String(), `"hostCommit"`) {
		t.Fatalf("output has no hostCommit key: %s", out.String())
	}
}

func TestWriteLimitsTable(t *testing.T) {
	var out bytes.Buffer
	if err := writeLimits(&out, nil); err != nil {
		t.Fatalf("write limits: %v", err)
	}
	text := out.String()
	if !strings.Contains(text, "package.maxBytes") || !strings.Contains(text, "settings.maxArrayItems") {
		t.Fatalf("table output missing entries:\n%s", text)
	}
	if strings.Contains(text, `"entries"`) {
		t.Fatal("table output should not be JSON")
	}
}

func TestWriteLimitsRejectsArguments(t *testing.T) {
	var out bytes.Buffer
	if err := writeLimits(&out, []string{"extra"}); err == nil {
		t.Fatal("unexpected arguments should fail")
	}
}
