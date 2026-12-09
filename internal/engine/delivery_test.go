package engine

import (
	"context"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/channelstatus"
	"github.com/wisdomLei/relaybot/internal/dispatch"
)

func TestWakeTriggerAndDeliveryView(t *testing.T) {
	env := newTestEnv(t)
	status := channelstatus.New()
	status.SetAccount("wechat:default", channel.Account{ID: "wxid_bot", Name: "机器人"})
	env.engine.SetChannelStatus(status)

	table := dispatch.NewTable()
	if err := table.Register(dispatch.Registration{PluginID: "translator", Trigger: "/translate"}); err != nil {
		t.Fatal(err)
	}
	env.engine.SetTriggerTable(table)

	delivered := make(chan dispatch.Delivery, 1)
	env.engine.SetPluginDispatcher(func(_ context.Context, delivery dispatch.Delivery) {
		delivered <- delivery
	})

	event := eventMessage("wake-1", "@机器人 /translate 你好")
	event.Message.Mentions = []channel.Actor{
		{ChannelID: "wechat:default", ID: "wxid_bot", Name: "机器人"},
		{ChannelID: "wechat:default", ID: "wxid_other", Name: "其他人"},
	}
	if err := env.engine.SubmitEvent(event); err != nil {
		t.Fatal(err)
	}

	select {
	case delivery := <-delivered:
		if delivery.Body != "/translate 你好" {
			t.Fatalf("body = %q, want stripped wake token", delivery.Body)
		}
		if delivery.TriggeredPlugin != "translator" || delivery.Trigger != "/translate" || delivery.Args != "你好" {
			t.Fatalf("dispatch = %+v", delivery)
		}
		if len(delivery.Mentions) != 1 || delivery.Mentions[0].ID != "wechat:default/wxid_other" {
			t.Fatalf("mentions = %+v, want only the remaining mention", delivery.Mentions)
		}
		if delivery.MessageID == 0 {
			t.Fatal("delivery has no host message id")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("message was not delivered")
	}

	message := waitForMessage(t, env.store, "wake-1")
	if message.TriggeredPlugin != "translator" {
		t.Fatalf("persisted triggered_plugin = %q", message.TriggeredPlugin)
	}
	if !message.Mentioned {
		t.Fatal("persisted mentioned flag is false")
	}
}

func TestAmbientDeliveryKeepsLeadingMentionReason(t *testing.T) {
	env := newTestEnv(t)
	status := channelstatus.New()
	status.SetAccount("wechat:default", channel.Account{ID: "wxid_bot", Name: "机器人"})
	env.engine.SetChannelStatus(status)

	if err := env.store.SetSetting(context.Background(),
		"channel.wechat:default.mode", "ambient"); err != nil {
		t.Fatal(err)
	}

	delivered := make(chan dispatch.Delivery, 2)
	env.engine.SetPluginDispatcher(func(_ context.Context, delivery dispatch.Delivery) {
		delivered <- delivery
	})

	mentionEvent := eventMessage("ambient-1", "  @机器人 随便聊 你好")
	mentionEvent.Message.Mentions = []channel.Actor{
		{ChannelID: "wechat:default", ID: "wxid_bot", Name: "机器人"},
		{ChannelID: "wechat:default", ID: "wxid_other", Name: "其他人"},
	}
	if err := env.engine.SubmitEvent(mentionEvent); err != nil {
		t.Fatal(err)
	}

	select {
	case delivery := <-delivered:
		if delivery.WakeReason != string(dispatch.WakeMention) {
			t.Fatalf("wake reason = %q, want mention", delivery.WakeReason)
		}
		if delivery.Body != "随便聊 你好" {
			t.Fatalf("body = %q, want stripped wake token", delivery.Body)
		}
		if len(delivery.Mentions) != 1 || delivery.Mentions[0].ID != "wechat:default/wxid_other" {
			t.Fatalf("mentions = %+v, want only the remaining mention", delivery.Mentions)
		}
		if delivery.MessageID == 0 {
			t.Fatal("delivery has no host message id")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ambient mention message was not delivered")
	}

	plainEvent := eventMessage("ambient-2", "随便聊聊")
	if err := env.engine.SubmitEvent(plainEvent); err != nil {
		t.Fatal(err)
	}
	select {
	case delivery := <-delivered:
		if delivery.WakeReason != string(dispatch.WakeAmbient) {
			t.Fatalf("wake reason = %q, want ambient", delivery.WakeReason)
		}
		if delivery.Body != "随便聊聊" {
			t.Fatalf("body = %q, want unchanged", delivery.Body)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ambient plain message was not delivered")
	}
}

func TestPrivateChatOnlyOwnerWakes(t *testing.T) {
	env := newTestEnv(t)
	status := channelstatus.New()
	status.SetAccount("wechat:default", channel.Account{ID: "wxid_bot"})
	env.engine.SetChannelStatus(status)
	table := dispatch.NewTable()
	if err := table.Register(dispatch.Registration{PluginID: "echo", Trigger: "echo"}); err != nil {
		t.Fatal(err)
	}
	env.engine.SetTriggerTable(table)
	delivered := make(chan dispatch.Delivery, 1)
	env.engine.SetPluginDispatcher(func(_ context.Context, delivery dispatch.Delivery) {
		delivered <- delivery
	})

	privateEvent := func(id, body string) channel.Event {
		event := eventMessage(id, body)
		event.Conversation = channel.Conversation{
			ChannelID: "wechat:default", ID: "wxid_stranger", ChatType: channel.ChatPrivate,
		}
		event.Sender = channel.Actor{ChannelID: "wechat:default", ID: "wxid_stranger", Name: "陌生人"}
		return event
	}
	if err := env.engine.SubmitEvent(privateEvent("private-1", "echo 你好")); err != nil {
		t.Fatal(err)
	}
	waitForMessage(t, env.store, "private-1")
	select {
	case delivery := <-delivered:
		t.Fatalf("private stranger reached plugins: %+v", delivery)
	case <-time.After(150 * time.Millisecond):
	}

	env2 := newTestEnv(t)
	status2 := channelstatus.New()
	status2.SetAccount("wechat:default", channel.Account{ID: "wxid_bot"})
	env2.engine.SetChannelStatus(status2)
	table2 := dispatch.NewTable()
	if err := table2.Register(dispatch.Registration{PluginID: "echo", Trigger: "echo"}); err != nil {
		t.Fatal(err)
	}
	env2.engine.SetTriggerTable(table2)
	if err := env2.store.SetSetting(context.Background(),
		"channel.wechat:default.owner", "wechat:default/wxid_owner"); err != nil {
		t.Fatal(err)
	}
	delivered2 := make(chan dispatch.Delivery, 1)
	env2.engine.SetPluginDispatcher(func(_ context.Context, delivery dispatch.Delivery) {
		delivered2 <- delivery
	})
	ownerEvent := privateEvent("private-2", "echo 你好")
	ownerEvent.Conversation.ID = "wxid_owner"
	ownerEvent.Sender = channel.Actor{ChannelID: "wechat:default", ID: "wxid_owner", Name: "主人"}
	if err := env2.engine.SubmitEvent(ownerEvent); err != nil {
		t.Fatal(err)
	}
	select {
	case delivery := <-delivered2:
		if delivery.TriggeredPlugin != "echo" || delivery.Body != "echo 你好" {
			t.Fatalf("owner delivery = %+v", delivery)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("owner private message was not delivered")
	}
}

func TestBotCommandSkipsPluginDelivery(t *testing.T) {
	env := newTestEnv(t)
	status := channelstatus.New()
	status.SetAccount("wechat:default", channel.Account{ID: "wxid_bot"})
	env.engine.SetChannelStatus(status)
	table := dispatch.NewTable()
	env.engine.SetTriggerTable(table)

	if err := env.store.SetSetting(context.Background(),
		"channel.wechat:default.owner", "wechat:default/wxid_owner"); err != nil {
		t.Fatal(err)
	}

	delivered := make(chan dispatch.Delivery, 1)
	env.engine.SetPluginDispatcher(func(_ context.Context, delivery dispatch.Delivery) {
		delivered <- delivery
	})
	commands := make(chan dispatch.BotCommand, 1)
	env.engine.SetBotCommandHandler(func(_ context.Context, command dispatch.BotCommand) {
		commands <- command
	})

	event := eventMessage("bot-1", "/bot status")
	event.Sender.ID = "wxid_owner"
	if err := env.engine.SubmitEvent(event); err != nil {
		t.Fatal(err)
	}
	select {
	case command := <-commands:
		if command.Command != "status" || command.ConversationID != "wechat:default/room@chatroom" {
			t.Fatalf("command = %+v", command)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("bot command was not handled")
	}
	select {
	case delivery := <-delivered:
		t.Fatalf("bot command should not reach plugins: %+v", delivery)
	case <-time.After(100 * time.Millisecond):
	}
}
