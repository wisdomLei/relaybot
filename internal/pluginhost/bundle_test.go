package pluginhost

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func stageDir(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "stage")
}

func TestExtractBundleValidRootArchive(t *testing.T) {
	exe := peBytes("root")
	archive := buildZip(t, []zipFileSpec{
		{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe")), method: zip.Deflate},
		{name: "plugin.exe", data: exe, method: zip.Deflate},
		{name: "assets/note.txt", data: []byte("hello"), method: zip.Deflate},
	})
	dst := stageDir(t)
	result, err := extractBundle(dst, archive, "demo")
	if err != nil {
		t.Fatalf("extractBundle() error = %v", err)
	}
	if result.manifest.ID != "demo" || result.manifest.Version != "1.0.0" {
		t.Fatalf("manifest = %#v", result.manifest)
	}
	if result.kind != "zip" {
		t.Fatalf("kind = %q", result.kind)
	}
	if result.sha256 != hashOf(exe) {
		t.Fatalf("sha256 = %s, want %s", result.sha256, hashOf(exe))
	}
	staged, err := os.ReadFile(filepath.Join(dst, "plugin.exe"))
	if err != nil || string(staged) != string(exe) {
		t.Fatalf("staged executable = %q, err = %v", staged, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "assets", "note.txt")); err != nil {
		t.Fatalf("asset missing: %v", err)
	}
	var written map[string]any
	if err := json.Unmarshal(result.manifestJSON, &written); err != nil {
		t.Fatalf("decode rewritten manifest: %v", err)
	}
	if written["sha256"] != hashOf(exe) {
		t.Fatalf("rewritten manifest sha256 = %v", written["sha256"])
	}
}

func TestExtractBundleAcceptsSingleWrapperDirectory(t *testing.T) {
	exe := peBytes("wrapped")
	archive := buildZip(t, []zipFileSpec{
		{name: "demo/", mode: os.ModeDir | 0o755},
		{name: "demo/plugin.json", data: marshalJSON(t, manifestMap("demo", "2.0.0", "bin/plugin.exe")), method: zip.Deflate},
		{name: "demo/bin/plugin.exe", data: exe, method: zip.Deflate},
	})
	result, err := extractBundle(stageDir(t), archive, "demo")
	if err != nil {
		t.Fatalf("extractBundle() error = %v", err)
	}
	if result.executableRel != "bin/plugin.exe" {
		t.Fatalf("executableRel = %q", result.executableRel)
	}
}

func TestExtractBundleRejectsUnsafePaths(t *testing.T) {
	cases := []struct {
		name  string
		entry string
	}{
		{"parent traversal", "../evil.exe"},
		{"nested traversal", "demo/../../evil.exe"},
		{"absolute", "/tmp/evil.exe"},
		{"windows drive", "C:/evil.exe"},
		{"backslash", `demo\evil.exe`},
		{"reserved name", "CON"},
		{"reserved device", "LPT1.txt"},
		{"trailing dot", "evil."},
		{"trailing space", "evil "},
		{"nul byte", "evil\x00.exe"},
		{"control character", "evil\x01.exe"},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			archive := buildZip(t, []zipFileSpec{
				{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
				{name: "plugin.exe", data: peBytes("ok")},
				{name: testCase.entry, data: []byte("bad")},
			})
			_, err := extractBundle(stageDir(t), archive, "demo")
			if err == nil {
				t.Fatalf("entry %q was accepted", testCase.entry)
			}
			if !strings.Contains(err.Error(), "不安全") {
				t.Fatalf("error = %v, want unsafe path", err)
			}
		})
	}
}

