package channelstatus

import (
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

func TestSetAndUnavailable(t *testing.T) {
	registry := New()
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	registry.now = func() time.Time { return fixed }

	if reason, blocked := registry.Unavailable("qq:bot"); blocked {
		t.Fatalf("unknown channel was blocked: %s", reason)
	}

	registry.Set("qq:bot", channel.AccountStatus{
		Account: channel.Account{ID: "10001", Name: "机器人"},
		State:   channel.AccountOffline,
		Reason:  "connection lost",
	})
	reason, blocked := registry.Unavailable("qq:bot")
	if !blocked || reason != "connection lost" {
		t.Fatalf("blocked=%v reason=%q", blocked, reason)
	}
	status, ok := registry.Get("qq:bot")
	if !ok || !status.Since.Equal(fixed) || !status.UpdatedAt.Equal(fixed) {
		t.Fatalf("status = %#v, ok=%v", status, ok)
	}

	registry.Set("qq:bot", channel.AccountStatus{State: channel.AccountOnline})
	if _, blocked := registry.Unavailable("qq:bot"); blocked {
		t.Fatal("online channel was blocked")
	}
	registry.Forget("qq:bot")
	if _, ok := registry.Get("qq:bot"); ok {
		t.Fatal("forget kept the channel")
	}
}

func TestUnavailableFallsBackToState(t *testing.T) {
	registry := New()
	registry.Set("wechat:default", channel.AccountStatus{State: channel.AccountLoggedOut})
	reason, blocked := registry.Unavailable("wechat:default")
	if !blocked || reason != string(channel.AccountLoggedOut) {
		t.Fatalf("blocked=%v reason=%q", blocked, reason)
	}
}

func TestRepeatedSameStateKeepsSince(t *testing.T) {
	registry := New()
	fixed := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	now := fixed
	registry.now = func() time.Time { return now }
	registry.Set("wechat:default", channel.AccountStatus{State: channel.AccountOnline})
	first, _ := registry.Get("wechat:default")
	now = fixed.Add(time.Minute)
	registry.Set("wechat:default", channel.AccountStatus{State: channel.AccountOnline})
	second, _ := registry.Get("wechat:default")
	if !second.Since.Equal(first.Since) {
		t.Fatalf("since moved: %s -> %s", first.Since, second.Since)
	}
	if !second.UpdatedAt.Equal(now) {
		t.Fatalf("updated at = %s", second.UpdatedAt)
	}
	now = fixed.Add(2 * time.Minute)
	registry.Set("wechat:default", channel.AccountStatus{State: channel.AccountOffline})
	third, _ := registry.Get("wechat:default")
	if !third.Since.Equal(now) {
		t.Fatalf("transition did not reset since: %s", third.Since)
	}
}

func TestSnapshotIsSorted(t *testing.T) {
	registry := New()
	registry.Set("q:2", channel.AccountStatus{State: channel.AccountOnline})
	registry.Set("q:1", channel.AccountStatus{State: channel.AccountOnline})
	snapshot := registry.Snapshot()
	if len(snapshot) != 2 || snapshot[0].ChannelID != "q:1" || snapshot[1].ChannelID != "q:2" {
		t.Fatalf("snapshot = %#v", snapshot)
	}
	if New().Snapshot() != nil {
		t.Fatal("empty registry should return nil")
	}
	var nilRegistry *Registry
	if nilRegistry.Snapshot() != nil {
		t.Fatal("nil registry should return nil")
	}
	nilRegistry.Set("x", channel.AccountStatus{})
	if _, ok := nilRegistry.Get("x"); ok {
		t.Fatal("nil registry should not store")
	}
}
