package pluginruntime

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func pagePlugin(id string, pages ...protocol.PageDescriptor) *fakePlugin {
	return &fakePlugin{id: id, manifest: protocol.Manifest{
		Kind: protocol.KindPlugin, ID: id, Version: "1.0.0", Pages: pages,
	}}
}

func TestPluginRegistrationStoresPagesAndStopDisablesThem(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	plugin := pagePlugin("archive",
		protocol.PageDescriptor{ID: "board", Title: "看板", URL: "http://127.0.0.1:18601/"})
	runtime.PluginRegistered(plugin)

	pages, err := runtime.store.PluginPages(context.Background(), "archive")
	if err != nil || len(pages) != 1 || !pages[0].Available {
		t.Fatalf("registered pages = %+v err = %v", pages, err)
	}

	runtime.PluginRemoved(plugin)
	pages, _ = runtime.store.PluginPages(context.Background(), "archive")
	if len(pages) != 1 || pages[0].Available {
		t.Fatalf("pages after stop = %+v", pages)
	}
	if pages[0].Title != "看板" {
		t.Fatalf("stopped page lost its title: %+v", pages[0])
	}

	runtime.PluginRegistered(plugin)
	pages, _ = runtime.store.PluginPages(context.Background(), "archive")
	if !pages[0].Available {
		t.Fatalf("re-registration did not restore availability: %+v", pages)
	}

	// A re-registration without pages clears the table instead of leaving a
	// stale clickable link.
	empty := pagePlugin("archive")
	runtime.PluginRegistered(empty)
	pages, _ = runtime.store.PluginPages(context.Background(), "archive")
	if len(pages) != 0 {
		t.Fatalf("pages after re-register without pages = %+v", pages)
	}
}

func TestUpdatePagesStoresWholeTableAndValidates(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	plugin := pagePlugin("archive")
	runtime.PluginRegistered(plugin)
	ctx := context.Background()
	pages := []protocol.PageDescriptor{
		{ID: "board", Title: "看板", URL: "http://127.0.0.1:18601/"},
	}
	if _, err := runtime.UpdatePages(ctx, plugin, pages); err != nil {
		t.Fatalf("UpdatePages: %v", err)
	}
	stored, _ := runtime.store.PluginPages(ctx, "archive")
	if len(stored) != 1 || stored[0].PageID != "board" {
		t.Fatalf("stored = %+v", stored)
	}

	_, err := runtime.UpdatePages(ctx, plugin, []protocol.PageDescriptor{
		{ID: "bad", Title: "x", URL: "http://example.com/"},
	})
	if !errors.Is(err, channel.ErrInvalid) {
		t.Fatalf("invalid update error = %v", err)
	}
	stored, _ = runtime.store.PluginPages(ctx, "archive")
	if len(stored) != 1 || stored[0].PageID != "board" {
		t.Fatalf("a rejected batch changed the table: %+v", stored)
	}
}

func TestUpdatePagesRateLimitResetsAfterAnHour(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	plugin := pagePlugin("archive")
	runtime.PluginRegistered(plugin)
	base := time.Now()
	now := base
	runtime.now = func() time.Time { return now }
	ctx := context.Background()
	for index := 0; index < pagesUpdatesPerHour; index++ {
		if _, err := runtime.UpdatePages(ctx, plugin, nil); err != nil {
			t.Fatalf("update %d: %v", index, err)
		}
	}
	if _, err := runtime.UpdatePages(ctx, plugin, nil); !errors.Is(err, channel.ErrRateLimited) {
		t.Fatalf("31st update error = %v", err)
	}
	now = base.Add(pagesUpdateWindow + time.Second)
	if _, err := runtime.UpdatePages(ctx, plugin, nil); err != nil {
		t.Fatalf("update after the window: %v", err)
	}
}

type fakeAdapterSession struct {
	*fakePlugin
}

func (s fakeAdapterSession) Kind() protocol.Kind { return protocol.KindAdapter }

func TestUpdatePagesRejectsAdapterSessions(t *testing.T) {
	runtime, _, _ := newTestRuntime(t)
	adapter := fakeAdapterSession{fakePlugin: pagePlugin("wechat")}
	if _, err := runtime.UpdatePages(context.Background(), adapter, nil); !errors.Is(err, channel.ErrUnsupported) {
		t.Fatalf("adapter update error = %v", err)
	}
}
