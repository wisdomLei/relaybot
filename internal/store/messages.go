package store

import (
	"context"
	"database/sql"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wisdomLei/relaybot/internal/domain"
)

func (s *Store) SaveMessage(ctx context.Context, message domain.Message) (int64, bool, error) {
	message.ChannelID = strings.TrimSpace(message.ChannelID)
	message.ExternalID = strings.TrimSpace(message.ExternalID)
	message.EventID = strings.TrimSpace(message.EventID)
	// An adapter may report id=0 for a sent message. Zero is not an identity:
	// keeping it would make every later row collide with the first id=0
	// message.
	if message.ExternalID == "0" {
		message.ExternalID = ""
	}
	if message.ExternalID == "" {
		message.ExternalID = message.EventID
	}
	if message.ExternalID == "" {
		return 0, false, errors.New("message identity is empty")
	}
	if message.ChannelID == "" {
		message.ChannelID = "unknown"
	}
	if message.Timestamp.IsZero() {
		message.Timestamp = time.Now()
	}
	if message.CreatedAt.IsZero() {
		message.CreatedAt = time.Now()
	}
	if message.Direction == "" {
		message.Direction = domain.DirectionInbound
	}
	if message.ChatType == "" {
		message.ChatType = domain.ChatPrivate
	}
	if message.Kind == "" {
		message.Kind = "chat"
	}
	if message.MessageType == "" {
		message.MessageType = "text"
	}
	recalledAt := ""
	if message.Recalled && !message.RecalledAt.IsZero() {
		recalledAt = formatTime(message.RecalledAt)
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	now := nowText()
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO conversations(id, chat_type, title, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET chat_type=excluded.chat_type,
			title=CASE WHEN excluded.title<>'' THEN excluded.title ELSE conversations.title END,
			updated_at=excluded.updated_at`,
		message.ConversationID, message.ChatType, message.ConversationName, now, now); err != nil {
		return 0, false, fmt.Errorf("save conversation: %w", err)
	}
	if message.ChatType == domain.ChatGroup && strings.TrimSpace(message.ConversationName) != "" {
		// Persist the group display name in the same transaction as the message
		// so a console render never sees an ID-only conversation after a named
		// message was stored. The payload name is the group's nickname; a user
		// remark on the group must keep winning.
		roomID := message.RoomID
		if roomID == "" {
			roomID = message.ConversationID
		}
		if roomID != "" {
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO contacts(username, display_name, remark, nickname, kind, updated_at)
				VALUES (?, ?, '', ?, 'group', ?)
				ON CONFLICT(username) DO UPDATE SET
					display_name=CASE
						WHEN contacts.remark<>'' THEN contacts.remark
						WHEN excluded.nickname<>'' THEN excluded.nickname
						ELSE contacts.display_name END,
					nickname=CASE WHEN excluded.nickname<>'' THEN excluded.nickname ELSE contacts.nickname END,
					kind=CASE WHEN excluded.kind<>'' THEN excluded.kind ELSE contacts.kind END,
					updated_at=excluded.updated_at`,
				roomID, strings.TrimSpace(message.ConversationName), strings.TrimSpace(message.ConversationName), now); err != nil {
				return 0, false, fmt.Errorf("save group contact: %w", err)
			}
		}
	}
	if message.SenderID != "" && message.RoomID == "" {
		// A private chat's payload name is the contact's nickname. Group
		// messages carry the in-group alias instead, which belongs to
		// room_members and must never overwrite the contact's real name.
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO contacts(username, display_name, remark, nickname, kind, updated_at)
			VALUES (?, ?, '', ?, '', ?)
			ON CONFLICT(username) DO UPDATE SET
				display_name=CASE
					WHEN contacts.remark<>'' THEN contacts.remark
					WHEN excluded.nickname<>'' THEN excluded.nickname
					ELSE contacts.display_name END,
				nickname=CASE WHEN excluded.nickname<>'' THEN excluded.nickname ELSE contacts.nickname END,
				kind=CASE WHEN excluded.kind<>'' THEN excluded.kind ELSE contacts.kind END,
				updated_at=excluded.updated_at`,
			message.SenderID, message.SenderName, strings.TrimSpace(message.SenderName), now); err != nil {
			return 0, false, fmt.Errorf("save contact: %w", err)
		}
	}
	if message.RoomID != "" && message.SenderID != "" {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO room_members(room_id, username, display_name, updated_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(room_id, username) DO UPDATE SET
				display_name=CASE WHEN excluded.display_name<>'' THEN excluded.display_name ELSE room_members.display_name END,
				updated_at=excluded.updated_at`,
			message.RoomID, message.SenderID, message.SenderName, now); err != nil {
			return 0, false, fmt.Errorf("save room member: %w", err)
		}
	}
	result, err := tx.ExecContext(ctx, `
		INSERT OR IGNORE INTO messages(
			channel_id, external_id, event_id, conversation_id, chat_type, room_id,
			sender_id, sender_name, direction, kind, message_type, body, ai_text,
			segments_json, passthrough_json, restore_data, reply_to_id,
			mentions_json, quote_json,
			timestamp, mentioned, quoted_bot, quote_sender, quote_text, triggered_plugin,
			recalled, recalled_at, recalled_by, recall_reason,
			send_result, ignored, ignore_reason, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		message.ChannelID, message.ExternalID, message.EventID, message.ConversationID,
		message.ChatType, message.RoomID, message.SenderID, message.SenderName,
		message.Direction, message.Kind, message.MessageType, message.Body, message.AIText,
		message.SegmentsJSON, message.PassthroughJSON, message.RestoreData, message.ReplyToID,
		message.MentionsJSON, message.QuoteJSON,
		formatTime(message.Timestamp), boolInt(message.Mentioned), boolInt(message.QuotedBot),
		message.QuoteSender, message.QuoteText, message.TriggeredPlugin,
		boolInt(message.Recalled), recalledAt, message.RecalledBy, message.RecallReason,
		message.SendResult, boolInt(message.Ignored), message.IgnoreReason,
		formatTime(message.CreatedAt))
	if err != nil {
		return 0, false, fmt.Errorf("save message: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return 0, false, err
	}
	if affected == 0 {
		var id int64
		if err := tx.QueryRowContext(ctx, `SELECT id FROM messages WHERE
			channel_id=? AND external_id=? LIMIT 1`,
			message.ChannelID, message.ExternalID).Scan(&id); err != nil {
			return 0, false, err
		}
		if message.AIText != "" {
			// A row saved before the ai_text migration can be re-delivered by
			// the adapter. Fill the readable form without touching any other
			// field.
			if _, err := tx.ExecContext(ctx,
				`UPDATE messages SET ai_text=? WHERE id=? AND ai_text=''`,
				message.AIText, id); err != nil {
				return 0, false, err
			}
		}
		if err := applyPendingRecall(ctx, tx, message.ChannelID, message.ExternalID, id); err != nil {
			return 0, false, err
		}
		if err := tx.Commit(); err != nil {
			return 0, false, err
		}
		return id, false, nil
	}
	id, err := result.LastInsertId()
	if err != nil {
		return 0, false, err
	}
	if err := applyPendingRecall(ctx, tx, message.ChannelID, message.ExternalID, id); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// applyPendingRecall marks a just-inserted message recalled when a recall event
// arrived before its message.created event. It runs inside SaveMessage's write
// transaction; SQLite serialises the two paths, so either this sees the pending
// row or MarkMessageRecalled sees the message row.
func applyPendingRecall(ctx context.Context, tx *sql.Tx, channelID, externalID string, id int64) error {
	var recalledAt, recalledBy, reason string
	err := tx.QueryRowContext(ctx, `
		SELECT recalled_at, recalled_by, recall_reason FROM pending_message_recalls
		WHERE channel_id=? AND external_id=?`, channelID, externalID).
		Scan(&recalledAt, &recalledBy, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read pending recall: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		UPDATE messages SET recalled=1, recalled_at=?, recalled_by=?, recall_reason=?
		WHERE id=? AND recalled=0`, recalledAt, recalledBy, reason, id); err != nil {
		return fmt.Errorf("apply pending recall: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM pending_message_recalls WHERE channel_id=? AND external_id=?`,
		channelID, externalID); err != nil {
		return fmt.Errorf("clear pending recall: %w", err)
	}
	return nil
}

