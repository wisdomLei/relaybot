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

	"relaybot/internal/domain"
)

func (s *Store) SaveMessage(ctx context.Context, message domain.Message) (int64, bool, error) {
	message.CoreKey = strings.TrimSpace(message.CoreKey)
	message.CoreID = strings.TrimSpace(message.CoreID)
	message.CoreNewID = strings.TrimSpace(message.CoreNewID)
	// Core reports id=0 for a sent message. Zero is not an identity: keeping it
	// would make every later row collide with the first id=0 message.
	if message.CoreID == "0" {
		message.CoreID = ""
	}
	if message.CoreNewID == "0" {
		message.CoreNewID = ""
	}
	if message.CoreKey == "" && message.CoreID == "" && message.CoreNewID == "" {
		return 0, false, errors.New("core message identity is empty")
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
	if message.MessageType == "" {
		message.MessageType = "text"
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
			core_key, core_id, core_new_id, conversation_id, chat_type, room_id,
			sender_id, sender_name, direction, message_type, body, ai_text, raw_json,
			timestamp, mentioned, quoted_bot, quote_target, send_result,
			ignored, ignore_reason, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		message.CoreKey, message.CoreID, message.CoreNewID, message.ConversationID,
		message.ChatType, message.RoomID, message.SenderID, message.SenderName,
		message.Direction, message.MessageType, message.Body, message.AIText, message.RawJSON,
		formatTime(message.Timestamp), boolInt(message.Mentioned), boolInt(message.QuotedBot),
		message.QuoteTarget, message.SendResult, boolInt(message.Ignored),
		message.IgnoreReason, formatTime(message.CreatedAt))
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
			(core_key<>'' AND core_key=?) OR (core_id<>'' AND core_id=?) OR
			(core_new_id<>'' AND core_new_id=?) LIMIT 1`,
			message.CoreKey, message.CoreID, message.CoreNewID).Scan(&id); err != nil {
			return 0, false, err
		}
		if message.AIText != "" {
			// A row saved before the ai_text migration can be re-delivered by
			// Core. Fill the readable form without touching any other field.
			if _, err := tx.ExecContext(ctx,
				`UPDATE messages SET ai_text=? WHERE id=? AND ai_text=''`,
				message.AIText, id); err != nil {
				return 0, false, err
			}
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
	if err := tx.Commit(); err != nil {
		return 0, false, err
	}
	return id, true, nil
}

// MessageByCoreRef finds a stored message by one of Core's identities (core key,
// old id, or new id) inside a conversation. It is used to expand a quoted merged
// record: WeChat's <refermsg> copy only keeps the title and a preview, while the
// row stored when the record arrived still has the full <recorditem>.
func (s *Store) MessageByCoreRef(ctx context.Context, conversationID, ref string) (domain.Message, bool, error) {
	ref = strings.TrimSpace(ref)
	if strings.TrimSpace(conversationID) == "" || ref == "" {
		return domain.Message{}, false, nil
	}
	var message domain.Message
	err := s.db.QueryRowContext(ctx, `
		SELECT message_type, body, ai_text, raw_json
		FROM messages
		WHERE conversation_id=? AND (
			(core_key<>'' AND core_key=?) OR
			(core_id<>'' AND core_id=?) OR
			(core_new_id<>'' AND core_new_id=?))
		ORDER BY id DESC LIMIT 1`,
		conversationID, ref, ref, ref).
		Scan(&message.MessageType, &message.Body, &message.AIText, &message.RawJSON)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Message{}, false, nil
	}
	if err != nil {
		return domain.Message{}, false, err
	}
	message.ConversationID = conversationID
	return message, true, nil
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
		WHERE conversation_id=? AND message_type<>'51'`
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
	where, args := messageWhere(filter)
	limit := normalizeLimit(filter.Limit, 200, 500)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	query := `
		SELECT m.id, m.core_key, m.core_id, m.core_new_id, m.conversation_id, m.chat_type, m.room_id,
		       m.sender_id,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), ''),
		       m.direction, m.message_type, m.body, m.ai_text, m.raw_json, m.timestamp,
		       m.mentioned, m.quoted_bot, m.quote_target, m.send_result, m.ignored, m.ignore_reason, m.created_at,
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
	where, args := messageWhere(filter)
	limit := normalizeLimit(filter.Limit, 100, 500)
	offset := filter.Offset
	if offset < 0 {
		offset = 0
	}
	query := `
		SELECT m.id, m.core_key, m.core_id, m.core_new_id, m.conversation_id, m.chat_type, m.room_id,
		       m.sender_id,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), ''),
		       m.direction, m.message_type, m.body, m.ai_text, m.raw_json, m.timestamp,
		       m.mentioned, m.quoted_bot, m.quote_target, m.send_result, m.ignored, m.ignore_reason, m.created_at,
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

