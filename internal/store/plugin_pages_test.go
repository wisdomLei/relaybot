package store

import (
	"context"
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

func TestPluginPagesReplaceAndAvailability(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	pages := []protocol.PageDescriptor{
		{ID: "board", Title: "看板", Icon: "archive", URL: "http://127.0.0.1:18601/board"},
		{ID: "later", Title: "稍后"},
	}
	if err := st.ReplacePluginPages(ctx, "archive", "1.0.0", pages); err != nil {
		t.Fatal(err)
	}
	stored, err := st.PluginPages(ctx, "archive")
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].PageID != "board" || stored[1].PageID != "later" {
		t.Fatalf("stored = %+v", stored)
	}
	for _, page := range stored {
		if !page.Available || page.Version != "1.0.0" {
			t.Fatalf("page = %+v", page)
		}
	}

	// A replacement is whole-table: the page that disappeared is gone.
	if err := st.ReplacePluginPages(ctx, "archive", "1.1.0",
		[]protocol.PageDescriptor{{ID: "board", Title: "看板 2"}}); err != nil {
		t.Fatal(err)
	}
	stored, _ = st.PluginPages(ctx, "archive")
	if len(stored) != 1 || stored[0].Title != "看板 2" || stored[0].Version != "1.1.0" {
		t.Fatalf("replacement = %+v", stored)
	}

	if err := st.SetPluginPagesAvailable(ctx, "archive", false); err != nil {
		t.Fatal(err)
	}
	page, found, err := st.PluginPage(ctx, "archive", "board")
	if err != nil || !found {
		t.Fatalf("page lookup: found=%v err=%v", found, err)
	}
	if page.Available {
		t.Fatal("page stayed available after stop")
	}
	// The row is kept for display; a re-registration flips it back.
	if page.Title != "看板 2" {
		t.Fatalf("unavailable page lost its title: %+v", page)
	}
	if err := st.ReplacePluginPages(ctx, "archive", "1.1.0",
		[]protocol.PageDescriptor{{ID: "board", Title: "看板 2"}}); err != nil {
		t.Fatal(err)
	}
	page, _, _ = st.PluginPage(ctx, "archive", "board")
	if !page.Available {
		t.Fatal("re-registration did not restore availability")
	}

	if err := st.MarkAllPluginPagesUnavailable(ctx); err != nil {
		t.Fatal(err)
	}
	page, _, _ = st.PluginPage(ctx, "archive", "board")
	if page.Available {
		t.Fatal("startup reset left the page available")
	}

	if err := st.DeletePluginState(ctx, "archive"); err != nil {
		t.Fatal(err)
	}
	stored, _ = st.PluginPages(ctx, "archive")
	if len(stored) != 0 {
		t.Fatalf("uninstall left pages: %+v", stored)
	}
}

func TestPluginPagesUnknownPage(t *testing.T) {
	st := testStore(t)
	if _, found, err := st.PluginPage(context.Background(), "archive", "missing"); err != nil || found {
		t.Fatalf("found=%v err=%v", found, err)
	}
}