func (s *Store) MarkIgnored(ctx context.Context, id int64, reason string) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE messages SET ignored=1, ignore_reason=? WHERE id=?",
		reason, id)
	return err
}

func (s *Store) SetSendResult(ctx context.Context, id int64, result string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE messages SET send_result=? WHERE id=?", result, id)
	return err
}

// SetTriggeredPlugin records which plugin a message triggered. It is the only
// dispatch metadata persisted on the message; trigger name, args and errors go
// to logs.
func (s *Store) SetTriggeredPlugin(ctx context.Context, id int64, plugin string) error {
	_, err := s.db.ExecContext(ctx, "UPDATE messages SET triggered_plugin=? WHERE id=?", plugin, id)
	return err
}

func (s *Store) RecentContext(ctx context.Context, conversationID string, limit int) ([]domain.ContextMessage, error) {
	return s.recentContext(ctx, conversationID, limit, 0)
}

// RecentContextBefore is RecentContext without the row beforeID and anything
// persisted after it. Messages are now ingested before the per-conversation
// lock, so a message that arrives during a slow turn already has a row; the
// running turn must not read it, or it would answer it twice.
func (s *Store) RecentContextBefore(ctx context.Context, conversationID string, limit int, beforeID int64) ([]domain.ContextMessage, error) {
	return s.recentContext(ctx, conversationID, limit, beforeID)
}

