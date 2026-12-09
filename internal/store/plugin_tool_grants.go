package store

import (
	"context"
	"time"
)

// PluginToolGrant is one (caller, callee, tool) authorization row.
type PluginToolGrant struct {
	CallerPlugin string
	CalleePlugin string
	Tool         string
	GrantedAt    time.Time
	GrantedBy    string
}

// PluginToolGrants returns the grants where pluginID is the callee, in stable
// caller/tool order.
func (s *Store) PluginToolGrants(ctx context.Context, pluginID string) ([]PluginToolGrant, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT caller_plugin, callee_plugin, tool, granted_at, granted_by
		FROM plugin_tool_grants WHERE callee_plugin=?
		ORDER BY caller_plugin, tool`, pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PluginToolGrant
	for rows.Next() {
		var grant PluginToolGrant
		var grantedAt string
		if err := rows.Scan(&grant.CallerPlugin, &grant.CalleePlugin, &grant.Tool,
			&grantedAt, &grant.GrantedBy); err != nil {
			return nil, err
		}
		grant.GrantedAt = parseTime(grantedAt)
		result = append(result, grant)
	}
	return result, rows.Err()
}

// PluginToolGranted reports whether caller may call one tool on callee. The
// lookup is exact: a grant for another tool or another caller never matches.
func (s *Store) PluginToolGranted(ctx context.Context, caller, callee, tool string) (bool, error) {
	var count int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM plugin_tool_grants
		WHERE caller_plugin=? AND callee_plugin=? AND tool=?`, caller, callee, tool).Scan(&count)
	if err != nil {
		return false, err
	}
	return count > 0, nil
}

// GrantPluginTool records one tool grant. Re-granting keeps the original row.
func (s *Store) GrantPluginTool(ctx context.Context, caller, callee, tool, grantedBy string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT OR IGNORE INTO plugin_tool_grants(caller_plugin, callee_plugin, tool, granted_at, granted_by)
		VALUES (?, ?, ?, ?, ?)`, caller, callee, tool, nowText(), grantedBy)
	return err
}

// GrantPluginTools records several tool grants atomically. The web layer uses
// it for the "entire plugin" shortcut, expanded to the tools that exist now.
func (s *Store) GrantPluginTools(ctx context.Context, caller, callee string, tools []string, grantedBy string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	stamp := nowText()
	for _, tool := range tools {
		if _, err := tx.ExecContext(ctx, `
			INSERT OR IGNORE INTO plugin_tool_grants(caller_plugin, callee_plugin, tool, granted_at, granted_by)
			VALUES (?, ?, ?, ?, ?)`, caller, callee, tool, stamp, grantedBy); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RevokePluginTool removes one grant. The next call is denied immediately.
func (s *Store) RevokePluginTool(ctx context.Context, caller, callee, tool string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM plugin_tool_grants WHERE caller_plugin=? AND callee_plugin=? AND tool=?`,
		caller, callee, tool)
	return err
}

// RevokePluginTools removes every grant from one caller to one callee.
func (s *Store) RevokePluginTools(ctx context.Context, caller, callee string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM plugin_tool_grants WHERE caller_plugin=? AND callee_plugin=?`, caller, callee)
	return err
}

// DeletePluginToolGrants removes every grant touching one plugin, as caller or
// as callee (uninstall path).
func (s *Store) DeletePluginToolGrants(ctx context.Context, pluginID string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM plugin_tool_grants WHERE caller_plugin=? OR callee_plugin=?`, pluginID, pluginID)
	return err
}
