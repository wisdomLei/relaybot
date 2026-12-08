package store

import (
	"context"
	"testing"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
)

func TestMarkMessageRecalledKeepsContent(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	base := time.Now().Add(-time.Minute)
	id, inserted, err := st.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "msg-1",
		ConversationID: "wechat:default/room@chatroom",
		ChatType:       domain.ChatGroup,
		SenderID:       "wechat:default/wxid_user",
		Direction:      domain.DirectionInbound,
		Body:           "原消息内容",
		Timestamp:      base,
	})
	if err != nil || !inserted {
		t.Fatalf("save message = %d, %v, %v", id, inserted, err)
	}
	at := base.Add(10 * time.Second)
	outcome, err := st.MarkMessageRecalled(ctx, "wechat:default", "msg-1",
		at, "wechat:default/wxid_operator", "管理员撤回")
	if err != nil {
		t.Fatalf("mark recall: %v", err)
	}
	if !outcome.Found || !outcome.Changed || outcome.Pending {
		t.Fatalf("outcome = %+v", outcome)
	}
	if outcome.Message.ID != id || !outcome.Message.Recalled || outcome.Message.Body != "原消息内容" {
		t.Fatalf("recalled message = %+v", outcome.Message)
	}
	if outcome.Message.RecalledBy != "wechat:default/wxid_operator" ||
		outcome.Message.RecallReason != "管理员撤回" ||
		!outcome.Message.RecalledAt.Equal(at) {
		t.Fatalf("recall metadata = %+v", outcome.Message)
	}

	// A replay is idempotent and does not overwrite the first recall time.
	replay, err := st.MarkMessageRecalled(ctx, "wechat:default", "msg-1",
		at.Add(time.Minute), "wechat:default/wxid_other", "重复")
	if err != nil {
		t.Fatalf("replay recall: %v", err)
	}
	if !replay.Found || replay.Changed || replay.Pending {
		t.Fatalf("replay outcome = %+v", replay)
	}
	if !replay.Message.RecalledAt.Equal(at) || replay.Message.RecallReason != "管理员撤回" {
		t.Fatalf("replay overwrote recall metadata: %+v", replay.Message)
	}
}

func TestRecallBeforeMessageIsAppliedOnSave(t *testing.T) {
	ctx := context.Background()
	st := testStore(t)
	at := time.Now()
	outcome, err := st.MarkMessageRecalled(ctx, "wechat:default", "later-1",
		at, "wechat:default/wxid_operator", "先到")
	if err != nil {
		t.Fatalf("mark recall: %v", err)
	}
	if !outcome.Pending || outcome.Found || outcome.Changed {
		t.Fatalf("pending outcome = %+v", outcome)
	}
	var pending int
	if err := st.DB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pending_message_recalls
		WHERE channel_id=? AND external_id=?`, "wechat:default", "later-1").Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 1 {
		t.Fatalf("pending rows = %d, want 1", pending)
	}

	id, inserted, err := st.SaveMessage(ctx, domain.Message{
		ChannelID:      "wechat:default",
		ExternalID:     "later-1",
		ConversationID: "wechat:default/room@chatroom",
		ChatType:       domain.ChatGroup,
		SenderID:       "wechat:default/wxid_user",
		Direction:      domain.DirectionInbound,
		Body:           "迟到的消息",
		Timestamp:      at,
	})
	if err != nil || !inserted {
		t.Fatalf("save message = %d, %v, %v", id, inserted, err)
	}
	message, found, err := st.MessageByID(ctx, id, "wechat:default")
	if err != nil || !found {
		t.Fatalf("message by id = %+v, %v, %v", message, found, err)
	}
	if !message.Recalled || !message.RecalledAt.Equal(at) ||
		message.RecalledBy != "wechat:default/wxid_operator" ||
		message.RecallReason != "先到" || message.Body != "迟到的消息" {
		t.Fatalf("pending recall was not applied: %+v", message)
	}
	if err := st.DB().QueryRowContext(ctx, `
		SELECT COUNT(*) FROM pending_message_recalls
		WHERE channel_id=? AND external_id=?`, "wechat:default", "later-1").Scan(&pending); err != nil {
		t.Fatal(err)
	}
	if pending != 0 {
		t.Fatalf("pending rows after save = %d, want 0", pending)
	}
}

func TestMarkMessageRecalledRejectsEmptyTarget(t *testing.T) {
	st := testStore(t)
	if _, err := st.MarkMessageRecalled(context.Background(), "", "", time.Now(), "", ""); err == nil {
		t.Fatal("empty recall target was accepted")
	}
}
