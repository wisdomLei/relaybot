package engine

import (
	"context"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel"
	"github.com/wisdomLei/relaybot/internal/dispatch"
	"github.com/wisdomLei/relaybot/internal/domain"
)

const (
	pendingRecallTTL = 10 * time.Minute
	pendingRecallMax = 512
)

// pendingRecall is a recall notification that arrived before its message row.
// The store has already recorded the recall in pending_message_recalls; this
// in-memory copy exists only to notify plugin subscribers once the message
// arrives. It intentionally does not survive a restart.
type pendingRecall struct {
	event    channel.Event
	queuedAt time.Time
}

// recordRecall consumes one adapter message.recalled event. The original
// message row is never deleted; it is marked recalled and plugin observers that
// subscribed to message.recalled are notified.
func (e *Engine) recordRecall(event channel.Event) {
	notice := event.Recall
	if notice == nil {
		e.logger.Warn("recall event has no recall payload", "channel", event.ChannelID, "event", event.ID)
		return
	}
	externalID := strings.TrimSpace(notice.Message.ID)
	if externalID == "" {
		e.logger.Warn("recall event has no target message", "channel", event.ChannelID, "event", event.ID)
		return
	}
	if notice.Message.ChannelID != "" && notice.Message.ChannelID != event.ChannelID {
		e.logger.Warn("recall target belongs to another channel",
			"channel", event.ChannelID, "target", notice.Message.ChannelID, "event", event.ID)
		return
	}
	at := event.OccurredAt
	if at.IsZero() {
		at = time.Now()
	}
	operator := recallOperator(event)
	by := operator.ID
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	outcome, err := e.store.MarkMessageRecalled(ctx, string(event.ChannelID), externalID,
		at, by, notice.Reason)
	if err != nil {
		e.logger.Error("record message recall", "channel", event.ChannelID,
			"message", externalID, "error", err)
		_ = e.store.AddError(context.Background(), "engine",
			"record recall: "+err.Error(), externalID)
		return
	}
	switch {
	case outcome.Pending:
		e.queuePendingRecall(event)
		e.logger.Debug("recall arrived before message", "channel", event.ChannelID, "message", externalID)
	case outcome.Found && outcome.Changed:
		e.logger.Info("message recalled", "channel", event.ChannelID,
			"message", externalID, "host_id", outcome.Message.ID, "by", by)
		e.deliverRecallMessage(outcome.Message, event)
	case outcome.Found:
		e.logger.Debug("duplicate recall ignored", "channel", event.ChannelID, "message", externalID)
	}
}

func recallOperator(event channel.Event) channel.Actor {
	operator := event.Recall.Operator
	if strings.TrimSpace(operator.ID) == "" {
		operator = event.Sender
	}
	if strings.TrimSpace(operator.ID) == "" {
		return channel.Actor{}
	}
	operator.ChannelID = event.ChannelID
	operator.ID = scopedIdentity(event.ChannelID, operator.ID)
	return operator
}

func recallEventKey(id channel.ChannelID, externalID string) string {
	return string(id) + "\x00" + strings.TrimSpace(externalID)
}

func (e *Engine) queuePendingRecall(event channel.Event) {
	if event.Recall == nil || strings.TrimSpace(event.Recall.Message.ID) == "" {
		return
	}
	key := recallEventKey(event.ChannelID, event.Recall.Message.ID)
	now := time.Now()
	e.recallMu.Lock()
	defer e.recallMu.Unlock()
	if len(e.pendingRecalls) >= pendingRecallMax {
		for pendingKey, pending := range e.pendingRecalls {
			if now.Sub(pending.queuedAt) > pendingRecallTTL {
				delete(e.pendingRecalls, pendingKey)
			}
		}
	}
	if _, exists := e.pendingRecalls[key]; !exists {
		e.pendingRecalls[key] = pendingRecall{event: event, queuedAt: now}
	}
}

// flushPendingRecall notifies recall subscribers when the message a prior
// recall referred to has just been saved. It runs after ingest, including
// duplicate/self/empty paths where the row already exists but keep is false.
func (e *Engine) flushPendingRecall(message domain.Message, id int64) {
	key := recallEventKey(channel.ChannelID(message.ChannelID), message.ExternalID)
	e.recallMu.Lock()
	pending, ok := e.pendingRecalls[key]
	if ok {
		delete(e.pendingRecalls, key)
	}
	e.recallMu.Unlock()
	if !ok {
		return
	}
	message.ID = id
	message.Recalled = true
	e.deliverRecallMessage(message, pending.event)
}

func (e *Engine) deliverRecallMessage(message domain.Message, event channel.Event) {
	if e.deliverRecall == nil || event.Recall == nil {
		return
	}
	at := event.OccurredAt
	if at.IsZero() {
		at = time.Now()
	}
	delivery := dispatch.RecallDelivery{
		ChannelID: channel.ChannelID(message.ChannelID),
		Conversation: channel.Conversation{
			ChannelID: channel.ChannelID(message.ChannelID),
			ID:        message.ConversationID,
			ChatType:  channel.ChatType(message.ChatType),
			Name:      message.ConversationName,
		},
		MessageID:  message.ID,
		ExternalID: message.ExternalID,
		Sender: channel.Actor{
			ChannelID: channel.ChannelID(message.ChannelID),
			ID:        message.SenderID,
			Name:      message.SenderName,
		},
		Operator:   recallOperator(event),
		Reason:     event.Recall.Reason,
		OccurredAt: at,
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
		defer cancel()
		e.deliverRecall(ctx, delivery)
	}()
}
