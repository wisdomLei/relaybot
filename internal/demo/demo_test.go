package demo

import "testing"

func TestDemoManifestsAreValid(t *testing.T) {
	for _, spec := range demoAdapters() {
		manifest := adapterManifest(spec)
		if err := manifest.Validate(); err != nil {
			t.Fatalf("adapter %s manifest: %v", spec.ID, err)
		}
		if spec.Version != manifest.Version {
			t.Fatalf("adapter %s: package %s != manifest %s",
				spec.ID, spec.Version, manifest.Version)
		}
		if len(manifest.Channels) == 0 {
			t.Fatalf("adapter %s has no channels", spec.ID)
		}
	}
	for _, spec := range demoPlugins() {
		manifest := pluginManifest(spec)
		if err := manifest.Validate(); err != nil {
			t.Fatalf("plugin %s manifest: %v", spec.ID, err)
		}
		if manifest.ID != spec.ID || manifest.Version != spec.Version {
			t.Fatalf("plugin %s identity mismatch: %s %s", spec.ID, manifest.ID, manifest.Version)
		}
	}
}

func TestDemoStatesAreVaried(t *testing.T) {
	states := map[string]bool{}
	for _, spec := range demoAdapters() {
		states[stateWord(spec)] = true
	}
	for _, want := range []string{"在线", "离线", "启动中", "安装冲突"} {
		if !states[want] {
			t.Fatalf("demo adapters do not cover state %q (got %v)", want, states)
		}
	}
}

func TestSeedRejectsProductionDataDir(t *testing.T) {
	for _, path := range []string{
		`C:\relaybot\data`,
		`C:\Program Files\relaybot\data`,
	} {
		if !guardedProductionDir(path) {
			t.Fatalf("guardedProductionDir(%q) = false, want true", path)
		}
	}
	if guardedProductionDir(`C:\Users\demo\rb-preview-18990`) {
		t.Fatal("a demo preview directory must be allowed")
	}
}
