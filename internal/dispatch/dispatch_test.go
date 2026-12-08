package dispatch

import (
	"testing"

	"github.com/wisdomLei/relaybot/sdk/channel"
)

func mentions(ids ...string) []channel.Actor {
	result := make([]channel.Actor, 0, len(ids))
	for _, id := range ids {
		result = append(result, channel.Actor{ID: id})
	}
	return result
}

func TestEvaluateStripsOnlyWakeMention(t *testing.T) {
	got := Evaluate(Input{
		Body:     "  @bot /translate @bot 你好",
		Mentions: mentions("wechat:default/bot", "wechat:default/bot"),
		BotID:    "wechat:default/bot",
		Mode:     ModeAddressed,
	})
	if !got.Awake || got.Reason != WakeMention {
		t.Fatalf("wake = %v, reason = %q", got.Awake, got.Reason)
	}
	if got.Body != "/translate @bot 你好" {
		t.Fatalf("body = %q", got.Body)
	}
	if len(got.Mentions) != 1 || got.Mentions[0].ID != "wechat:default/bot" {
		t.Fatalf("mentions = %#v", got.Mentions)
	}
}

func TestEvaluateDoesNotWakeForNonLeadingMention(t *testing.T) {
	got := Evaluate(Input{
		Body:     "你好 @bot",
		Mentions: mentions("wechat:default/bot"),
		BotID:    "wechat:default/bot",
		Mode:     ModeAddressed,
	})
	if got.Awake {
		t.Fatalf("message woke unexpectedly: %#v", got)
	}
	if got.Body != "你好 @bot" {
		t.Fatalf("body changed: %q", got.Body)
	}
}

func TestEvaluateQuoteAndOwnerWake(t *testing.T) {
	quote := Evaluate(Input{
		Body:  "继续",
		Quote: &channel.Quote{Sender: channel.Actor{ID: "wechat:default/bot"}},
		BotID: "wechat:default/bot",
		Mode:  ModeAddressed,
	})
	if !quote.Awake || quote.Reason != WakeQuote {
		t.Fatalf("quote wake = %#v", quote)
	}
	owner := Evaluate(Input{Body: "继续", Owner: true, Mode: ModeAddressed})
	if !owner.Awake || owner.Reason != WakeOwner {
		t.Fatalf("owner wake = %#v", owner)
	}
}

func TestEvaluateOwnerModeIgnoresStrangers(t *testing.T) {
	stranger := Evaluate(Input{
		Body:     "@bot /translate 你好",
		Mentions: mentions("wechat:default/bot"),
		BotID:    "wechat:default/bot",
		Mode:     ModeOwner,
	})
	if stranger.Awake {
		t.Fatalf("non-owner woke owner mode: %#v", stranger)
	}
	owner := Evaluate(Input{
		Body:     "@bot /translate 你好",
		Mentions: mentions("wechat:default/bot"),
		BotID:    "wechat:default/bot",
		Owner:    true,
		Mode:     ModeOwner,
	})
	if !owner.Awake || owner.Reason != WakeOwner {
		t.Fatalf("owner wake = %#v", owner)
	}
	if owner.Body != "/translate 你好" || len(owner.Mentions) != 0 {
		t.Fatalf("owner view = %#v", owner)
	}
}

func TestEvaluateAmbientProcessesEverything(t *testing.T) {
	got := Evaluate(Input{Body: "随便聊聊", Mode: ModeAmbient})
	if !got.Awake || got.Reason != WakeAmbient {
		t.Fatalf("ambient = %#v", got)
	}
}

func TestMatchTrigger(t *testing.T) {
	args, ok := MatchTrigger(" 签到 今天", "签到")
	if !ok || args != "今天" {
		t.Fatalf("match = %q, %v", args, ok)
	}
	if _, ok := MatchTrigger("签到吗", "签到"); ok {
		t.Fatal("prefix must not match")
	}
	if _, ok := MatchTrigger("签到", "checkin"); ok {
		t.Fatal("different trigger matched")
	}
}

func TestValidTrigger(t *testing.T) {
	for _, value := range []string{"", "bot", "/bot", "two words"} {
		if ValidTrigger(value) {
			t.Fatalf("trigger %q should be invalid", value)
		}
	}
	if !ValidTrigger("签到") {
		t.Fatal("single token trigger should be valid")
	}
}

func TestTableRejectsDuplicateTrigger(t *testing.T) {
	table := NewTable()
	if err := table.Register(Registration{PluginID: "a", Trigger: "签到"}); err != nil {
		t.Fatal(err)
	}
	if err := table.Register(Registration{PluginID: "b", Trigger: "签到"}); err == nil {
		t.Fatal("duplicate trigger was accepted")
	}
	if err := table.Register(Registration{PluginID: "a", Trigger: "checkin"}); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := table.Match("签到 今天"); ok {
		t.Fatal("old trigger survived re-registration")
	}
	plugin, args, ok := table.Match("checkin 今天")
	if !ok || plugin != "a" || args != "今天" {
		t.Fatalf("match = %q, %q, %v", plugin, args, ok)
	}
}

func TestTableObservers(t *testing.T) {
	table := NewTable()
	_ = table.Register(Registration{PluginID: "a", Events: []string{"message.created"}})
	_ = table.Register(Registration{PluginID: "b", Trigger: "checkin", Events: []string{"message.recalled"}})
	if observers := table.Observers("message.created"); len(observers) != 1 || observers[0] != "a" {
		t.Fatalf("created observers = %#v", observers)
	}
	if observers := table.Observers("message.recalled"); len(observers) != 1 || observers[0] != "b" {
		t.Fatalf("recall observers = %#v", observers)
	}
	table.Unregister("a")
	if len(table.Observers("message.created")) != 0 {
		t.Fatal("unregister kept observer")
	}
	if len(table.Observers("message.recalled")) != 1 {
		t.Fatal("unrelated event subscription was removed")
	}
}
