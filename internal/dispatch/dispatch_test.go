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

func TestEvaluateAmbientWakeTable(t *testing.T) {
	const (
		bot   = "wechat:default/bot"
		other = "wechat:default/other"
	)
	botQuote := &channel.Quote{Sender: channel.Actor{ID: bot}}

	cases := []struct {
		name         string
		input        Input
		wantAwake    bool
		wantReason   WakeReason
		wantBody     string
		wantMentions []string
	}{
		{
			name: "leading mention is stripped and reported as mention",
			input: Input{
				Body:     "  @bot 正文",
				Mentions: mentions(bot, other),
				BotID:    bot,
				Mode:     ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeMention,
			wantBody:     "正文",
			wantMentions: []string{other},
		},
		{
			name: "only mention with no body",
			input: Input{
				Body:     "@bot",
				Mentions: mentions(bot),
				BotID:    bot,
				Mode:     ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeMention,
			wantBody:     "",
			wantMentions: nil,
		},
		{
			name: "no mention stays ambient",
			input: Input{
				Body:     "随便聊聊",
				Mentions: mentions(other),
				BotID:    bot,
				Mode:     ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeAmbient,
			wantBody:     "随便聊聊",
			wantMentions: []string{other},
		},
		{
			name: "non-leading mention stays ambient and unchanged",
			input: Input{
				Body:     "你好 @bot",
				Mentions: mentions(bot),
				BotID:    bot,
				Mode:     ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeAmbient,
			wantBody:     "你好 @bot",
			wantMentions: []string{bot},
		},
		{
			name: "quoting the bot without a mention stays ambient",
			input: Input{
				Body:  "继续",
				Quote: botQuote,
				BotID: bot,
				Mode:  ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeAmbient,
			wantBody:     "继续",
			wantMentions: nil,
		},
		{
			name: "leading mention plus quote reports mention",
			input: Input{
				Body:     "@bot 继续",
				Mentions: mentions(bot),
				Quote:    botQuote,
				BotID:    bot,
				Mode:     ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeMention,
			wantBody:     "继续",
			wantMentions: nil,
		},
		{
			name: "first mention is bot but body does not start with @",
			input: Input{
				Body:     "你好 @bot",
				Mentions: mentions(bot, other),
				BotID:    bot,
				Mode:     ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeAmbient,
			wantBody:     "你好 @bot",
			wantMentions: []string{bot, other},
		},
		{
			name: "body starts with @ but first mention is not the bot",
			input: Input{
				Body:     "@bot 正文",
				Mentions: mentions(other),
				BotID:    bot,
				Mode:     ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeAmbient,
			wantBody:     "@bot 正文",
			wantMentions: []string{other},
		},
		{
			name: "body starts with @ but there are no mentions",
			input: Input{
				Body:  "@bot 正文",
				BotID: bot,
				Mode:  ModeAmbient,
			},
			wantAwake:    true,
			wantReason:   WakeAmbient,
			wantBody:     "@bot 正文",
			wantMentions: nil,
		},
		{
			name: "owner mode does not wake a non-owner leading mention",
			input: Input{
				Body:     "@bot 正文",
				Mentions: mentions(bot),
				BotID:    bot,
				Mode:     ModeOwner,
			},
			wantAwake:    false,
			wantReason:   WakeNone,
			wantBody:     "@bot 正文",
			wantMentions: []string{bot},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := Evaluate(tc.input)
			if got.Awake != tc.wantAwake {
				t.Fatalf("awake = %v, want %v", got.Awake, tc.wantAwake)
			}
			if got.Reason != tc.wantReason {
				t.Fatalf("reason = %q, want %q", got.Reason, tc.wantReason)
			}
			if got.Body != tc.wantBody {
				t.Fatalf("body = %q, want %q", got.Body, tc.wantBody)
			}
			if !equalMentionIDs(got.Mentions, tc.wantMentions) {
				t.Fatalf("mentions = %#v, want ids %v", got.Mentions, tc.wantMentions)
			}
		})
	}
}

func equalMentionIDs(got []channel.Actor, want []string) bool {
	if len(got) != len(want) {
		return false
	}
	for index := range want {
		if got[index].ID != want[index] {
			return false
		}
	}
	return true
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
