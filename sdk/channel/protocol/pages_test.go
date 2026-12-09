package protocol

import (
	"encoding/json"
	"strings"
	"testing"
)

func pluginWithPages(pages ...PageDescriptor) Manifest {
	return Manifest{
		Protocol: Version,
		Kind:     KindPlugin,
		ID:       "board",
		Version:  "1.0.0",
		Pages:    pages,
	}
}

func TestManifestAcceptsPluginPages(t *testing.T) {
	manifest := pluginWithPages(
		PageDescriptor{ID: "board", Title: "归档看板", Icon: "archive",
			URL: "http://127.0.0.1:18601/board?x=1#top"},
		PageDescriptor{ID: "later", Title: "稍后提供"},
	)
	if err := manifest.Validate(); err != nil {
		t.Fatalf("valid pages rejected: %v", err)
	}
	var encoded map[string]any
	raw, err := json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &encoded); err != nil {
		t.Fatal(err)
	}
	if _, ok := encoded["pages"]; !ok {
		t.Fatalf("manifest json has no pages: %s", raw)
	}
}

func TestAdapterManifestRejectsPages(t *testing.T) {
	manifest := Manifest{
		Protocol: Version, Kind: KindAdapter, ID: "wechat", Version: "1.0.0",
		Channels:     []ChannelDescriptor{{ID: "wechat:default"}},
		Capabilities: fullCapabilities(),
		Pages:        []PageDescriptor{{ID: "board", Title: "看板"}},
	}
	if err := manifest.Validate(); err == nil || !strings.Contains(err.Error(), "adapter") {
		t.Fatalf("adapter pages error = %v", err)
	}
}

func TestValidatePagesRejections(t *testing.T) {
	longURL := "http://127.0.0.1:1/" + strings.Repeat("a", MaxPageURLLength)
	cases := []struct {
		name  string
		pages []PageDescriptor
		want  string
	}{
		{"too many", ninePages(), "at most 8 pages"},
		{"bad id", []PageDescriptor{{ID: "Board", Title: "x"}}, "id must match"},
		{"duplicate", []PageDescriptor{{ID: "a", Title: "x"}, {ID: "a", Title: "y"}}, "duplicate"},
		{"empty title", []PageDescriptor{{ID: "a"}}, "title must"},
		{"long title", []PageDescriptor{{ID: "a", Title: strings.Repeat("字", 41)}}, "title must"},
		{"long icon", []PageDescriptor{{ID: "a", Title: "x", Icon: strings.Repeat("i", 33)}}, "icon must"},
		{"remote host", []PageDescriptor{{ID: "a", Title: "x", URL: "http://example.com/"}}, "not loopback"},
		{"suffix host", []PageDescriptor{{ID: "a", Title: "x", URL: "http://127.0.0.1.evil.com/"}}, "not loopback"},
		{"lan host", []PageDescriptor{{ID: "a", Title: "x", URL: "http://192.168.1.2:8080/"}}, "not loopback"},
		{"userinfo", []PageDescriptor{{ID: "a", Title: "x", URL: "http://user:pass@127.0.0.1/"}}, "credentials"},
		{"scheme", []PageDescriptor{{ID: "a", Title: "x", URL: "ftp://127.0.0.1/"}}, "http or https"},
		{"port", []PageDescriptor{{ID: "a", Title: "x", URL: "http://127.0.0.1:70000/"}}, "invalid"},
		{"control", []PageDescriptor{{ID: "a", Title: "x", URL: "http://127.0.0.1/\x01"}}, "control"},
		{"too long", []PageDescriptor{{ID: "a", Title: "x", URL: longURL}}, "longer than"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidatePages(tc.pages)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
		})
	}
}

func ninePages() []PageDescriptor {
	pages := make([]PageDescriptor, 9)
	for index := range pages {
		pages[index] = PageDescriptor{ID: "p" + string(rune('0'+index)), Title: "t"}
	}
	return pages
}

func TestPageURLTargetsHost(t *testing.T) {
	self := []string{"127.0.0.1:8090", "http://panel.example:8091"}
	cases := []struct {
		raw  string
		want bool
	}{
		{"http://127.0.0.1:8090/plugins", true},
		{"http://localhost:8090/", true},
		{"http://[::1]:8090/", true},
		{"https://127.0.0.1:8090/", true},
		{"http://127.0.0.1:8090.evil.com/", false},
		{"http://127.0.0.1:8091/", false},
		{"http://panel.example:8091/", true},
		{"http://127.0.0.1:18601/board", false},
	}
	for _, tc := range cases {
		if got := PageURLTargetsHost(tc.raw, self); got != tc.want {
			t.Errorf("PageURLTargetsHost(%q) = %v, want %v", tc.raw, got, tc.want)
		}
	}
}

func TestValidatePageFieldsRejectsUnknownMembers(t *testing.T) {
	if err := ValidatePageFields(json.RawMessage(`[{"id":"a","title":"x"}]`)); err != nil {
		t.Fatalf("known fields rejected: %v", err)
	}
	err := ValidatePageFields(json.RawMessage(`[{"id":"a","title":"x","colour":"red"}]`))
	if err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("unknown field error = %v", err)
	}
}

func TestValidatePagesDetailedNamesEveryBadIndex(t *testing.T) {
	rejected := ValidatePagesDetailed([]PageDescriptor{
		{ID: "ok", Title: "x"},
		{ID: "BAD", Title: "x"},
		{ID: "dup", Title: "x"},
		{ID: "dup", Title: "x"},
	})
	if len(rejected) != 2 {
		t.Fatalf("rejected = %+v", rejected)
	}
	if rejected[0].Index != 1 || rejected[1].Index != 3 {
		t.Fatalf("indices = %+v", rejected)
	}
}

func TestRegisterResponseFeatures(t *testing.T) {
	raw, err := json.Marshal(RegisterResponse{Protocol: Version, Features: []string{FeaturePagesV1}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"features":["pages.v1"]`) {
		t.Fatalf("features json = %s", raw)
	}
	var empty RegisterResponse
	raw, _ = json.Marshal(empty)
	if strings.Contains(string(raw), "features") {
		t.Fatalf("empty features should be omitted: %s", raw)
	}
}
