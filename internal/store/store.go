package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db   *sql.DB
	path string

	readMu sync.Mutex
	readDB *sql.DB

	// ftsReady is the atomic read side of the FTS backfill state: query paths
	// use trigram FTS only after the historical rows are indexed, and fall back
	// to LIKE until then.
	ftsReady        atomic.Bool
	ftsBackfillOnce sync.Once
}

func Open(path string) (*Store, error) {
	if strings.TrimSpace(path) == "" {
		return nil, errors.New("database path is empty")
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return nil, fmt.Errorf("resolve database path: %w", err)
	}
	dsn := "file:" + filepath.ToSlash(absolute) +
		"?_pragma=foreign_keys(1)&_pragma=busy_timeout(5000)" +
		"&_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, fmt.Errorf("open sqlite: %w", err)
	}
	db.SetMaxOpenConns(8)
	db.SetMaxIdleConns(4)
	db.SetConnMaxLifetime(30 * time.Minute)
	store := &Store{db: db, path: absolute}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.PingContext(ctx); err != nil {
		_ = db.Close()
		return nil, fmt.Errorf("ping sqlite: %w", err)
	}
	if err := store.migrate(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	if err := store.initFTSState(ctx); err != nil {
		_ = db.Close()
		return nil, err
	}
	return store, nil
}

func (s *Store) DB() *sql.DB { return s.db }

func (s *Store) Path() string { return s.path }

func (s *Store) Ping(ctx context.Context) error {
	if s == nil || s.db == nil {
		return errors.New("database is closed")
	}
	return s.db.PingContext(ctx)
}

func (s *Store) Close() error {
	if s == nil || s.db == nil {
		return nil
	}
	if s.readDB != nil {
		_ = s.readDB.Close()
	}
	return s.db.Close()
}

