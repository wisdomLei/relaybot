package hostlimits

import "testing"

// expected is the v1 contract table published to the plugin SDK. The exported
// entries must match it exactly: adding, removing or changing a limit is a
// contract change and must update both places in the same change order.
var expected = map[string]int{
	"package.maxBytes":                    256 << 20,
	"package.maxFileBytes":                64 << 20,
	"package.maxTotalBytes":               512 << 20,
	"package.maxEntries":                  4096,
	"package.maxPluginJsonBytes":          256 << 10,
	"invocation.timeoutMs.default":        10000,
	"invocation.timeoutMs.min":            100,
	"invocation.timeoutMs.max":            30000,
	"invocation.maxResponseBytes.default": 1 << 20,
	"invocation.maxResponseBytes.max":     8 << 20,
	"invocation.queueDepth.default":       16,
	"invocation.queueDepth.max":           64,
	"storage.quotaBytes":                  256 << 10,
	"storage.keyMaxBytes":                 128,
	"http.timeoutMs.default":              10000,
	"http.timeoutMs.min":                  100,
	"http.timeoutMs.max":                  60000,
	"http.maxRedirects":                   5,
	"http.headerValueMaxBytes":            8192,
	"host.deliveryTtlMs":                  120000,
	"settings.maxBytes":                   256 << 10,
	"settings.maxDepth":                   8,
	"settings.maxArrayItems":              100,
}

func TestEntriesMatchContractTable(t *testing.T) {
	entries := Entries()
	if len(entries) != len(expected) {
		t.Fatalf("entries = %d, contract table = %d", len(entries), len(expected))
	}
	seen := make(map[string]bool, len(entries))
	for _, entry := range entries {
		if seen[entry.ID] {
			t.Fatalf("duplicate entry id %q", entry.ID)
		}
		seen[entry.ID] = true
		want, ok := expected[entry.ID]
		if !ok {
			t.Fatalf("entry %q is not in the contract table", entry.ID)
		}
		if entry.Value != want {
			t.Fatalf("entry %q = %d, contract table says %d", entry.ID, entry.Value, want)
		}
		if entry.Origin != "host" {
			t.Fatalf("entry %q origin = %q, want host", entry.ID, entry.Origin)
		}
		if entry.Unit == "" || entry.Source == "" || entry.AppliesTo == "" {
			t.Fatalf("entry %q has an empty unit, source or appliesTo", entry.ID)
		}
	}
	for id := range expected {
		if !seen[id] {
			t.Fatalf("contract table entry %q is not exported", id)
		}
	}
}

func TestEntriesAreACopy(t *testing.T) {
	entries := Entries()
	entries[0].Value = -1
	if Entries()[0].Value == -1 {
		t.Fatal("Entries returned a shared slice")
	}
}
