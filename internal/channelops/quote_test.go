package channelops

import "testing"

func TestQuoteGateIsPerPluginAndTarget(t *testing.T) {
	gate := NewQuoteGate()
	refer := Quote{NewID: 42, Content: "原文"}
	gate.Arm("archive", "room@chatroom", refer)

	if _, ok := gate.Take("echo", "room@chatroom"); ok {
		t.Fatal("another plugin must not consume the quote")
	}
	if _, ok := gate.Take("archive", "other@chatroom"); ok {
		t.Fatal("another conversation must not consume the quote")
	}
	got, ok := gate.Take("archive", "room@chatroom")
	if !ok || got.NewID != 42 {
		t.Fatalf("take = %#v, %v", got, ok)
	}
	if _, ok := gate.Take("archive", "room@chatroom"); ok {
		t.Fatal("quote must only be consumed once")
	}

	gate.Arm("archive", "room@chatroom", refer)
	gate.Clear("archive", "room@chatroom")
	if _, ok := gate.Take("archive", "room@chatroom"); ok {
		t.Fatal("cleared quote must not be consumed")
	}
}