func TestExtractBundleRejectsDuplicateEntriesCaseInsensitive(t *testing.T) {
	archive := buildZip(t, []zipFileSpec{
		{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
		{name: "PLUGIN.JSON", data: []byte("{}")},
		{name: "plugin.exe", data: peBytes("ok")},
	})
	if _, err := extractBundle(stageDir(t), archive, ""); err == nil || !strings.Contains(err.Error(), "重复") {
		t.Fatalf("error = %v, want duplicate entry", err)
	}
}

func TestExtractBundleRejectsSymlinkAndEncryptedEntries(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		archive := buildZip(t, []zipFileSpec{
			{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
			{name: "plugin.exe", data: peBytes("ok")},
			{name: "link", data: []byte("plugin.exe"), mode: os.ModeSymlink | 0o777},
		})
		if _, err := extractBundle(stageDir(t), archive, ""); err == nil || !strings.Contains(err.Error(), "符号链接") {
			t.Fatalf("error = %v, want symlink rejection", err)
		}
	})
	t.Run("encrypted", func(t *testing.T) {
		archive := buildZip(t, []zipFileSpec{
			{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
			{name: "plugin.exe", data: peBytes("ok"), flags: 0x1},
		})
		if _, err := extractBundle(stageDir(t), archive, ""); err == nil || !strings.Contains(err.Error(), "加密") {
			t.Fatalf("error = %v, want encrypted rejection", err)
		}
	})
}

func TestExtractBundleRejectsTooManyEntries(t *testing.T) {
	specs := []zipFileSpec{
		{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
		{name: "plugin.exe", data: peBytes("ok")},
	}
	for index := 0; index < maxBundleEntries; index++ {
		specs = append(specs, zipFileSpec{name: fmt.Sprintf("f%04d", index), data: []byte("x")})
	}
	archive := buildZip(t, specs)
	if _, err := extractBundle(stageDir(t), archive, ""); err == nil || !strings.Contains(err.Error(), "条目过多") {
		t.Fatalf("error = %v, want entry limit", err)
	}
}

func TestExtractBundleManifestErrors(t *testing.T) {
	cases := []struct {
		name     string
		specs    []zipFileSpec
		expectID string
		want     string
	}{
		{
			name: "missing root manifest",
			specs: []zipFileSpec{
				{name: "plugin.exe", data: peBytes("ok")},
			},
			want: "根目录缺少 plugin.json",
		},
		{
			name: "multiple wrapper manifests",
			specs: []zipFileSpec{
				{name: "a/plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
				{name: "a/plugin.exe", data: peBytes("ok")},
				{name: "b/plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
			},
			want: "多个 plugin.json",
		},
		{
			name: "deep manifest",
			specs: []zipFileSpec{
				{name: "a/b/plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
			},
			want: "根目录缺少 plugin.json",
		},
		{
			name: "entry outside wrapper",
			specs: []zipFileSpec{
				{name: "demo/plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
				{name: "demo/plugin.exe", data: peBytes("ok")},
				{name: "README.md", data: []byte("x")},
			},
			want: "不在插件目录",
		},
		{
			name: "invalid plugin id",
			specs: []zipFileSpec{
				{name: "plugin.json", data: marshalJSON(t, manifestMap("bad id", "1.0.0", "plugin.exe"))},
				{name: "plugin.exe", data: peBytes("ok")},
			},
			want: "插件 ID 无效",
		},
		{
			name: "id mismatch",
			specs: []zipFileSpec{
				{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
				{name: "plugin.exe", data: peBytes("ok")},
			},
			expectID: "other",
			want:     "与目标",
		},
		{
			name: "missing executable",
			specs: []zipFileSpec{
				{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
			},
			want: "可执行文件不存在",
		},
		{
			name: "executable escapes",
			specs: []zipFileSpec{
				{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "../evil.exe"))},
			},
			want: "executable 路径不安全",
		},
		{
			name: "not a windows binary",
			specs: []zipFileSpec{
				{name: "plugin.json", data: marshalJSON(t, manifestMap("demo", "1.0.0", "plugin.exe"))},
				{name: "plugin.exe", data: []byte("#!/bin/sh\n")},
			},
			want: "不是 Windows PE 程序",
		},
		{
			name: "declared sha mismatch",
			specs: []zipFileSpec{
				{name: "plugin.json", data: marshalJSON(t, map[string]any{
					"id": "demo", "name": "Demo", "version": "1.0.0",
					"executable": "plugin.exe", "sha256": strings.Repeat("0", 64),
				})},
				{name: "plugin.exe", data: peBytes("ok")},
			},
			want: "sha256",
		},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			archive := buildZip(t, testCase.specs)
			_, err := extractBundle(stageDir(t), archive, testCase.expectID)
			if err == nil || !strings.Contains(err.Error(), testCase.want) {
				t.Fatalf("error = %v, want %q", err, testCase.want)
			}
		})
	}
}

func TestSetManifestSHAKeepsUnknownFields(t *testing.T) {
	raw := []byte(`{
  "id": "demo",
  "name": "Demo",
  "version": "1.0.0",
  "executable": "plugin.exe",
  "custom": {"nested": [1, 2, 3]},
  "x-extra": "keep-me"
}`)
	updated, err := setManifestSHA(raw, "abc123")
	if err != nil {
		t.Fatalf("setManifestSHA() error = %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(updated, &decoded); err != nil {
		t.Fatalf("decode manifest: %v", err)
	}
	if decoded["sha256"] != "abc123" {
		t.Fatalf("sha256 = %v", decoded["sha256"])
	}
	if decoded["x-extra"] != "keep-me" {
		t.Fatalf("x-extra = %v", decoded["x-extra"])
	}
	custom, ok := decoded["custom"].(map[string]any)
	if !ok {
		t.Fatalf("custom = %#v", decoded["custom"])
	}
	if nested, ok := custom["nested"].([]any); !ok || len(nested) != 3 {
		t.Fatalf("custom.nested = %#v", custom["nested"])
	}
}

func TestSafeZipEntryName(t *testing.T) {
	valid := []string{"plugin.json", "bin/plugin.exe", "assets/a b.png"}
	for _, name := range valid {
		if cleaned, err := safeZipEntryName(name); err != nil || cleaned != name {
			t.Fatalf("safeZipEntryName(%q) = %q, %v", name, cleaned, err)
		}
	}
	invalid := []string{"", "/abs", "C:/x", "a\\b", "a/../../b", "../../b", "CON", "aux.txt", "nul", "COM1", "lpt9.log", "a./b", "a /b"}
	for _, name := range invalid {
		if cleaned, err := safeZipEntryName(name); err == nil {
			t.Fatalf("safeZipEntryName(%q) accepted as %q", name, cleaned)
		}
	}
}
