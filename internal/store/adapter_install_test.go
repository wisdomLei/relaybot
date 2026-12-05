package store

import (
	"context"
	"encoding/json"
	"testing"
)

func TestAdapterInstallationRoundTrip(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	item := AdapterInstallation{
		AdapterID: "wechat", Version: "1.0.0", DisplayName: "微信",
		Entry:          "/data/packages/adapters/wechat/1.0.0/wechat-adapter.exe",
		Args:           []string{"--profile", "default"},
		Env:            map[string]string{"ADAPTER_MODE": "local"},
		Autostart:      true,
		Manifest:       json.RawMessage(`{"protocol":"relaybot.ext/v1","kind":"adapter","id":"wechat","version":"1.0.0"}`),
		PackageHash:    "package",
		ExecutableHash: "entry",
		PlatformOS:     "windows",
		PlatformArch:   "amd64",
		Private:        []string{"private/golem-core.exe"},
	}
	if err := st.SaveAdapterInstallation(ctx, item); err != nil {
		t.Fatalf("save: %v", err)
	}
	loaded, found, err := st.AdapterInstallation(ctx, "wechat")
	if err != nil || !found {
		t.Fatalf("load: found=%v err=%v", found, err)
	}
	if loaded.AdapterID != item.AdapterID || loaded.Version != item.Version ||
		loaded.DisplayName != item.DisplayName || loaded.Entry != item.Entry {
		t.Fatalf("identity = %+v", loaded)
	}
	if len(loaded.Args) != 2 || loaded.Args[1] != "default" ||
		loaded.Env["ADAPTER_MODE"] != "local" || !loaded.Autostart {
		t.Fatalf("payload = %+v", loaded)
	}
	if loaded.PlatformOS != "windows" || loaded.PlatformArch != "amd64" ||
		len(loaded.Private) != 1 || loaded.Private[0] != "private/golem-core.exe" {
		t.Fatalf("platform/private = %+v", loaded)
	}
	if loaded.PackageHash != "package" || loaded.ExecutableHash != "entry" ||
		loaded.InstalledAt == "" {
		t.Fatalf("hashes = %+v", loaded)
	}

	list, err := st.ListAdapterInstallations(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("list = %+v, err %v", list, err)
	}
	if err := st.DeleteAdapterInstallation(ctx, "wechat"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if _, found, err := st.AdapterInstallation(ctx, "wechat"); err != nil || found {
		t.Fatalf("row survived delete: found=%v err=%v", found, err)
	}
}
