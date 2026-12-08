package store

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

// installView is the kind-neutral projection the parameterized test compares.
type installView struct {
	ID             string
	Version        string
	DisplayName    string
	Entry          string
	Args           []string
	Env            map[string]string
	Autostart      bool
	Manifest       string
	PackageHash    string
	ExecutableHash string
}

// installKindTest adapts one installation kind to the shared test steps. The
// production methods keep their concrete record types; the closures only
// project them for comparison.
type installKindTest struct {
	name         string
	missingError string
	save         func(context.Context, installView) error
	load         func(context.Context, string) (installView, bool, error)
	list         func(context.Context) ([]installView, error)
	setAutostart func(context.Context, string, bool) error
	delete       func(context.Context, string) error
}

func adapterInstallView(item AdapterInstallation) installView {
	return installView{
		ID: item.AdapterID, Version: item.Version, DisplayName: item.DisplayName,
		Entry: item.Entry, Args: item.Args, Env: item.Env,
		Autostart: item.Autostart, Manifest: string(item.Manifest),
		PackageHash: item.PackageHash, ExecutableHash: item.ExecutableHash,
	}
}

func pluginInstallView(item PluginInstallation) installView {
	return installView{
		ID: item.PluginID, Version: item.Version, DisplayName: item.DisplayName,
		Entry: item.Entry, Args: item.Args, Env: item.Env,
		Autostart: item.Autostart, Manifest: string(item.Manifest),
		PackageHash: item.PackageHash, ExecutableHash: item.ExecutableHash,
	}
}

func installKindTests(st *Store) []installKindTest {
	return []installKindTest{
		{
			name:         "adapter",
			missingError: "store: adapter installation needs id, version and entry",
			save: func(ctx context.Context, view installView) error {
				return st.SaveAdapterInstallation(ctx, AdapterInstallation{
					AdapterID: view.ID, Version: view.Version, DisplayName: view.DisplayName,
					Entry: view.Entry, Args: view.Args, Env: view.Env,
					Autostart: view.Autostart, Manifest: json.RawMessage(view.Manifest),
					PackageHash: view.PackageHash, ExecutableHash: view.ExecutableHash,
					PlatformOS: "windows", PlatformArch: "amd64",
					Private: []string{"private/core.exe"},
				})
			},
			load: func(ctx context.Context, id string) (installView, bool, error) {
				item, found, err := st.AdapterInstallation(ctx, id)
				return adapterInstallView(item), found, err
			},
			list: func(ctx context.Context) ([]installView, error) {
				items, err := st.ListAdapterInstallations(ctx)
				views := make([]installView, 0, len(items))
				for _, item := range items {
					views = append(views, adapterInstallView(item))
				}
				return views, err
			},
			setAutostart: st.SetAdapterAutostart,
			delete:       st.DeleteAdapterInstallation,
		},
		{
			name:         "plugin",
			missingError: "store: plugin installation needs id, version and entry",
			save: func(ctx context.Context, view installView) error {
				return st.SavePluginInstallation(ctx, PluginInstallation{
					PluginID: view.ID, Version: view.Version, DisplayName: view.DisplayName,
					Entry: view.Entry, Args: view.Args, Env: view.Env,
					Autostart: view.Autostart, Manifest: json.RawMessage(view.Manifest),
					PackageHash: view.PackageHash, ExecutableHash: view.ExecutableHash,
					Runtime: pluginpkg.RuntimeScript, Engine: pluginpkg.EngineJS,
				})
			},
			load: func(ctx context.Context, id string) (installView, bool, error) {
				item, found, err := st.PluginInstallation(ctx, id)
				return pluginInstallView(item), found, err
			},
			list: func(ctx context.Context) ([]installView, error) {
				items, err := st.ListPluginInstallations(ctx)
				views := make([]installView, 0, len(items))
				for _, item := range items {
					views = append(views, pluginInstallView(item))
				}
				return views, err
			},
			setAutostart: st.SetPluginAutostart,
			delete:       st.DeletePluginInstallation,
		},
	}
}

func TestInstallRecordsParameterized(t *testing.T) {
	for index, name := range []string{"adapter", "plugin"} {
		t.Run(name, func(t *testing.T) {
			st := testStore(t)
			kind := installKindTests(st)[index]
			ctx := context.Background()

			// Missing id, version or entry reports the per-kind message verbatim.
			for _, broken := range []installView{
				{Version: "1.0.0", Entry: "/packages/x/1.0.0/bin/x"},
				{ID: kind.name, Entry: "/packages/x/1.0.0/bin/x"},
				{ID: kind.name, Version: "1.0.0"},
			} {
				if err := kind.save(ctx, broken); err == nil || err.Error() != kind.missingError {
					t.Fatalf("save(%+v) error = %v, want %q", broken, err, kind.missingError)
				}
			}

			id := "kind-" + kind.name
			want := installView{
				ID: id, Version: "1.2.3", DisplayName: "Kind " + kind.name,
				Entry: "/packages/" + id + "/1.2.3/bin/entry",
				Args:  []string{"--profile", "default"},
				Env:   map[string]string{"KIND_MODE": "local"},
				Manifest: `{"protocol":"relaybot.ext/v1","kind":"` + kind.name +
					`","id":"` + id + `","version":"1.2.3"}`,
				PackageHash: "package-hash", ExecutableHash: "entry-hash",
			}
			if err := kind.save(ctx, want); err != nil {
				t.Fatalf("save: %v", err)
			}
			loaded, found, err := kind.load(ctx, id)
			if err != nil || !found {
				t.Fatalf("load: found=%v err=%v", found, err)
			}
			if !reflect.DeepEqual(loaded, want) {
				t.Fatalf("round trip = %+v, want %+v", loaded, want)
			}

			list, err := kind.list(ctx)
			if err != nil || len(list) != 1 || !reflect.DeepEqual(list[0], want) {
				t.Fatalf("list = %+v, err %v", list, err)
			}

			if err := kind.setAutostart(ctx, id, true); err != nil {
				t.Fatalf("set autostart: %v", err)
			}
			loaded, found, err = kind.load(ctx, id)
			if err != nil || !found || !loaded.Autostart {
				t.Fatalf("autostart = %+v, found=%v err=%v", loaded, found, err)
			}

			if err := kind.delete(ctx, id); err != nil {
				t.Fatalf("delete: %v", err)
			}
			if _, found, err := kind.load(ctx, id); err != nil || found {
				t.Fatalf("row survived delete: found=%v err=%v", found, err)
			}
			if list, err := kind.list(ctx); err != nil || len(list) != 0 {
				t.Fatalf("list after delete = %+v, err %v", list, err)
			}
		})
	}
}
