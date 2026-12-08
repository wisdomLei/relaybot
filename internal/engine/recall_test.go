package engine

import (
	"context"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/dispatch"
)

func recallEvent(target, operator string) channel.Event {
	return channel.Event{
		ID:         "recall-" + target,
		ChannelID:  "wechat:default",
		Type:       channel.EventMessageRecalled,
		OccurredAt: time.Now(),
		Conversation: channel.Conversation{
			ChannelID: "wechat:default", ID: "room@chatroom", ChatType: channel.ChatGroup,
		},
		Sender: channel.Actor{ChannelID: "wechat:default", ID: operator, Name: "管理员"},
		Recall: &channel.RecallNotice{
			Message:  channel.MessageRef{ChannelID: "wechat:default", ID: target},
			Sender:   channel.Actor{ChannelID: "wechat:default", ID: "wxid_user", Name: "张三"},
			Operator: channel.Actor{ChannelID: "wechat:default", ID: operator, Name: "管理员"},
			Reason:   "撤回测试",
		},
	}
}

func TestRecallMarksMessageAndNotifiesPlugins(t *testing.T) {
	env := newTestEnv(t)
	recalled := make(chan dispatch.RecallDelivery, 1)
	env.engine.SetRecallDispatcher(func(_ context.Context, delivery dispatch.RecallDelivery) {
		recalled <- delivery
	})
	if err := env.engine.SubmitEvent(eventMessage("recall-1", "会被撤回")); err != nil {
		t.Fatal(err)
	}
	message := waitForMessage(t, env.store, "recall-1")
	if err := env.engine.SubmitEvent(recallEvent("recall-1", "wxid_operator")); err != nil {
		t.Fatal(err)
	}
	select {
	case delivery := <-recalled:
		if delivery.MessageID != message.ID || delivery.ExternalID != "recall-1" {
			t.Fatalf("recall delivery = %+v", delivery)
		}
		if delivery.Conversation.ID != "wechat:default/room@chatroom" ||
			delivery.Conversation.ChatType != channel.ChatGroup {
			t.Fatalf("recall conversation = %+v", delivery.Conversation)
		}
		if delivery.Sender.ID != "wechat:default/wxid_user" ||
			delivery.Operator.ID != "wechat:default/wxid_operator" {
			t.Fatalf("recall actors = %+v / %+v", delivery.Sender, delivery.Operator)
		}
		if delivery.Reason != "撤回测试" {
			t.Fatalf("recall reason = %q", delivery.Reason)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("recall was not delivered to plugins")
	}

	stored, found, err := env.store.MessageByID(context.Background(), message.ID, "wechat:default")
	if err != nil || !found {
		t.Fatalf("stored message = %+v, %v, %v", stored, found, err)
	}
	if !stored.Recalled || stored.Body != "会被撤回" {
		t.Fatalf("stored recall state = %+v", stored)
	}

	// Replaying the same recall must not notify twice.
	if err := env.engine.SubmitEvent(recallEvent("recall-1", "wxid_operator")); err != nil {
		t.Fatal(err)
	}
	select {
	case duplicate := <-recalled:
		t.Fatalf("duplicate recall notified plugins: %+v", duplicate)
	case <-time.After(150 * time.Millisecond):
	}
}

func TestRecallBeforeMessageNotifiesAfterIngest(t *testing.T) {
	env := newTestEnv(t)
	recalled := make(chan dispatch.RecallDelivery, 1)
	env.engine.SetRecallDispatcher(func(_ context.Context, delivery dispatch.RecallDelivery) {
		recalled <- delivery
	})
	if err := env.engine.SubmitEvent(recallEvent("late-1", "wxid_operator")); err != nil {
		t.Fatal(err)
	}
	select {
	case delivery := <-recalled:
		t.Fatalf("recall notified before the message existed: %+v", delivery)
	case <-time.After(100 * time.Millisecond):
	}

	if err := env.engine.SubmitEvent(eventMessage("late-1", "迟到")); err != nil {
		t.Fatal(err)
	}
	message := waitForMessage(t, env.store, "late-1")
	select {
	case delivery := <-recalled:
		if delivery.MessageID != message.ID || delivery.ExternalID != "late-1" {
			t.Fatalf("pending recall delivery = %+v", delivery)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("pending recall was not delivered after ingest")
	}
	stored, found, err := env.store.MessageByID(context.Background(), message.ID, "wechat:default")
	if err != nil || !found {
		t.Fatalf("stored message = %+v, %v, %v", stored, found, err)
	}
	if !stored.Recalled {
		t.Fatalf("pending recall was not persisted: %+v", stored)
	}
}
