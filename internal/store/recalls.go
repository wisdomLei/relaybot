package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
)

// RecallOutcome reports what MarkMessageRecalled did. Pending is true when the
// recall arrived before its message.created event; the next SaveMessage for the
// same platform id applies it inside the same transaction.
type RecallOutcome struct {
	Message domain.Message
	Found   bool
	Changed bool
	Pending bool
}

// MarkMessageRecalled records one adapter-reported recall by platform message
// id. It never deletes content: the row keeps its body and gains recall
// metadata. Repeated notices are idempotent.
func (s *Store) MarkMessageRecalled(ctx context.Context, channelID, externalID string,
	at time.Time, operator, reason string) (RecallOutcome, error) {
	var outcome RecallOutcome
	channelID = strings.TrimSpace(channelID)
	externalID = strings.TrimSpace(externalID)
	if channelID == "" || externalID == "" {
		return outcome, errors.New("recall target is empty")
	}
	if at.IsZero() {
		at = time.Now()
	}
	recalledAt := formatTime(at)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return outcome, err
	}
	defer func() { _ = tx.Rollback() }()

	result, err := tx.ExecContext(ctx, `
		UPDATE messages SET recalled=1, recalled_at=?, recalled_by=?, recall_reason=?
		WHERE channel_id=? AND external_id=? AND recalled=0`,
		recalledAt, operator, reason, channelID, externalID)
	if err != nil {
		return outcome, fmt.Errorf("mark message recalled: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return outcome, err
	}
	var id int64
	if affected > 0 {
		outcome.Changed = true
		err = tx.QueryRowContext(ctx, `
			SELECT id FROM messages WHERE channel_id=? AND external_id=? LIMIT 1`,
			channelID, externalID).Scan(&id)
	} else {
		err = tx.QueryRowContext(ctx, `
			SELECT id FROM messages WHERE channel_id=? AND external_id=? LIMIT 1`,
			channelID, externalID).Scan(&id)
		if errors.Is(err, sql.ErrNoRows) {
			if _, insertErr := tx.ExecContext(ctx, `
				INSERT OR IGNORE INTO pending_message_recalls(
					channel_id, external_id, recalled_at, recalled_by, recall_reason
				) VALUES (?, ?, ?, ?, ?)`,
				channelID, externalID, recalledAt, operator, reason); insertErr != nil {
				return outcome, fmt.Errorf("queue pending recall: %w", insertErr)
			}
			outcome.Pending = true
			err = nil
		}
	}
	if err != nil {
		return outcome, err
	}
	if err := tx.Commit(); err != nil {
		return outcome, err
	}
	if id == 0 {
		return outcome, nil
	}
	message, found, err := s.MessageByID(ctx, id, channelID)
	if err != nil {
		return outcome, err
	}
	outcome.Found = found
	outcome.Message = message
	return outcome, nil
}
