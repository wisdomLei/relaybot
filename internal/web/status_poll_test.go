package web

import (
	"strings"
	"testing"
)

// status-poll.js patches the overview table and the adapter page's channel
// blocks in place. It used to guess which one a node was from its child count,
// which turned the adapter page's owner form into the bot account name. These
// static checks keep the two paths apart: table rows are patched as rows,
// channel blocks only get their header badge repainted.

func statusPollFunctionBody(script, name string) string {
	start := strings.Index(script, "function "+name+"(")
	if start < 0 {
		return ""
	}
	rest := script[start:]
	next := strings.Index(rest[len("function "+name+"("):], "\n  function ")
	if next < 0 {
		return rest
	}
	return rest[:len("function "+name+"(")+next]
}

func TestStatusPollDoesNotGuessLayoutFromChildCount(t *testing.T) {
	script := readAsset(t, "status-poll.js")
	if strings.Contains(script, "cells.length") {
		t.Fatal("status-poll.js still infers the layout from cells.length; a channel block has enough children to look like a table row")
	}
	if strings.Contains(script, "patchChannelCells") {
		t.Fatal("status-poll.js still has patchChannelCells; the row and block paths must stay separate")
	}
}

func TestStatusPollPatchesOnlyTableRowsAsRows(t *testing.T) {
	script := readAsset(t, "status-poll.js")
	body := statusPollFunctionBody(script, "patchDashboardRow")
	if body == "" {
		t.Fatal("status-poll.js is missing patchDashboardRow")
	}
	for _, want := range []string{
		`row.tagName !== "TR"`,
		`cells[0].querySelector(".muted.mono")`,
		"cells[2]",
		"cells[3]",
		"cells[4]",
		"patchStateBadge(cells[3], channel)",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("patchDashboardRow missing %q", want)
		}
	}
	table := statusPollFunctionBody(script, "patchChannelTable")
	if !strings.Contains(table, "patchDashboardRow(row") {
		t.Fatal("patchChannelTable does not call patchDashboardRow")
	}
}

func TestStatusPollChannelBlockOnlyRepaintsHeaderBadge(t *testing.T) {
	script := readAsset(t, "status-poll.js")
	body := statusPollFunctionBody(script, "patchChannelBlock")
	if body == "" {
		t.Fatal("status-poll.js is missing patchChannelBlock")
	}
	for _, want := range []string{
		`block.querySelector(".channel-head .badge")`,
		"paintBadge(badge, channel)",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("patchChannelBlock missing %q", want)
		}
	}
	// The owner form, mode form, panel foot and login panel are user content;
	// the block patch must not write into them.
	for _, forbidden := range []string{"panel-foot", "owner", "textContent", "cells["} {
		if strings.Contains(body, forbidden) {
			t.Fatalf("patchChannelBlock touches %q; it must only repaint .channel-head .badge", forbidden)
		}
	}
	blocks := statusPollFunctionBody(script, "patchChannelBlocks")
	if !strings.Contains(blocks, "patchChannelBlock(block") {
		t.Fatal("patchChannelBlocks does not call patchChannelBlock")
	}
}