func (s *Store) migrate(ctx context.Context) error {
	// Databases written by the pre-generic WeChat host identify messages by
	// core_key. The neutral schema keys by (channel_id, external_id), so the old
	// table is staged under another name, recreated below, and copied over.
	// Nothing in the new schema knows a WeChat numeric type or Core id.
	legacyMessages, err := s.detectLegacyMessages(ctx)
	if err != nil {
		return err
	}
	if legacyMessages {
		if _, err := s.db.ExecContext(ctx, `ALTER TABLE "messages" RENAME TO "messages_legacy"`); err != nil {
			return fmt.Errorf("stage legacy messages: %w", err)
		}
		if err := s.dropIndexesOn(ctx, "messages_legacy"); err != nil {
			return err
		}
	}
	const schema = `
CREATE TABLE IF NOT EXISTS schema_migrations (
	version INTEGER PRIMARY KEY,
	applied_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS settings (
	key TEXT PRIMARY KEY,
	value TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS plugin_access (
	plugin_id TEXT PRIMARY KEY,
	mode TEXT NOT NULL,
	data_scope TEXT NOT NULL DEFAULT 'scoped',
	send_scope TEXT NOT NULL DEFAULT 'scoped',
	requested_data_scope TEXT NOT NULL DEFAULT '',
	requested_send_scope TEXT NOT NULL DEFAULT '',
	scope_decided_at TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS plugin_access_scopes (
	plugin_id TEXT NOT NULL,
	scoped_conversation_id TEXT NOT NULL,
	PRIMARY KEY (plugin_id, scoped_conversation_id)
);

CREATE TABLE IF NOT EXISTS admins (
	username TEXT PRIMARY KEY,
	password_hash TEXT NOT NULL,
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS admin_sessions (
	token_hash TEXT PRIMARY KEY,
	csrf_token TEXT NOT NULL,
	actor TEXT NOT NULL,
	created_at TEXT NOT NULL,
	expires_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_admin_sessions_expiry ON admin_sessions(expires_at);

CREATE TABLE IF NOT EXISTS conversations (
	id TEXT PRIMARY KEY,
	chat_type TEXT NOT NULL,
	title TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS contacts (
	username TEXT PRIMARY KEY,
	display_name TEXT NOT NULL DEFAULT '',
	remark TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS room_members (
	room_id TEXT NOT NULL,
	username TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	updated_at TEXT NOT NULL,
	PRIMARY KEY (room_id, username)
);

CREATE TABLE IF NOT EXISTS messages (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	channel_id TEXT NOT NULL,
	external_id TEXT NOT NULL,
	event_id TEXT NOT NULL DEFAULT '',
	conversation_id TEXT NOT NULL,
	chat_type TEXT NOT NULL,
	room_id TEXT NOT NULL DEFAULT '',
	sender_id TEXT NOT NULL DEFAULT '',
	sender_name TEXT NOT NULL DEFAULT '',
	direction TEXT NOT NULL,
	kind TEXT NOT NULL DEFAULT 'chat',
	message_type TEXT NOT NULL DEFAULT 'text',
	body TEXT NOT NULL DEFAULT '',
	ai_text TEXT NOT NULL DEFAULT '',
	segments_json TEXT NOT NULL DEFAULT '',
	passthrough_json TEXT NOT NULL DEFAULT '',
	mentions_json TEXT NOT NULL DEFAULT '[]',
	quote_json TEXT NOT NULL DEFAULT '',
	restore_data TEXT NOT NULL DEFAULT '',
	reply_to_id TEXT NOT NULL DEFAULT '',
	timestamp TEXT NOT NULL,
	mentioned INTEGER NOT NULL DEFAULT 0,
	quoted_bot INTEGER NOT NULL DEFAULT 0,
	quote_sender TEXT NOT NULL DEFAULT '',
	quote_text TEXT NOT NULL DEFAULT '',
	triggered_plugin TEXT NOT NULL DEFAULT '',
	recalled INTEGER NOT NULL DEFAULT 0,
	recalled_at TEXT NOT NULL DEFAULT '',
	recalled_by TEXT NOT NULL DEFAULT '',
	recall_reason TEXT NOT NULL DEFAULT '',
	send_result TEXT NOT NULL DEFAULT '',
	ignored INTEGER NOT NULL DEFAULT 0,
	ignore_reason TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS idx_messages_identity ON messages(channel_id, external_id) WHERE external_id<>'';
CREATE INDEX IF NOT EXISTS idx_messages_channel_conversation_time ON messages(channel_id, conversation_id, timestamp DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_messages_conversation_time ON messages(conversation_id, timestamp DESC, id DESC);
CREATE INDEX IF NOT EXISTS idx_messages_sender_time ON messages(sender_id, timestamp DESC);
CREATE INDEX IF NOT EXISTS idx_messages_time ON messages(timestamp DESC);
CREATE INDEX IF NOT EXISTS idx_messages_ignored ON messages(ignored, timestamp DESC);

CREATE TABLE IF NOT EXISTS pending_message_recalls (
	channel_id TEXT NOT NULL,
	external_id TEXT NOT NULL,
	recalled_at TEXT NOT NULL,
	recalled_by TEXT NOT NULL DEFAULT '',
	recall_reason TEXT NOT NULL DEFAULT '',
	PRIMARY KEY (channel_id, external_id)
);

CREATE TABLE IF NOT EXISTS audit_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	actor TEXT NOT NULL,
	action TEXT NOT NULL,
	subject TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_time ON audit_logs(created_at DESC);

CREATE TABLE IF NOT EXISTS plugin_capabilities (
	plugin_id TEXT NOT NULL,
	capability TEXT NOT NULL,
	granted INTEGER NOT NULL DEFAULT 0,
	requested_at TEXT NOT NULL,
	decided_at TEXT,
	PRIMARY KEY (plugin_id, capability)
);
CREATE INDEX IF NOT EXISTS idx_plugin_capabilities_pending ON plugin_capabilities(decided_at, plugin_id);

CREATE TABLE IF NOT EXISTS plugin_config (
	plugin_id TEXT PRIMARY KEY,
	values_json TEXT NOT NULL,
	updated_at TEXT NOT NULL
);

-- Pages a plugin serves itself. The host only links to them. available flips to
-- 0 when the plugin stops or disconnects so the card can grey the links; the
-- title and url stay for display until the plugin registers again or uninstalls.
CREATE TABLE IF NOT EXISTS plugin_pages (
	plugin_id  TEXT NOT NULL,
	page_id    TEXT NOT NULL,
	version    TEXT NOT NULL,
	title      TEXT NOT NULL DEFAULT '',
	icon       TEXT NOT NULL DEFAULT '',
	url        TEXT NOT NULL DEFAULT '',
	available  INTEGER NOT NULL DEFAULT 1,
	updated_at TEXT NOT NULL,
	PRIMARY KEY (plugin_id, page_id)
);
CREATE INDEX IF NOT EXISTS idx_plugin_pages_plugin ON plugin_pages(plugin_id);

-- Cross-plugin tool calls are denied unless a row grants one tool from a caller
-- to a callee. An "entire plugin" grant is expanded into one row per tool that
-- existed at grant time, so tools added later start unauthorized.
CREATE TABLE IF NOT EXISTS plugin_tool_grants (
	caller_plugin TEXT NOT NULL,
	callee_plugin TEXT NOT NULL,
	tool          TEXT NOT NULL,
	granted_at    TEXT NOT NULL,
	granted_by    TEXT NOT NULL,
	PRIMARY KEY (caller_plugin, callee_plugin, tool)
);
CREATE INDEX IF NOT EXISTS idx_plugin_tool_grants_callee ON plugin_tool_grants(callee_plugin);

CREATE TABLE IF NOT EXISTS plugin_installations (
	plugin_id TEXT PRIMARY KEY,
	version TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	entry TEXT NOT NULL,
	args_json TEXT NOT NULL DEFAULT '[]',
	env_json TEXT NOT NULL DEFAULT '{}',
	autostart INTEGER NOT NULL DEFAULT 0,
	manifest_json TEXT NOT NULL,
	package_hash TEXT NOT NULL DEFAULT '',
	executable_hash TEXT NOT NULL DEFAULT '',
	installed_at TEXT NOT NULL,
	runtime TEXT NOT NULL DEFAULT 'process',
	engine TEXT NOT NULL DEFAULT '',
	limits_json TEXT NOT NULL DEFAULT '{}',
	permissions_json TEXT NOT NULL DEFAULT '{}'
);

CREATE TABLE IF NOT EXISTS adapter_installations (
	adapter_id TEXT PRIMARY KEY,
	version TEXT NOT NULL,
	display_name TEXT NOT NULL DEFAULT '',
	entry TEXT NOT NULL,
	args_json TEXT NOT NULL DEFAULT '[]',
	env_json TEXT NOT NULL DEFAULT '{}',
	autostart INTEGER NOT NULL DEFAULT 0,
	manifest_json TEXT NOT NULL,
	package_hash TEXT NOT NULL DEFAULT '',
	executable_hash TEXT NOT NULL DEFAULT '',
	platform_os TEXT NOT NULL DEFAULT '',
	platform_arch TEXT NOT NULL DEFAULT '',
	private_json TEXT NOT NULL DEFAULT '[]',
	installed_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS error_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL,
	message TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_error_time ON error_logs(created_at DESC);

INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (1, CURRENT_TIMESTAMP);

-- Trigram FTS over the readable text. The external-content table stores only
-- the index; the triggers keep it in step with messages. Trigram gives literal
-- substring matching for Chinese without a tokenizer dictionary.
CREATE VIRTUAL TABLE IF NOT EXISTS messages_fts USING fts5(
	body, ai_text,
	content='messages', content_rowid='id',
	tokenize='trigram'
);
CREATE TRIGGER IF NOT EXISTS messages_fts_ai AFTER INSERT ON messages BEGIN
	INSERT INTO messages_fts(rowid, body, ai_text) VALUES (new.id, new.body, new.ai_text);
END;
CREATE TRIGGER IF NOT EXISTS messages_fts_ad AFTER DELETE ON messages BEGIN
	INSERT INTO messages_fts(messages_fts, rowid, body, ai_text) VALUES('delete', old.id, old.body, old.ai_text);
END;
CREATE TRIGGER IF NOT EXISTS messages_fts_au AFTER UPDATE OF body, ai_text ON messages BEGIN
	INSERT INTO messages_fts(messages_fts, rowid, body, ai_text) VALUES('delete', old.id, old.body, old.ai_text);
	INSERT INTO messages_fts(rowid, body, ai_text) VALUES (new.id, new.body, new.ai_text);
END;
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate sqlite: %w", err)
	}
	// The per-request approval model is gone: capabilities are decided once in
	// the panel. Drop the tables so no stale grants or pending requests survive.
	for _, table := range []string{"plugin_permissions", "plugin_permission_requests"} {
		if _, err := s.db.ExecContext(ctx, `DROP TABLE IF EXISTS `+quoteIdentifier(table)); err != nil {
			return fmt.Errorf("drop %s: %w", table, err)
		}
	}
	if legacyMessages {
		if _, err := s.db.ExecContext(ctx, `
			INSERT INTO messages (
				channel_id, external_id, event_id, conversation_id, chat_type,
				room_id, sender_id, sender_name, direction, kind, message_type,
				body, ai_text, segments_json, passthrough_json, reply_to_id,
				timestamp, mentioned, quoted_bot, quote_sender, quote_text,
				send_result, ignored, ignore_reason, created_at
			)
			SELECT
				'wechat', core_key, '', conversation_id, chat_type,
				room_id, sender_id, sender_name, direction, 'chat', message_type,
				body, '', '', raw_json, '',
				timestamp, mentioned, quoted_bot, quote_target, '',
				send_result, ignored, ignore_reason, created_at
			FROM messages_legacy`); err != nil {
			return fmt.Errorf("copy legacy messages: %w", err)
		}
		if _, err := s.db.ExecContext(ctx, `DROP TABLE "messages_legacy"`); err != nil {
			return fmt.Errorf("drop legacy messages: %w", err)
		}
	}
	// ai_text is the AI-facing readable form of a message. Old databases get
	// the column with an empty default: text rows fall back to body at read
	// time and non-text rows are skipped until the engine backfills them.
	if err := s.ensureColumn(ctx, "messages", "ai_text", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "contacts", "remark", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "contacts", "nickname", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "room_members", "nickname", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "messages", "triggered_plugin", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// RestoreData is required to recall a message later (the WeChat adapter
	// keeps its Core receipt there), so it must survive a host restart.
	if err := s.ensureColumn(ctx, "messages", "restore_data", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	for _, column := range []struct {
		name string
		kind string
	}{
		{"recalled", "INTEGER NOT NULL DEFAULT 0"},
		{"recalled_at", "TEXT NOT NULL DEFAULT ''"},
		{"recalled_by", "TEXT NOT NULL DEFAULT ''"},
		{"recall_reason", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureColumn(ctx, "messages", column.name, column.kind); err != nil {
			return err
		}
	}
	// Mention and full-quote relationships are new; old rows keep the empty
	// defaults and history falls back to quote_sender / quote_text.
	if err := s.ensureColumn(ctx, "messages", "mentions_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "messages", "quote_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	// Data and send scopes were added after conversation delivery access.
	for _, column := range []struct {
		table string
		name  string
		kind  string
	}{
		{"plugin_access", "data_scope", "TEXT NOT NULL DEFAULT 'scoped'"},
		{"plugin_access", "send_scope", "TEXT NOT NULL DEFAULT 'scoped'"},
		{"plugin_access", "requested_data_scope", "TEXT NOT NULL DEFAULT ''"},
		{"plugin_access", "requested_send_scope", "TEXT NOT NULL DEFAULT ''"},
		{"plugin_access", "scope_decided_at", "TEXT NOT NULL DEFAULT ''"},
	} {
		if err := s.ensureColumn(ctx, column.table, column.name, column.kind); err != nil {
			return err
		}
	}
	// Script plugin runtime metadata. Old rows keep the process defaults, so a
	// database written before script plugins existed stays readable.
	for _, column := range []struct {
		name string
		kind string
	}{
		{"runtime", "TEXT NOT NULL DEFAULT 'process'"},
		{"engine", "TEXT NOT NULL DEFAULT ''"},
		{"limits_json", "TEXT NOT NULL DEFAULT '{}'"},
		{"permissions_json", "TEXT NOT NULL DEFAULT '{}'"},
	} {
		if err := s.ensureColumn(ctx, "plugin_installations", column.name, column.kind); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) detectLegacyMessages(ctx context.Context) (bool, error) {
	rows, err := s.db.QueryContext(ctx, `PRAGMA table_info("messages")`)
	if err != nil {
		return false, fmt.Errorf("inspect messages schema: %w", err)
	}
	defer rows.Close()
	var exists, hasChannelID, hasCoreKey bool
	for rows.Next() {
		var cid int
		var name, kind string
		var notNull, primary int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			return false, err
		}
		exists = true
		switch strings.ToLower(name) {
		case "channel_id":
			hasChannelID = true
		case "core_key":
			hasCoreKey = true
		}
	}
	if err := rows.Err(); err != nil {
		return false, err
	}
	return exists && !hasChannelID && hasCoreKey, nil
}

func (s *Store) dropIndexesOn(ctx context.Context, table string) error {
	rows, err := s.db.QueryContext(ctx,
		`SELECT name FROM sqlite_master WHERE type='index' AND tbl_name=? AND name NOT LIKE 'sqlite_%'`, table)
	if err != nil {
		return fmt.Errorf("list %s indexes: %w", table, err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			_ = rows.Close()
			return err
		}
		names = append(names, name)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, name := range names {
		if _, err := s.db.ExecContext(ctx, "DROP INDEX "+quoteIdentifier(name)); err != nil {
			return fmt.Errorf("drop index %s: %w", name, err)
		}
	}
	return nil
}

func (s *Store) ensureColumn(ctx context.Context, table, column, definition string) error {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+quoteIdentifier(table)+")")
	if err != nil {
		return fmt.Errorf("inspect %s schema: %w", table, err)
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, kind string
		var notNull, primary int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &primary); err != nil {
			return err
		}
		if strings.EqualFold(name, column) {
			return nil
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if _, err := s.db.ExecContext(ctx, "ALTER TABLE "+quoteIdentifier(table)+" ADD COLUMN "+quoteIdentifier(column)+" "+definition); err != nil {
		return fmt.Errorf("add %s.%s: %w", table, column, err)
	}
	return nil
}

func quoteIdentifier(value string) string {
	return `"` + strings.ReplaceAll(value, `"`, `""`) + `"`
}

func nowText() string {
	return time.Now().UTC().Format(time.RFC3339Nano)
}

func formatTime(value time.Time) string {
	if value.IsZero() {
		value = time.Now()
	}
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) time.Time {
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339, "2006-01-02 15:04:05"} {
		if parsed, err := time.Parse(layout, value); err == nil {
			return parsed
		}
	}
	return time.Time{}
}

func boolInt(value bool) int {
	if value {
		return 1
	}
	return 0
}

func scanBool(value int) bool { return value != 0 }

func normalizeLimit(limit, fallback, hardMax int) int {
	if limit <= 0 {
		limit = fallback
	}
	if limit > hardMax {
		limit = hardMax
	}
	return limit
}

func placeholders(count int) string {
	if count <= 0 {
		return ""
	}
	values := make([]string, count)
	for index := range values {
		values[index] = "?"
	}
	return strings.Join(values, ",")
}

func parseInt64(value string) int64 {
	parsed, _ := strconv.ParseInt(value, 10, 64)
	return parsed
}