func (s *Store) recentContext(ctx context.Context, conversationID string, limit int, beforeID int64) ([]domain.ContextMessage, error) {
	limit = normalizeLimit(limit, 100, 200)
	// ai_text is the readable form for the AI. Old text rows have an empty
	// ai_text and fall back to body; old non-text rows have no readable form,
	// so they select as '' and are skipped below instead of leaking raw XML.
	// Type 51 is read/status sync and never belongs in a prompt.
	query := `
		SELECT sender_id, sender_name, direction,
		       CASE WHEN ai_text<>'' THEN ai_text WHEN message_type='text' THEN body ELSE '' END,
		       message_type, timestamp
		FROM messages
		WHERE conversation_id=?`
	args := []any{conversationID}
	if beforeID > 0 {
		query += " AND id < ?"
		args = append(args, beforeID)
	}
	query += ` ORDER BY timestamp DESC, id DESC LIMIT ?`
	args = append(args, limit)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.ContextMessage, 0, limit)
	for rows.Next() {
		var item domain.ContextMessage
		var messageType, timestamp string
		if err := rows.Scan(&item.SenderID, &item.SenderName, &item.Direction, &item.Text, &messageType, &timestamp); err != nil {
			return nil, err
		}
		if messageType != "text" && item.Text == "" {
			// Rows written before the ai_text migration have no readable form.
			// Give them a type-level placeholder instead of dropping them or
			// leaking their raw XML body.
			item.Text = LegacyMessagePlaceholder(messageType)
		}
		if item.Text == "" {
			continue
		}
		item.Timestamp = parseTime(timestamp)
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for left, right := 0, len(result)-1; left < right; left, right = left+1, right-1 {
		result[left], result[right] = result[right], result[left]
	}
	return result, nil
}

