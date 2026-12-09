package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// PluginConfig is the host-side settings document of one plugin. Values is a
// JSON object keyed by the property names of the plugin's settings schema.
type PluginConfig struct {
	PluginID  string          `json:"pluginId"`
	Values    json.RawMessage `json:"values"`
	UpdatedAt time.Time       `json:"updatedAt"`
}

// PluginConfigValues returns the stored settings object, or nil when the plugin
// has none yet.
func (s *Store) PluginConfigValues(ctx context.Context, pluginID string) (json.RawMessage, error) {
	var raw string
	err := s.db.QueryRowContext(ctx,
		`SELECT values_json FROM plugin_config WHERE plugin_id=?`,
		strings.TrimSpace(pluginID)).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	return json.RawMessage(raw), nil
}

// DeletePluginConfig removes the stored settings document of one plugin. It is
// the rollback of a first save whose push was refused: the plugin had no row
// before, so restoring it means leaving no row behind.
func (s *Store) DeletePluginConfig(ctx context.Context, pluginID string) error {
	pluginID = strings.TrimSpace(pluginID)
	if pluginID == "" {
		return errors.New("store: plugin id is required")
	}
	_, err := s.db.ExecContext(ctx, `DELETE FROM plugin_config WHERE plugin_id=?`, pluginID)
	return err
}

// SavePluginConfig replaces the whole settings object of one plugin.
func (s *Store) SavePluginConfig(ctx context.Context, pluginID string, values json.RawMessage) error {
	pluginID = strings.TrimSpace(pluginID)
	if pluginID == "" {
		return errors.New("store: plugin id is required")
	}
	if len(values) == 0 {
		values = json.RawMessage(`{}`)
	}
	if !json.Valid(values) {
		return errors.New("store: plugin config values are not valid JSON")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_config(plugin_id, values_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(plugin_id) DO UPDATE SET
			values_json=excluded.values_json, updated_at=excluded.updated_at`,
		pluginID, string(values), nowText())
	return err
}
