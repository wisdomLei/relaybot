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
	"time"

	_ "modernc.org/sqlite"
)

type Store struct {
	db   *sql.DB
	path string

	readMu sync.Mutex
	readDB *sql.DB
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
	no_mention INTEGER NOT NULL DEFAULT 0,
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
	reply_to_id TEXT NOT NULL DEFAULT '',
	timestamp TEXT NOT NULL,
	mentioned INTEGER NOT NULL DEFAULT 0,
	quoted_bot INTEGER NOT NULL DEFAULT 0,
	quote_sender TEXT NOT NULL DEFAULT '',
	quote_text TEXT NOT NULL DEFAULT '',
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

CREATE TABLE IF NOT EXISTS plugins (
	id TEXT PRIMARY KEY,
	name TEXT NOT NULL,
	description TEXT NOT NULL DEFAULT '',
	author TEXT NOT NULL DEFAULT '',
	version TEXT NOT NULL,
	install_dir TEXT NOT NULL,
	executable TEXT NOT NULL,
	sha256 TEXT NOT NULL,
	manifest_json TEXT NOT NULL DEFAULT '',
	descriptor_json TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 0,
	builtin INTEGER NOT NULL DEFAULT 0,
	system INTEGER NOT NULL DEFAULT 0,
	sort_order INTEGER NOT NULL DEFAULT 0,
	timeout_seconds INTEGER NOT NULL DEFAULT 15,
	concurrency INTEGER NOT NULL DEFAULT 4,
	status TEXT NOT NULL DEFAULT 'stopped',
	last_error TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_plugins_order ON plugins(sort_order, id);

CREATE TABLE IF NOT EXISTS plugin_versions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	plugin_id TEXT NOT NULL,
	version TEXT NOT NULL,
	install_dir TEXT NOT NULL,
	executable TEXT NOT NULL,
	sha256 TEXT NOT NULL,
	manifest_json TEXT NOT NULL DEFAULT '',
	active INTEGER NOT NULL DEFAULT 0,
	installed_at TEXT NOT NULL,
	FOREIGN KEY (plugin_id) REFERENCES plugins(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_plugin_versions_plugin ON plugin_versions(plugin_id, installed_at DESC);

CREATE TABLE IF NOT EXISTS plugin_keywords (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	plugin_id TEXT NOT NULL,
	keyword TEXT NOT NULL,
	alias TEXT NOT NULL DEFAULT '',
	sort_order INTEGER NOT NULL DEFAULT 0,
	FOREIGN KEY (plugin_id) REFERENCES plugins(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_plugin_keywords_plugin ON plugin_keywords(plugin_id, sort_order, id);

CREATE TABLE IF NOT EXISTS plugin_commands (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	plugin_id TEXT NOT NULL,
	root TEXT NOT NULL,
	aliases_json TEXT NOT NULL DEFAULT '[]',
	scope TEXT NOT NULL DEFAULT 'user',
	schema_json TEXT NOT NULL DEFAULT '',
	path_json TEXT NOT NULL DEFAULT '[]',
	FOREIGN KEY (plugin_id) REFERENCES plugins(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_plugin_commands_plugin ON plugin_commands(plugin_id, id);

CREATE TABLE IF NOT EXISTS plugin_configs (
	plugin_id TEXT PRIMARY KEY,
	config_json TEXT NOT NULL DEFAULT '{}',
	updated_at TEXT NOT NULL,
	FOREIGN KEY (plugin_id) REFERENCES plugins(id) ON DELETE CASCADE
);

CREATE TABLE IF NOT EXISTS acl_rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	plugin_id TEXT NOT NULL,
	effect TEXT NOT NULL,
	scope TEXT NOT NULL,
	group_id TEXT NOT NULL DEFAULT '',
	subject TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL,
	FOREIGN KEY (plugin_id) REFERENCES plugins(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_acl_plugin ON acl_rules(plugin_id, scope, group_id);

CREATE TABLE IF NOT EXISTS local_roles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	group_id TEXT NOT NULL,
	username TEXT NOT NULL,
	role_name TEXT NOT NULL,
	created_at TEXT NOT NULL,
	UNIQUE (group_id, username, role_name)
);
CREATE INDEX IF NOT EXISTS idx_local_roles_user ON local_roles(group_id, username);

CREATE TABLE IF NOT EXISTS plugin_group_policies (
	plugin_id TEXT NOT NULL,
	group_id TEXT NOT NULL DEFAULT '',
	enabled INTEGER NOT NULL DEFAULT 1,
	mention TEXT NOT NULL DEFAULT 'inherit',
	updated_at TEXT NOT NULL,
	PRIMARY KEY (plugin_id, group_id),
	FOREIGN KEY (plugin_id) REFERENCES plugins(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_plugin_group_policies_group ON plugin_group_policies(group_id);

CREATE TABLE IF NOT EXISTS plugin_admins (
	plugin_id TEXT NOT NULL,
	group_id TEXT NOT NULL,
	username TEXT NOT NULL,
	created_at TEXT NOT NULL,
	PRIMARY KEY (plugin_id, group_id, username),
	FOREIGN KEY (plugin_id) REFERENCES plugins(id) ON DELETE CASCADE
);
CREATE INDEX IF NOT EXISTS idx_plugin_admins_user ON plugin_admins(username, group_id);

CREATE TABLE IF NOT EXISTS plugin_calls (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	plugin_id TEXT NOT NULL,
	trace_id TEXT NOT NULL DEFAULT '',
	kind TEXT NOT NULL,
	conversation_id TEXT NOT NULL DEFAULT '',
	sender_id TEXT NOT NULL DEFAULT '',
	started_at TEXT NOT NULL,
	duration_ms INTEGER NOT NULL DEFAULT 0,
	outcome TEXT NOT NULL,
	error TEXT NOT NULL DEFAULT ''
);
CREATE INDEX IF NOT EXISTS idx_plugin_calls_plugin_time ON plugin_calls(plugin_id, started_at DESC);

CREATE TABLE IF NOT EXISTS audit_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	actor TEXT NOT NULL,
	action TEXT NOT NULL,
	subject TEXT NOT NULL DEFAULT '',
	detail TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_audit_time ON audit_logs(created_at DESC);

CREATE TABLE IF NOT EXISTS error_logs (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	source TEXT NOT NULL,
	message TEXT NOT NULL,
	detail TEXT NOT NULL DEFAULT '',
	created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_error_time ON error_logs(created_at DESC);

INSERT OR IGNORE INTO schema_migrations(version, applied_at) VALUES (1, CURRENT_TIMESTAMP);
`
	if _, err := s.db.ExecContext(ctx, schema); err != nil {
		return fmt.Errorf("migrate sqlite: %w", err)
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
	if err := s.ensureColumn(ctx, "plugins", "builtin", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "plugins", "system", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "conversations", "no_mention", "INTEGER NOT NULL DEFAULT 0"); err != nil {
		return err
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
	if err := s.ensureColumn(ctx, "plugin_commands", "schema_json", "TEXT NOT NULL DEFAULT ''"); err != nil {
		return err
	}
	if err := s.ensureColumn(ctx, "plugin_commands", "path_json", "TEXT NOT NULL DEFAULT '[]'"); err != nil {
		return err
	}
	// enabled_set distinguishes "explicitly enabled/disabled" from "follow the
	// plugin-wide switch". Old rows are explicit, preserving existing behaviour.
	if err := s.ensureColumn(ctx, "plugin_group_policies", "enabled_set", "INTEGER NOT NULL DEFAULT 1"); err != nil {
		return err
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