// ListMessagesAscending returns one page in time order. It exists for the daily
// memory job, which must be able to walk an entire day without a fixed daily
// message cap; SearchMessages deliberately returns newest first.
func (s *Store) ListMessagesAscending(ctx context.Context, filter domain.MessageFilter) ([]domain.Message, error) {
	where, args := s.messageWhere(filter)
	if clause, cursorArgs := cursorWhere(filter.Cursor, true); clause != "" {
		where += " AND " + clause
		args = append(args, cursorArgs...)
	}
	limit := normalizeLimit(filter.Limit, 200, 2000)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	query := `
		SELECT m.id, m.channel_id, m.external_id, m.event_id, m.conversation_id, m.chat_type, m.room_id,
		       m.sender_id,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), ''),
		       m.direction, m.kind, m.message_type, m.body, m.ai_text, m.segments_json,
		       m.passthrough_json, m.mentions_json, m.quote_json, m.restore_data, m.reply_to_id, m.timestamp,
		       m.mentioned, m.quoted_bot, m.quote_sender, m.quote_text, m.triggered_plugin,
		       m.recalled, m.recalled_at, m.recalled_by, m.recall_reason,
		       m.send_result, m.ignored, m.ignore_reason, m.created_at,
		       COALESCE(NULLIF(conv.title,''), NULLIF(gc.remark,''), NULLIF(gc.nickname,''),
		                NULLIF(gc.display_name,''), '') AS conversation_name
		FROM messages m
		LEFT JOIN contacts c ON c.username = m.sender_id
		LEFT JOIN room_members rm ON rm.room_id = m.room_id AND rm.username = m.sender_id
		LEFT JOIN conversations conv ON conv.id = m.conversation_id
		LEFT JOIN contacts gc ON gc.username = m.conversation_id
		` + where + `
		ORDER BY m.timestamp ASC, m.id ASC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Message, 0, limit)
	for rows.Next() {
		item, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) SearchMessages(ctx context.Context, filter domain.MessageFilter) ([]domain.Message, error) {
	where, args := s.messageWhere(filter)
	if clause, cursorArgs := cursorWhere(filter.Cursor, false); clause != "" {
		where += " AND " + clause
		args = append(args, cursorArgs...)
	}
	limit := normalizeLimit(filter.Limit, 100, 2000)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	query := `
		SELECT m.id, m.channel_id, m.external_id, m.event_id, m.conversation_id, m.chat_type, m.room_id,
		       m.sender_id,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), ''),
		       m.direction, m.kind, m.message_type, m.body, m.ai_text, m.segments_json,
		       m.passthrough_json, m.mentions_json, m.quote_json, m.restore_data, m.reply_to_id, m.timestamp,
		       m.mentioned, m.quoted_bot, m.quote_sender, m.quote_text, m.triggered_plugin,
		       m.recalled, m.recalled_at, m.recalled_by, m.recall_reason,
		       m.send_result, m.ignored, m.ignore_reason, m.created_at,
		       COALESCE(NULLIF(conv.title,''), NULLIF(gc.remark,''), NULLIF(gc.nickname,''),
		                NULLIF(gc.display_name,''), '') AS conversation_name
		FROM messages m
		LEFT JOIN contacts c ON c.username = m.sender_id
		LEFT JOIN room_members rm ON rm.room_id = m.room_id AND rm.username = m.sender_id
		LEFT JOIN conversations conv ON conv.id = m.conversation_id
		LEFT JOIN contacts gc ON gc.username = m.conversation_id
		` + where + `
		ORDER BY m.timestamp DESC, m.id DESC LIMIT ? OFFSET ?`
	args = append(args, limit, offset)
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make([]domain.Message, 0, limit)
	for rows.Next() {
		item, err := scanMessage(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// MessageByID loads one message inside a channel. Plugin-visible history is
// always channel-scoped, so both the row id and channel must match.
func (s *Store) MessageByID(ctx context.Context, id int64, channelID string) (domain.Message, bool, error) {
	var item domain.Message
	row := s.db.QueryRowContext(ctx, `
		SELECT m.id, m.channel_id, m.external_id, m.event_id, m.conversation_id, m.chat_type, m.room_id,
		       m.sender_id,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), ''),
		       m.direction, m.kind, m.message_type, m.body, m.ai_text, m.segments_json,
		       m.passthrough_json, m.mentions_json, m.quote_json, m.restore_data, m.reply_to_id, m.timestamp,
		       m.mentioned, m.quoted_bot, m.quote_sender, m.quote_text, m.triggered_plugin,
		       m.recalled, m.recalled_at, m.recalled_by, m.recall_reason,
		       m.send_result, m.ignored, m.ignore_reason, m.created_at,
		       COALESCE(NULLIF(conv.title,''), NULLIF(gc.remark,''), NULLIF(gc.nickname,''),
		                NULLIF(gc.display_name,''), '') AS conversation_name
		FROM messages m
		LEFT JOIN contacts c ON c.username = m.sender_id
		LEFT JOIN room_members rm ON rm.room_id = m.room_id AND rm.username = m.sender_id
		LEFT JOIN conversations conv ON conv.id = m.conversation_id
		LEFT JOIN contacts gc ON gc.username = m.conversation_id
		WHERE m.id=? AND m.channel_id=?`, id, channelID)
	item, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return item, false, nil
	}
	return item, err == nil, err
}

// MessageByExternalID loads one message by the adapter's platform id inside a
// channel. Quote references carry that id, so this is how the host finds the
// stored original message a reply points at (for example to backfill a quote's
// media). Identity is unique per channel, but LIMIT 1 keeps the lookup stable
// even on a database written before the unique index existed.
func (s *Store) MessageByExternalID(ctx context.Context, channelID, externalID string) (domain.Message, bool, error) {
	externalID = strings.TrimSpace(externalID)
	if externalID == "" {
		return domain.Message{}, false, nil
	}
	var item domain.Message
	row := s.db.QueryRowContext(ctx, `
		SELECT m.id, m.channel_id, m.external_id, m.event_id, m.conversation_id, m.chat_type, m.room_id,
		       m.sender_id,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), ''),
		       m.direction, m.kind, m.message_type, m.body, m.ai_text, m.segments_json,
		       m.passthrough_json, m.mentions_json, m.quote_json, m.restore_data, m.reply_to_id, m.timestamp,
		       m.mentioned, m.quoted_bot, m.quote_sender, m.quote_text, m.triggered_plugin,
		       m.recalled, m.recalled_at, m.recalled_by, m.recall_reason,
		       m.send_result, m.ignored, m.ignore_reason, m.created_at,
		       COALESCE(NULLIF(conv.title,''), NULLIF(gc.remark,''), NULLIF(gc.nickname,''),
		                NULLIF(gc.display_name,''), '') AS conversation_name
		FROM messages m
		LEFT JOIN contacts c ON c.username = m.sender_id
		LEFT JOIN room_members rm ON rm.room_id = m.room_id AND rm.username = m.sender_id
		LEFT JOIN conversations conv ON conv.id = m.conversation_id
		LEFT JOIN contacts gc ON gc.username = m.conversation_id
		WHERE m.channel_id=? AND m.external_id=? LIMIT 1`, channelID, externalID)
	item, err := scanMessage(row)
	if errors.Is(err, sql.ErrNoRows) {
		return item, false, nil
	}
	return item, err == nil, err
}

func (s *Store) ExportMessagesCSV(ctx context.Context, filter domain.MessageFilter, writer io.Writer) error {
	where, args := s.messageWhere(filter)
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.conversation_id,
		       COALESCE(NULLIF(conv.title,''), NULLIF(gc.remark,''), NULLIF(gc.nickname,''),
		                NULLIF(gc.display_name,''), ''),
		       m.chat_type, m.room_id, m.sender_id,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), ''),
		       m.direction, m.message_type, m.body, m.timestamp, m.mentioned, m.quoted_bot,
		       m.recalled, m.recalled_at, m.recalled_by, m.recall_reason,
		       m.ignored, m.ignore_reason
		FROM messages m
		LEFT JOIN contacts c ON c.username = m.sender_id
		LEFT JOIN room_members rm ON rm.room_id = m.room_id AND rm.username = m.sender_id
		LEFT JOIN conversations conv ON conv.id = m.conversation_id
		LEFT JOIN contacts gc ON gc.username = m.conversation_id
		`+where+` ORDER BY m.timestamp ASC, m.id ASC`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	csvWriter := csv.NewWriter(writer)
	if err := csvWriter.Write([]string{
		"id", "conversation_id", "conversation_name", "chat_type", "room_id", "sender_id", "sender_name",
		"direction", "message_type", "body", "timestamp", "mentioned", "quoted_bot",
		"recalled", "recalled_at", "recalled_by", "recall_reason", "ignored", "ignore_reason",
	}); err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var conversationID, conversationName, chatType, roomID, senderID, senderName, direction string
		var messageType, body, timestamp, recalledAt, recalledBy, recallReason, ignoreReason string
		var mentioned, quotedBot, recalled, ignored int
		if err := rows.Scan(&id, &conversationID, &conversationName, &chatType, &roomID, &senderID,
			&senderName, &direction, &messageType, &body, &timestamp,
			&mentioned, &quotedBot, &recalled, &recalledAt, &recalledBy, &recallReason,
			&ignored, &ignoreReason); err != nil {
			return err
		}
		if err := csvWriter.Write([]string{
			strconv.FormatInt(id, 10), conversationID, conversationName, chatType, roomID, senderID,
			senderName, direction, messageType, body, timestamp,
			strconv.Itoa(mentioned), strconv.Itoa(quotedBot),
			strconv.Itoa(recalled), recalledAt, recalledBy, recallReason,
			strconv.Itoa(ignored), ignoreReason,
		}); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	csvWriter.Flush()
	return csvWriter.Error()
}