func (s *Store) ExportMessagesCSV(ctx context.Context, filter domain.MessageFilter, writer io.Writer) error {
	where, args := messageWhere(filter)
	rows, err := s.db.QueryContext(ctx, `
		SELECT m.id, m.conversation_id,
		       COALESCE(NULLIF(conv.title,''), NULLIF(gc.remark,''), NULLIF(gc.nickname,''),
		                NULLIF(gc.display_name,''), ''),
		       m.chat_type, m.room_id, m.sender_id,
		       COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''),
		                NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), ''),
		       m.direction, m.message_type, m.body, m.timestamp, m.mentioned, m.quoted_bot,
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
		"ignored", "ignore_reason",
	}); err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var conversationID, conversationName, chatType, roomID, senderID, senderName, direction string
		var messageType, body, timestamp, ignoreReason string
		var mentioned, quotedBot, ignored int
		if err := rows.Scan(&id, &conversationID, &conversationName, &chatType, &roomID, &senderID,
			&senderName, &direction, &messageType, &body, &timestamp,
			&mentioned, &quotedBot, &ignored, &ignoreReason); err != nil {
			return err
		}
		if err := csvWriter.Write([]string{
			strconv.FormatInt(id, 10), conversationID, conversationName, chatType, roomID, senderID,
			senderName, direction, messageType, body, timestamp,
			strconv.Itoa(mentioned), strconv.Itoa(quotedBot), strconv.Itoa(ignored), ignoreReason,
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

func messageWhere(filter domain.MessageFilter) (string, []any) {
	conditions := []string{"1=1"}
	args := make([]any, 0, 8)
	if filter.ConversationID != "" {
		// The filter box accepts both a raw conversation ID and a display name.
		conditions = append(conditions, `(m.conversation_id = ? OR COALESCE(NULLIF(conv.title,''), NULLIF(gc.remark,''), NULLIF(gc.nickname,''), NULLIF(gc.display_name,''), '') LIKE ? ESCAPE '\')`)
		args = append(args, filter.ConversationID, "%"+likeEscape(filter.ConversationID)+"%")
	}
	if filter.SenderID != "" {
		conditions = append(conditions, `(m.sender_id = ? OR COALESCE(NULLIF(c.remark,''), NULLIF(rm.display_name,''), NULLIF(m.sender_name,''), NULLIF(rm.nickname,''), NULLIF(c.nickname,''), NULLIF(c.display_name,''), '') LIKE ? ESCAPE '\')`)
		args = append(args, filter.SenderID, "%"+likeEscape(filter.SenderID)+"%")
	}
	if filter.Query != "" {
		conditions = append(conditions, "body LIKE ? ESCAPE '\\'")
		args = append(args, "%"+likeEscape(filter.Query)+"%")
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

func likeEscape(value string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(value)
}

// CountMessages returns the number of rows a SearchMessages query would match,
// so the page can size its pager without loading every row.
func (s *Store) CountMessages(ctx context.Context, filter domain.MessageFilter) (int, error) {
	where, args := messageWhere(filter)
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

func scanMessage(rows *sql.Rows) (domain.Message, error) {
	var item domain.Message
	var timestamp, createdAt string
	var mentioned, quotedBot, ignored int
	err := rows.Scan(
		&item.ID, &item.CoreKey, &item.CoreID, &item.CoreNewID, &item.ConversationID,
		&item.ChatType, &item.RoomID, &item.SenderID, &item.SenderName, &item.Direction,
		&item.MessageType, &item.Body, &item.AIText, &item.RawJSON, &timestamp, &mentioned,
		&quotedBot, &item.QuoteTarget, &item.SendResult, &ignored,
		&item.IgnoreReason, &createdAt, &item.ConversationName,
	)
	if err != nil {
		return item, err
	}
	item.Timestamp = parseTime(timestamp)
	item.CreatedAt = parseTime(createdAt)
	item.Mentioned = scanBool(mentioned)
	item.QuotedBot = scanBool(quotedBot)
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
		{"SELECT COUNT(*) FROM plugin_calls", &stats.PluginCalls},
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
	var noMention int
	err := s.db.QueryRowContext(ctx,
		"SELECT id, chat_type, title, no_mention FROM conversations WHERE id=?", id).
		Scan(&conversation.ID, &conversation.ChatType, &conversation.Title, &noMention)
	if errors.Is(err, sql.ErrNoRows) {
		return conversation, false, nil
	}
	if err != nil {
		return conversation, false, err
	}
	conversation.NoMention = scanBool(noMention)
	return conversation, true, nil
}

func (s *Store) ConversationNoMention(ctx context.Context, id string) (bool, error) {
	var noMention int
	err := s.db.QueryRowContext(ctx, "SELECT no_mention FROM conversations WHERE id=?", id).Scan(&noMention)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	return scanBool(noMention), err
}

func (s *Store) SetNoMention(ctx context.Context, id string, enabled bool) error {
	now := nowText()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO conversations(id, chat_type, no_mention, created_at, updated_at)
		VALUES (?, 'group', ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET no_mention=excluded.no_mention, updated_at=excluded.updated_at`,
		id, boolInt(enabled), now, now)
	return err
}

func (s *Store) ListConversations(ctx context.Context) ([]domain.Conversation, error) {
	return s.listConversations(ctx, "")
}

func (s *Store) ListGroupConversations(ctx context.Context) ([]domain.Conversation, error) {
	return s.listConversations(ctx, "group")
}

func (s *Store) listConversations(ctx context.Context, chatType string) ([]domain.Conversation, error) {
	query := `SELECT id, chat_type, title, no_mention FROM conversations`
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
		var noMention int
		if err := rows.Scan(&item.ID, &item.ChatType, &item.Title, &noMention); err != nil {
			return nil, err
		}
		item.NoMention = scanBool(noMention)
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

func (s *Store) RecordPluginCall(ctx context.Context, pluginID, traceID, kind, conversationID, senderID, outcome, errorText string, started time.Time, duration time.Duration) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_calls(plugin_id, trace_id, kind, conversation_id, sender_id,
			started_at, duration_ms, outcome, error)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		pluginID, traceID, kind, conversationID, senderID, formatTime(started),
		duration.Milliseconds(), outcome, errorText)
	return err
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
