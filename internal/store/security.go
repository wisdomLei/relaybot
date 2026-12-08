package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/wisdomLei/relaybot/internal/domain"
)

type Admin struct {
	Username     string
	PasswordHash string
}

func (s *Store) GetAdmin(ctx context.Context) (Admin, bool, error) {
	var admin Admin
	err := s.db.QueryRowContext(ctx,
		"SELECT username, password_hash FROM admins ORDER BY created_at LIMIT 1").
		Scan(&admin.Username, &admin.PasswordHash)
	if errors.Is(err, sql.ErrNoRows) {
		return admin, false, nil
	}
	return admin, err == nil, err
}

func (s *Store) SetAdmin(ctx context.Context, username, passwordHash string) error {
	now := nowText()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO admins(username, password_hash, created_at, updated_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(username) DO UPDATE SET password_hash=excluded.password_hash,
			updated_at=excluded.updated_at`, username, passwordHash, now, now)
	return err
}

type AdminSession struct {
	TokenHash string
	CSRF      string
	Actor     string
	ExpiresAt time.Time
}

func (s *Store) CreateAdminSession(ctx context.Context, session AdminSession) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO admin_sessions(token_hash, csrf_token, actor, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?)`, session.TokenHash, session.CSRF, session.Actor,
		nowText(), formatTime(session.ExpiresAt))
	return err
}

func (s *Store) GetAdminSession(ctx context.Context, tokenHash string) (AdminSession, bool, error) {
	var session AdminSession
	var expires string
	err := s.db.QueryRowContext(ctx, `
		SELECT token_hash, csrf_token, actor, expires_at FROM admin_sessions
		WHERE token_hash=? AND expires_at>?`, tokenHash, nowText()).
		Scan(&session.TokenHash, &session.CSRF, &session.Actor, &expires)
	if errors.Is(err, sql.ErrNoRows) {
		return session, false, nil
	}
	session.ExpiresAt = parseTime(expires)
	return session, err == nil, err
}

func (s *Store) DeleteAdminSession(ctx context.Context, tokenHash string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM admin_sessions WHERE token_hash=?", tokenHash)
	return err
}

func (s *Store) CleanupAdminSessions(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM admin_sessions WHERE expires_at<=?", nowText())
	return err
}

func (s *Store) GetSetting(ctx context.Context, key string) (string, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx, "SELECT value FROM settings WHERE key=?", key).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return value, err == nil, err
}

// ListSettings returns every settings row. Routing reads the whole map because
// it consults two keys per message and a per-key query would double the load.
func (s *Store) ListSettings(ctx context.Context) (map[string]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT key, value FROM settings`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]string)
	for rows.Next() {
		var key, value string
		if err := rows.Scan(&key, &value); err != nil {
			return nil, err
		}
		result[key] = value
	}
	return result, rows.Err()
}

func (s *Store) SetSetting(ctx context.Context, key, value string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO settings(key, value, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(key) DO UPDATE SET value=excluded.value, updated_at=excluded.updated_at`,
		key, value, nowText())
	return err
}

func (s *Store) DeleteSetting(ctx context.Context, key string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM settings WHERE key=?", key)
	return err
}

func (s *Store) AddAudit(ctx context.Context, actor, action, subject, detail string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO audit_logs(actor, action, subject, detail, created_at)
		VALUES (?, ?, ?, ?, ?)`, actor, action, subject, detail, nowText())
	return err
}

func (s *Store) ListAudit(ctx context.Context, limit int) ([]domain.AuditEvent, error) {
	limit = normalizeLimit(limit, 100, 500)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, actor, action, subject, detail, created_at FROM audit_logs
		ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.AuditEvent
	for rows.Next() {
		var item domain.AuditEvent
		var created string
		if err := rows.Scan(&item.ID, &item.Actor, &item.Action, &item.Subject,
			&item.Detail, &created); err != nil {
			return nil, err
		}
		item.Created = parseTime(created)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) AddError(ctx context.Context, source, message, detail string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO error_logs(source, message, detail, created_at) VALUES (?, ?, ?, ?)`,
		source, message, detail, nowText())
	return err
}

func (s *Store) ListErrors(ctx context.Context, limit int) ([]domain.ErrorEvent, error) {
	limit = normalizeLimit(limit, 100, 500)
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, source, message, detail, created_at FROM error_logs
		ORDER BY created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.ErrorEvent
	for rows.Next() {
		var item domain.ErrorEvent
		var created string
		if err := rows.Scan(&item.ID, &item.Source, &item.Message, &item.Detail, &created); err != nil {
			return nil, err
		}
		item.Created = parseTime(created)
		result = append(result, item)
	}
	return result, rows.Err()
}