// messageWhere builds the shared WHERE clause. Types and SenderIDs are already
// trimmed, de-duplicated and capped by the caller (pluginruntime for plugins);
// the store only renders them as an IN list. The cursor is not included:
// descending and ascending readers append their own comparison.
func (s *Store) messageWhere(filter domain.MessageFilter) (string, []any) {
	conditions := []string{"1=1"}
	args := make([]any, 0, 8)
	if filter.ChannelID != "" {
		conditions = append(conditions, "m.channel_id = ?")
		args = append(args, filter.ChannelID)
	}
	if filter.ConversationID != "" {
		if filter.ConversationIDExact {
			// A plugin names one stored conversation. Matching display names
			// here would return rows from another conversation in the same
			// channel whose name happens to contain the requested identity.
			conditions = append(conditions, "m.conversation_id = ?")
			args = append(args, filter.ConversationID)
		} else {
			// The filter box accepts both a raw conversation ID and a display name.
			conditions = append(conditions, `(m.conversation_id = ? OR COALESCE(NULLIF(conv.title,''), NULLIF(gc.remark,''), NULLIF(gc.nickname,''), NULLIF(gc.display_name,''), '') LIKE ? ESCAPE '\')`)
			args = append(args, filter.ConversationID, "%"+likeEscape(filter.ConversationID)+"%")
		}
	}
	if filter.SenderID != "" {
		conditions = append(conditions, `(m.sender_id = ? OR COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''), NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), '') LIKE ? ESCAPE '\')`)
		args = append(args, filter.SenderID, "%"+likeEscape(filter.SenderID)+"%")
	}
	if len(filter.Types) > 0 {
		conditions = append(conditions, "m.message_type IN ("+placeholders(len(filter.Types))+")")
		for _, value := range filter.Types {
			args = append(args, value)
		}
	}
	if len(filter.SenderIDs) > 0 {
		conditions = append(conditions, "m.sender_id IN ("+placeholders(len(filter.SenderIDs))+")")
		for _, value := range filter.SenderIDs {
			args = append(args, value)
		}
	}
	if filter.ExcludeRecalled {
		conditions = append(conditions, "m.recalled=0")
	}
	if filter.ExcludeSystem {
		conditions = append(conditions, "m.message_type<>'system'")
	}
	if query := strings.TrimSpace(filter.Query); query != "" {
		if utf8.RuneCountInString(query) >= 3 && s.ftsReady.Load() {
			// The whole string is one quoted phrase, so FTS operators in the
			// input stay literal. With the trigram tokenizer the phrase is a
			// substring match over body and ai_text.
			conditions = append(conditions,
				"m.id IN (SELECT rowid FROM messages_fts WHERE messages_fts MATCH ?)")
			args = append(args, ftsPhrase(query))
		} else {
			// Short queries cannot be served by a trigram index, and an
			// unfinished backfill would silently miss historical rows. Both fall
			// back to a literal LIKE over the same two columns.
			pattern := "%" + likeEscape(query) + "%"
			conditions = append(conditions,
				`(m.body LIKE ? ESCAPE '\' OR m.ai_text LIKE ? ESCAPE '\')`)
			args = append(args, pattern, pattern)
		}
	}
	if !filter.From.IsZero() {
		conditions = append(conditions, "timestamp>=?")
		args = append(args, formatTime(filter.From))
	}
	if !filter.To.IsZero() {
		conditions = append(conditions, "timestamp<=?")
		args = append(args, formatTime(filter.To))
	}
	return "WHERE " + strings.Join(conditions, " AND "), args
}

// cursorWhere renders the keyset comparison for one direction. A cursor missing
// either half is ignored rather than producing a window from an unset position.
func cursorWhere(cursor *domain.MessageCursor, ascending bool) (string, []any) {
	if cursor == nil || cursor.Timestamp.IsZero() || cursor.ID <= 0 {
		return "", nil
	}
	stamp := formatTime(cursor.Timestamp)
	if ascending {
		return "(m.timestamp > ? OR (m.timestamp = ? AND m.id > ?))",
			[]any{stamp, stamp, cursor.ID}
	}
	return "(m.timestamp < ? OR (m.timestamp = ? AND m.id < ?))",
		[]any{stamp, stamp, cursor.ID}
}

