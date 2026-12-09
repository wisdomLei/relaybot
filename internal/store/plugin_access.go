package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
)

// EnsurePluginAccess records the plugin's declared access mode and requested
// scopes. An existing row keeps the administrator's granted scopes: a manifest
// may only raise a request, never grant itself access.
func (s *Store) EnsurePluginAccess(ctx context.Context, pluginID, mode, requestedDataScope, requestedSendScope string) error {
	mode = normalizeAccessMode(mode)
	requestedDataScope = normalizeScope(requestedDataScope)
	requestedSendScope = normalizeScope(requestedSendScope)
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_access(plugin_id, mode, requested_data_scope, requested_send_scope, updated_at)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT(plugin_id) DO UPDATE SET
			requested_data_scope=excluded.requested_data_scope,
			requested_send_scope=excluded.requested_send_scope,
			updated_at=excluded.updated_at`,
		pluginID, mode, requestedDataScope, requestedSendScope, nowText())
	return err
}

// PluginAccess returns the stored mode and scopes. found is false when the
// plugin has no row yet; callers then fall back to the manifest declaration.
func (s *Store) PluginAccess(ctx context.Context, pluginID string) (string, []string, bool, error) {
	var mode string
	err := s.db.QueryRowContext(ctx,
		`SELECT mode FROM plugin_access WHERE plugin_id=?`, pluginID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil, false, nil
	}
	if err != nil {
		return "", nil, false, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT scoped_conversation_id FROM plugin_access_scopes
		WHERE plugin_id=? ORDER BY scoped_conversation_id`, pluginID)
	if err != nil {
		return "", nil, false, err
	}
	defer rows.Close()
	scopes := make([]string, 0, 8)
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			return "", nil, false, err
		}
		scopes = append(scopes, scope)
	}
	return mode, scopes, true, rows.Err()
}

func (s *Store) SetPluginAccessMode(ctx context.Context, pluginID, mode string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_access(plugin_id, mode, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(plugin_id) DO UPDATE SET mode=excluded.mode, updated_at=excluded.updated_at`,
		pluginID, normalizeAccessMode(mode), nowText())
	return err
}

// PluginScopeState is the stored scope picture for one plugin. Granted scopes
// are what the host enforces; Requested scopes are what the manifest applied
// for. Requested "all" with an empty ScopeDecidedAt is pending approval.
type PluginScopeState struct {
	DataScope          string
	SendScope          string
	RequestedDataScope string
	RequestedSendScope string
	ScopeDecidedAt     string
}

func (s *Store) PluginScopeState(ctx context.Context, pluginID string) (PluginScopeState, bool, error) {
	var state PluginScopeState
	err := s.db.QueryRowContext(ctx, `
		SELECT data_scope, send_scope, requested_data_scope, requested_send_scope, scope_decided_at
		FROM plugin_access WHERE plugin_id=?`, pluginID).
		Scan(&state.DataScope, &state.SendScope, &state.RequestedDataScope,
			&state.RequestedSendScope, &state.ScopeDecidedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return PluginScopeState{}, false, nil
	}
	if err != nil {
		return PluginScopeState{}, false, err
	}
	state.DataScope = normalizeScope(state.DataScope)
	state.SendScope = normalizeScope(state.SendScope)
	return state, true, nil
}

// PluginScopes returns the effective scopes the host enforces. A plugin without
// a row is fully scoped.
func (s *Store) PluginScopes(ctx context.Context, pluginID string) (string, string, error) {
	state, found, err := s.PluginScopeState(ctx, pluginID)
	if err != nil || !found {
		return "scoped", "scoped", err
	}
	return state.DataScope, state.SendScope, nil
}

// SetPluginScope decides one granted scope. The decision time is recorded so a
// later manifest re-request cannot silently turn a denial into a pending grant.
func (s *Store) SetPluginScope(ctx context.Context, pluginID, column, scope string) error {
	if column != "data_scope" && column != "send_scope" {
		return errors.New("store: unknown scope column")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_access(plugin_id, mode, `+column+`, scope_decided_at, updated_at)
		VALUES (?, 'blacklist', ?, ?, ?)
		ON CONFLICT(plugin_id) DO UPDATE SET `+column+`=excluded.`+column+`,
			scope_decided_at=excluded.scope_decided_at, updated_at=excluded.updated_at`,
		pluginID, normalizeScope(scope), nowText(), nowText())
	return err
}

func normalizeScope(scope string) string {
	if strings.TrimSpace(scope) == "all" {
		return "all"
	}
	return "scoped"
}
func (s *Store) AddPluginAccessScope(ctx context.Context, pluginID, conversationID string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_access_scopes(plugin_id, scoped_conversation_id) VALUES (?, ?)
		ON CONFLICT(plugin_id, scoped_conversation_id) DO NOTHING`, pluginID, conversationID)
	return err
}

func (s *Store) DeletePluginAccessScope(ctx context.Context, pluginID, conversationID string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM plugin_access_scopes
		WHERE plugin_id=? AND scoped_conversation_id=?`, pluginID, conversationID)
	return err
}

// PluginAccessAllows answers the dispatch-time question. A plugin with no row
// uses blacklist semantics, and a whitelist with no scopes allows nothing.
func (s *Store) PluginAccessAllows(ctx context.Context, pluginID, conversationID string) (bool, error) {
	var mode string
	err := s.db.QueryRowContext(ctx,
		`SELECT mode FROM plugin_access WHERE plugin_id=?`, pluginID).Scan(&mode)
	if errors.Is(err, sql.ErrNoRows) {
		mode = "blacklist"
	} else if err != nil {
		return false, err
	}
	var listed int
	err = s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM plugin_access_scopes
		WHERE plugin_id=? AND scoped_conversation_id=?`,
		pluginID, conversationID).Scan(&listed)
	if err != nil {
		return false, err
	}
	if normalizeAccessMode(mode) == "whitelist" {
		return listed > 0, nil
	}
	return listed == 0, nil
}

// DeletePluginState removes every host-side row keyed by one plugin. Message,
// conversation, contact and audit history are global and stay untouched, and
// conversation scope rows are removed with the access row.
func (s *Store) DeletePluginState(ctx context.Context, pluginID string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, table := range []string{
		"plugin_access_scopes", "plugin_access", "plugin_capabilities", "plugin_config",
		"plugin_pages", "plugin_installations",
	} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+quoteIdentifier(table)+` WHERE plugin_id=?`, pluginID); err != nil {
			return err
		}
	}
	// A revoked plugin must not keep authorizations in either direction: as a
	// callee its tools disappear with it, and as a caller its grants would
	// silently come back if the id were reused.
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM plugin_tool_grants WHERE caller_plugin=? OR callee_plugin=?`, pluginID, pluginID); err != nil {
		return err
	}
	return tx.Commit()
}

func normalizeAccessMode(mode string) string {
	if strings.TrimSpace(mode) == "whitelist" {
		return "whitelist"
	}
	return "blacklist"
}
