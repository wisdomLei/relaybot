package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
)

// PluginCapability is one host service a plugin applied for, together with the
// administrator's decision. A row exists only while the plugin keeps asking for
// the service: the manifest is the source of truth for the request set.
type PluginCapability struct {
	PluginID    string    `json:"pluginId"`
	Capability  string    `json:"capability"`
	Granted     bool      `json:"granted"`
	RequestedAt time.Time `json:"requestedAt"`
	// DecidedAt is zero while the administrator has not decided yet.
	DecidedAt time.Time `json:"decidedAt,omitempty"`
}

// Decided reports whether an administrator has made a choice for this row.
func (c PluginCapability) Decided() bool { return !c.DecidedAt.IsZero() }

// SyncPluginCapabilities reconciles the stored rows with the services a plugin
// declared in its manifest. New names become pending rows, names the plugin no
// longer declares are dropped, and an existing decision always survives a
// plugin restart or upgrade.
func (s *Store) SyncPluginCapabilities(ctx context.Context, pluginID string, requested []string) error {
	pluginID = strings.TrimSpace(pluginID)
	if pluginID == "" {
		return errors.New("store: plugin id is required")
	}
	wanted := make(map[string]bool, len(requested))
	for _, capability := range requested {
		if capability = strings.TrimSpace(capability); capability != "" {
			wanted[capability] = true
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()

	rows, err := tx.QueryContext(ctx,
		`SELECT capability FROM plugin_capabilities WHERE plugin_id=?`, pluginID)
	if err != nil {
		return err
	}
	var stale []string
	for rows.Next() {
		var capability string
		if err := rows.Scan(&capability); err != nil {
			_ = rows.Close()
			return err
		}
		if !wanted[capability] {
			stale = append(stale, capability)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return err
	}
	_ = rows.Close()

	now := nowText()
	for _, capability := range stale {
		if _, err := tx.ExecContext(ctx,
			`DELETE FROM plugin_capabilities WHERE plugin_id=? AND capability=?`,
			pluginID, capability); err != nil {
			return err
		}
	}
	for capability := range wanted {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plugin_capabilities(plugin_id, capability, granted, requested_at)
			VALUES (?, ?, 0, ?)
			ON CONFLICT(plugin_id, capability) DO NOTHING`,
			pluginID, capability, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ListPluginCapabilities returns every requested service of one plugin in a
// stable order.
func (s *Store) ListPluginCapabilities(ctx context.Context, pluginID string) ([]PluginCapability, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT plugin_id, capability, granted, requested_at, decided_at
		FROM plugin_capabilities WHERE plugin_id=? ORDER BY capability`,
		strings.TrimSpace(pluginID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PluginCapability
	for rows.Next() {
		item, err := scanPluginCapability(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// ListPendingCapabilities returns every undecided request, grouped by plugin in
// stable order. The panel renders one authorization dialog from this list.
func (s *Store) ListPendingCapabilities(ctx context.Context) ([]PluginCapability, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT plugin_id, capability, granted, requested_at, decided_at
		FROM plugin_capabilities WHERE decided_at IS NULL
		ORDER BY plugin_id, capability`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PluginCapability
	for rows.Next() {
		item, err := scanPluginCapability(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

// SetPluginCapability records one administrator decision. A pending row becomes
// decided; an already decided row is updated. requested is false when the
// plugin no longer declares the service, which means there is nothing to store.
func (s *Store) SetPluginCapability(ctx context.Context, pluginID, capability string, granted bool) error {
	pluginID = strings.TrimSpace(pluginID)
	capability = strings.TrimSpace(capability)
	if pluginID == "" || capability == "" {
		return errors.New("store: plugin id and capability are required")
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE plugin_capabilities SET granted=?, decided_at=?
		WHERE plugin_id=? AND capability=?`,
		boolInt(granted), nowText(), pluginID, capability)
	return err
}

// RevokePluginCapabilities marks every requested service of one plugin as
// denied. It returns the capabilities that were not denied already, so the
// caller can audit exactly what changed.
func (s *Store) RevokePluginCapabilities(ctx context.Context, pluginID string) ([]PluginCapability, error) {
	current, err := s.ListPluginCapabilities(ctx, pluginID)
	if err != nil {
		return nil, err
	}
	changed := make([]PluginCapability, 0, len(current))
	for _, item := range current {
		if item.Granted && item.Decided() {
			changed = append(changed, item)
		}
	}
	now := nowText()
	if _, err := s.db.ExecContext(ctx, `
		UPDATE plugin_capabilities SET granted=0, decided_at=?
		WHERE plugin_id=? AND (granted<>0 OR decided_at IS NULL)`,
		now, strings.TrimSpace(pluginID)); err != nil {
		return nil, err
	}
	return changed, nil
}

// PluginCapabilityState answers the runtime question in one call: is this
// service granted, and does the plugin still have undecided requests? A
// plugin with an open decision is pending regardless of the granted rows, so
// the caller must refuse everything while pending is true.
func (s *Store) PluginCapabilityState(ctx context.Context, pluginID, capability string) (granted, pending bool, err error) {
	pluginID = strings.TrimSpace(pluginID)
	capability = strings.TrimSpace(capability)
	var decided sql.NullString
	var value int
	err = s.db.QueryRowContext(ctx, `
		SELECT granted, decided_at FROM plugin_capabilities
		WHERE plugin_id=? AND capability=?`, pluginID, capability).Scan(&value, &decided)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		// The plugin never declared the service, so it can never be granted.
		granted = false
	case err != nil:
		return false, false, err
	default:
		granted = value != 0 && decided.Valid && decided.String != ""
	}
	var open int
	if err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM plugin_capabilities
		WHERE plugin_id=? AND decided_at IS NULL`, pluginID).Scan(&open); err != nil {
		return false, false, err
	}
	return granted, open > 0, nil
}

// PluginHasPendingCapabilities reports whether an administrator still has to
// decide something for this plugin.
func (s *Store) PluginHasPendingCapabilities(ctx context.Context, pluginID string) (bool, error) {
	var open int
	err := s.db.QueryRowContext(ctx, `
		SELECT COUNT(*) FROM plugin_capabilities
		WHERE plugin_id=? AND decided_at IS NULL`, strings.TrimSpace(pluginID)).Scan(&open)
	return open > 0, err
}

func scanPluginCapability(rows *sql.Rows) (PluginCapability, error) {
	var item PluginCapability
	var granted int
	var requestedAt string
	var decidedAt sql.NullString
	if err := rows.Scan(&item.PluginID, &item.Capability, &granted,
		&requestedAt, &decidedAt); err != nil {
		return PluginCapability{}, err
	}
	item.Granted = scanBool(granted)
	item.RequestedAt = parseTime(requestedAt)
	if decidedAt.Valid && decidedAt.String != "" {
		item.DecidedAt = parseTime(decidedAt.String)
	}
	return item, nil
}