// ftsPhrase wraps a user string as one FTS5 phrase. Doubling embedded quotes
// keeps the input literal: *, -, : and friends never become query syntax.
func ftsPhrase(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func likeEscape(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

// CountMessages returns the number of rows a SearchMessages query would match,
// so the page can size its pager without loading every row.
func (s *Store) CountMessages(ctx context.Context, filter domain.MessageFilter) (int, error) {
	// A pager count must not shrink when the caller pages with a cursor, so the
	// cursor is deliberately ignored here.
	filter.Cursor = nil
	where, args := s.messageWhere(filter)
	var total int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM messages m
		LEFT JOIN contacts c ON c.username = m.sender_id
		LEFT JOIN room_members rm ON rm.room_id = m.room_id AND rm.username = m.sender_id
		LEFT JOIN conversations conv ON conv.id = m.conversation_id
		LEFT JOIN contacts gc ON gc.username = m.conversation_id
		`+where, args...).Scan(&total)
	return total, err
}

// ParticipantOption is one entry of the message page pickers.
type ParticipantOption struct {
	ID    string
	Name  string
	Kind  string
	Extra string
}

// MessageConversationOptions lists conversations with their resolved display
// names for the "conversation" picker.
func (s *Store) MessageConversationOptions(ctx context.Context, limit int) ([]ParticipantOption, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id, c.chat_type,
		       COALESCE(NULLIF(c.title,''), NULLIF(ct.remark,''), NULLIF(ct.nickname,''),
		                NULLIF(ct.display_name,''), '')
		FROM conversations c
		LEFT JOIN contacts ct ON ct.username = c.id
		ORDER BY c.updated_at DESC, c.id LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ParticipantOption
	for rows.Next() {
		var item ParticipantOption
		if err := rows.Scan(&item.ID, &item.Kind, &item.Name); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// ContactOptions lists known contacts with their preferred display name. It
// feeds the member picker on the permissions page, where the operator may need
// to grant a role before that member ever spoke in the group.
func (s *Store) ContactOptions(ctx context.Context, limit int) ([]ParticipantOption, error) {
	if limit <= 0 {
		limit = 1000
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT username,
		       COALESCE(NULLIF(remark,''), NULLIF(nickname,''), NULLIF(display_name,''), '')
		FROM contacts
		WHERE username <> ''
		ORDER BY updated_at DESC, username
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ParticipantOption
	for rows.Next() {
		var item ParticipantOption
		if err := rows.Scan(&item.ID, &item.Name); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// MessageSenderOptions lists senders that actually appear in stored messages.
func (s *Store) MessageSenderOptions(ctx context.Context, limit int) ([]ParticipantOption, error) {
	if limit <= 0 {
		limit = 500
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.sender_id,
		       COALESCE(NULLIF(MAX(ct.remark),''), NULLIF(MAX(ct.nickname),''),
		                NULLIF(MAX(ct.display_name),''), NULLIF(MAX(m.sender_name),''), '')
		FROM messages m
		LEFT JOIN contacts ct ON ct.username = m.sender_id
		WHERE m.sender_id <> ''
		GROUP BY m.sender_id
		ORDER BY MAX(m.timestamp) DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []ParticipantOption
	for rows.Next() {
		var item ParticipantOption
		if err := rows.Scan(&item.ID, &item.Name); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// rowScanner is satisfied by both *sql.Row and *sql.Rows.
type rowScanner interface {
	Scan(dest ...any) error
}

func scanMessage(rows rowScanner) (domain.Message, error) {
	var item domain.Message
	var timestamp, recalledAt, createdAt string
	var mentioned, quotedBot, recalled, ignored int
	err := rows.Scan(
		&item.ID, &item.ChannelID, &item.ExternalID, &item.EventID, &item.ConversationID,
		&item.ChatType, &item.RoomID, &item.SenderID, &item.SenderName, &item.Direction,
		&item.Kind, &item.MessageType, &item.Body, &item.AIText, &item.SegmentsJSON,
		&item.PassthroughJSON, &item.MentionsJSON, &item.QuoteJSON, &item.RestoreData, &item.ReplyToID, &timestamp, &mentioned,
		&quotedBot, &item.QuoteSender, &item.QuoteText, &item.TriggeredPlugin,
		&recalled, &recalledAt, &item.RecalledBy, &item.RecallReason,
		&item.SendResult, &ignored, &item.IgnoreReason, &createdAt, &item.ConversationName,
	)
	if err != nil {
		return item, err
	}
	item.Timestamp = parseTime(timestamp)
	item.RecalledAt = parseTime(recalledAt)
	item.CreatedAt = parseTime(createdAt)
	item.Mentioned = scanBool(mentioned)
	item.QuotedBot = scanBool(quotedBot)
	item.Recalled = scanBool(recalled)
	item.Ignored = scanBool(ignored)
	return item, nil
}

func (s *Store) Stats(ctx context.Context) (domain.Stats, error) {
	var stats domain.Stats
	queries := []struct {
		query string
		value *int64
	}{
		{"SELECT COUNT(*) FROM messages", &stats.TotalMessages},
		{"SELECT COUNT(*) FROM messages WHERE direction='inbound'", &stats.Inbound},
		{"SELECT COUNT(*) FROM messages WHERE direction='outbound'", &stats.Outbound},
		{"SELECT COUNT(*) FROM messages WHERE ignored=1", &stats.Ignored},
		{"SELECT COUNT(*) FROM conversations", &stats.Conversations},
		{"SELECT COUNT(*) FROM contacts", &stats.Contacts},
	}
	for _, entry := range queries {
		if err := s.db.QueryRowContext(ctx, entry.query).Scan(entry.value); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

func (s *Store) GetConversation(ctx context.Context, id string) (domain.Conversation, bool, error) {
	var conversation domain.Conversation
	err := s.db.QueryRowContext(ctx,
		"SELECT id, chat_type, title FROM conversations WHERE id=?", id).
		Scan(&conversation.ID, &conversation.ChatType, &conversation.Title)
	if errors.Is(err, sql.ErrNoRows) {
		return conversation, false, nil
	}
	return conversation, err == nil, err
}

func (s *Store) ListConversations(ctx context.Context) ([]domain.Conversation, error) {
	return s.listConversations(ctx, "")
}

func (s *Store) ListGroupConversations(ctx context.Context) ([]domain.Conversation, error) {
	return s.listConversations(ctx, "group")
}

func (s *Store) listConversations(ctx context.Context, chatType string) ([]domain.Conversation, error) {
	query := `SELECT id, chat_type, title FROM conversations`
	args := []any(nil)
	if chatType != "" {
		query += ` WHERE chat_type=?`
		args = append(args, chatType)
	}
	query += ` ORDER BY updated_at DESC`
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var conversations []domain.Conversation
	for rows.Next() {
		var item domain.Conversation
		if err := rows.Scan(&item.ID, &item.ChatType, &item.Title); err != nil {
			return nil, err
		}
		conversations = append(conversations, item)
	}
	return conversations, rows.Err()
}

func (s *Store) UpsertContact(ctx context.Context, username, name, kind string) error {
	return s.UpsertContactDetails(ctx, username, name, kind, "")
}

func (s *Store) UpsertContactDetails(ctx context.Context, username, name, kind, remark string) error {
	if username == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO contacts(username, display_name, remark, kind, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(username) DO UPDATE SET
			display_name=CASE WHEN excluded.display_name<>'' THEN excluded.display_name ELSE contacts.display_name END,
			remark=CASE WHEN excluded.remark<>'' THEN excluded.remark ELSE contacts.remark END,
			kind=CASE WHEN excluded.kind<>'' THEN excluded.kind ELSE contacts.kind END,
			updated_at=excluded.updated_at`,
		username, name, remark, kind, nowText())
	return err
}

func (s *Store) Contact(ctx context.Context, username string) (string, string, bool, error) {
	var name, kind string
	err := s.db.QueryRowContext(ctx,
		"SELECT display_name, kind FROM contacts WHERE username=?", username).Scan(&name, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return name, kind, err == nil, err
}

// UpsertContactProfile stores Core's contact record without conflating the
// three names: nickname is the account's real name, remark is the user's own
// label, and display_name is the effective name (remark first, then nickname).
func (s *Store) UpsertContactProfile(ctx context.Context, username, nickname, remark, kind string) error {
	username = strings.TrimSpace(username)
	if username == "" {
		return nil
	}
	nickname = strings.TrimSpace(nickname)
	remark = strings.TrimSpace(remark)
	display := remark
	if display == "" {
		display = nickname
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO contacts(username, display_name, remark, nickname, kind, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(username) DO UPDATE SET
			display_name=CASE
				WHEN excluded.remark<>'' THEN excluded.remark
				WHEN contacts.remark<>'' THEN contacts.remark
				WHEN excluded.nickname<>'' THEN excluded.nickname
				WHEN contacts.nickname<>'' THEN contacts.nickname
				ELSE contacts.display_name END,
			remark=CASE WHEN excluded.remark<>'' THEN excluded.remark ELSE contacts.remark END,
			nickname=CASE WHEN excluded.nickname<>'' THEN excluded.nickname ELSE contacts.nickname END,
			kind=CASE WHEN excluded.kind<>'' THEN excluded.kind ELSE contacts.kind END,
			updated_at=excluded.updated_at`,
		username, display, remark, nickname, kind, nowText())
	return err
}

// ContactProfile returns the nickname and remark stored for a contact.
func (s *Store) ContactProfile(ctx context.Context, username string) (string, string, bool, error) {
	var nickname, remark string
	err := s.db.QueryRowContext(ctx,
		"SELECT nickname, remark FROM contacts WHERE username=?", username).Scan(&nickname, &remark)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", false, nil
	}
	return nickname, remark, err == nil, err
}

func (s *Store) ListRoomMembers(ctx context.Context, roomID string) ([]domain.Sender, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT username, display_name FROM room_members WHERE room_id=? ORDER BY username`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []domain.Sender
	for rows.Next() {
		var item domain.Sender
		if err := rows.Scan(&item.ID, &item.Name); err != nil {
			return nil, err
		}
		members = append(members, item)
	}
	return members, rows.Err()
}

// ListRoomMembersResolved returns members with the name to show inside the
// group: the user's remark first, then the in-group alias, then the real
// nickname, and finally the raw wxid.
func (s *Store) ListRoomMembersResolved(ctx context.Context, roomID string) ([]domain.Sender, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT rm.username,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), rm.username)
		FROM room_members rm
		LEFT JOIN contacts c ON c.username = rm.username
		WHERE rm.room_id=?
		ORDER BY rm.username`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []domain.Sender
	for rows.Next() {
		var item domain.Sender
		if err := rows.Scan(&item.ID, &item.Name); err != nil {
			return nil, err
		}
		members = append(members, item)
	}
	return members, rows.Err()
}

// RoomMemberAliases returns every member of a group with all names it may be
// known by, so the panel can search by nickname, remark or wxid even when it
// displays only one of them.
func (s *Store) RoomMemberAliases(ctx context.Context, roomID string) ([]domain.RoomMemberAlias, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT rm.username,
		       COALESCE(rm.display_name,''), COALESCE(rm.nickname,''),
		       COALESCE(c.nickname,''), COALESCE(c.remark,'')
		FROM room_members rm
		LEFT JOIN contacts c ON c.username = rm.username
		WHERE rm.room_id=?
		ORDER BY rm.username`, roomID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var members []domain.RoomMemberAlias
	for rows.Next() {
		var item domain.RoomMemberAlias
		if err := rows.Scan(&item.ID, &item.DisplayName, &item.RoomNickname, &item.ContactNickname, &item.Remark); err != nil {
			return nil, err
		}
		members = append(members, item)
	}
	return members, rows.Err()
}

// RoomMemberName resolves one member's display name inside a group.
func (s *Store) RoomMemberName(ctx context.Context, roomID, username string) (string, bool, error) {
	var name string
	err := s.db.QueryRowContext(ctx, `
		SELECT COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), '')
		FROM room_members rm
		LEFT JOIN contacts c ON c.username = rm.username
		WHERE rm.room_id=? AND rm.username=?`, roomID, username).Scan(&name)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return name, err == nil, err
}

// UpsertRoomMember records a member's in-group display name (the group alias).
// An empty name leaves the stored name intact.
func (s *Store) UpsertRoomMember(ctx context.Context, roomID, username, name string) error {
	return s.UpsertRoomMemberProfile(ctx, roomID, username, "", name)
}

// UpsertRoomMemberProfile stores both the member's real nickname and the alias
// used in this group. The alias is per-group and never belongs in contacts.
func (s *Store) UpsertRoomMemberProfile(ctx context.Context, roomID, username, nickname, displayName string) error {
	roomID = strings.TrimSpace(roomID)
	username = strings.TrimSpace(username)
	if roomID == "" || username == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO room_members(room_id, username, nickname, display_name, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(room_id, username) DO UPDATE SET
			nickname=CASE WHEN excluded.nickname<>'' THEN excluded.nickname ELSE room_members.nickname END,
			display_name=CASE WHEN excluded.display_name<>'' THEN excluded.display_name ELSE room_members.display_name END,
			updated_at=excluded.updated_at`,
		roomID, username, strings.TrimSpace(nickname), strings.TrimSpace(displayName), nowText())
	return err
}

// SetConversationTitle updates a conversation display name. Empty titles are
// ignored so a failed lookup never erases a name that came from a message.
func (s *Store) SetConversationTitle(ctx context.Context, id, title string) error {
	id = strings.TrimSpace(id)
	title = strings.TrimSpace(title)
	if id == "" || title == "" {
		return nil
	}
	_, err := s.db.ExecContext(ctx,
		"UPDATE conversations SET title=?, updated_at=? WHERE id=?", title, nowText(), id)
	return err
}

// GroupContactIDs lists contact rows the adapter classified as groups. The
// adapter's contact lookup stores group IDs here, which lets the permission
// page offer a picker even before a group message arrives.
func (s *Store) GroupContactIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT username FROM contacts WHERE kind='group' ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var username string
		if err := rows.Scan(&username); err != nil {
			return nil, err
		}
		result = append(result, username)
	}
	return result, rows.Err()
}

// LegacyMessagePlaceholder is the safe fallback for rows saved before ai_text
// existed. It uses only the type column, never the raw payload. Callers that
// render stored messages for a model (for example the daily memory job) use it
// to keep old media rows readable without leaking XML.
func LegacyMessagePlaceholder(messageType string) string {
	switch strings.ToLower(strings.TrimSpace(messageType)) {
	case "image", "3":
		return "[图片]"
	case "voice", "34":
		return "[语音]"
	case "video", "43":
		return "[视频]"
	case "emoji", "47":
		return "[表情]"
	case "location", "48":
		return "[位置]"
	case "file", "6":
		return "[文件]"
	case "app", "49":
		return "[应用消息]"
	case "10000", "10002":
		return "[系统消息]"
	default:
		if messageType = strings.TrimSpace(messageType); messageType != "" {
			return "[暂不支持的消息类型：" + messageType + "]"
		}
		return ""
	}
}
