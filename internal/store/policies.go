package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"relaybot/internal/domain"
)

// EffectivePluginPolicies returns the routing policy for every plugin that has
// a row for the default scope or for one group. A group row overrides only the
// fields it explicitly sets: enabled_set=0 means "follow the global switch",
// and mention=inherit means "follow the global wake policy". Plugins without a
// row are absent from the map and keep the legacy behaviour (enabled,
// mention=inherit).
func (s *Store) EffectivePluginPolicies(ctx context.Context, groupID string) (map[string]domain.PluginGroupPolicy, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT plugin_id, group_id, enabled, enabled_set, mention FROM plugin_group_policies
		WHERE group_id IN ('', ?)
		ORDER BY CASE WHEN group_id='' THEN 0 ELSE 1 END`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	defaults := make(map[string]domain.PluginGroupPolicy)
	result := make(map[string]domain.PluginGroupPolicy)
	for rows.Next() {
		var item domain.PluginGroupPolicy
		var enabled, enabledSet int
		if err := rows.Scan(&item.PluginID, &item.GroupID, &enabled, &enabledSet, &item.Mention); err != nil {
			return nil, err
		}
		item.Enabled = scanBool(enabled)
		item.EnabledSet = enabledSet != 0
		item.Mention = domain.NormalizeMention(item.Mention)
		if item.GroupID == "" {
			item.EnabledSet = true
			defaults[item.PluginID] = item
			result[item.PluginID] = item
			continue
		}
		fallback, hasDefault := defaults[item.PluginID]
		if !item.EnabledSet {
			item.Enabled = true
			if hasDefault {
				item.Enabled = fallback.Enabled
			}
		}
		if item.Mention == domain.MentionInherit && hasDefault {
			item.Mention = fallback.Mention
		}
		result[item.PluginID] = item
	}
	return result, rows.Err()
}

// ListPluginPolicies returns every configured policy row for one plugin,
// including the default row (GroupID "").
func (s *Store) ListPluginPolicies(ctx context.Context, pluginID string) ([]domain.PluginGroupPolicy, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT plugin_id, group_id, enabled, enabled_set, mention FROM plugin_group_policies
		WHERE plugin_id=? ORDER BY group_id<>'', group_id`, pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.PluginGroupPolicy
	for rows.Next() {
		var item domain.PluginGroupPolicy
		var enabled, enabledSet int
		if err := rows.Scan(&item.PluginID, &item.GroupID, &enabled, &enabledSet, &item.Mention); err != nil {
			return nil, err
		}
		item.Enabled = scanBool(enabled)
		item.EnabledSet = enabledSet != 0
		item.Mention = domain.NormalizeMention(item.Mention)
		if item.GroupID == "" {
			item.EnabledSet = true
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) GetPluginPolicy(ctx context.Context, pluginID, groupID string) (domain.PluginGroupPolicy, bool, error) {
	var item domain.PluginGroupPolicy
	var enabled, enabledSet int
	err := s.db.QueryRowContext(ctx, `
		SELECT plugin_id, group_id, enabled, enabled_set, mention FROM plugin_group_policies
		WHERE plugin_id=? AND group_id=?`, pluginID, groupID).
		Scan(&item.PluginID, &item.GroupID, &enabled, &enabledSet, &item.Mention)
	if errors.Is(err, sql.ErrNoRows) {
		return item, false, nil
	}
	if err != nil {
		return item, false, err
	}
	item.Enabled = scanBool(enabled)
	item.EnabledSet = enabledSet != 0
	item.Mention = domain.NormalizeMention(item.Mention)
	if item.GroupID == "" {
		item.EnabledSet = true
	}
	return item, true, nil
}

// SetPluginPolicy writes an explicit policy row. A group row created this way
// overrides both switches, which is the historical behaviour.
func (s *Store) SetPluginPolicy(ctx context.Context, pluginID, groupID string, enabled bool, mention string) error {
	return s.SetPluginPolicyOverride(ctx, pluginID, groupID, &enabled, mention)
}

// SetPluginPolicyOverride writes a group exception. A nil enabled leaves the
// switch on "follow the global state"; mention=inherit follows the global wake
// policy. The plugin-wide default row always stores both values explicitly.
func (s *Store) SetPluginPolicyOverride(ctx context.Context, pluginID, groupID string, enabled *bool, mention string) error {
	if strings.TrimSpace(pluginID) == "" {
		return errors.New("plugin ID is empty")
	}
	explicit := enabled != nil
	enabledValue := true
	if explicit {
		enabledValue = *enabled
	}
	if strings.TrimSpace(groupID) == "" {
		explicit = true
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_group_policies(plugin_id, group_id, enabled, enabled_set, mention, updated_at)
		VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(plugin_id, group_id) DO UPDATE SET
			enabled=excluded.enabled, enabled_set=excluded.enabled_set,
			mention=excluded.mention, updated_at=excluded.updated_at`,
		pluginID, groupID, boolInt(enabledValue), boolInt(explicit), domain.NormalizeMention(mention), nowText())
	return err
}

func (s *Store) DeletePluginPolicy(ctx context.Context, pluginID, groupID string) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM plugin_group_policies WHERE plugin_id=? AND group_id=?", pluginID, groupID)
	return err
}

// DeleteGroupException removes a group's whole exception for one plugin: its
// policy row, plugin admin grants and member exceptions. Group-level admins
// are not touched because they belong to the group, not the plugin.
func (s *Store) DeleteGroupException(ctx context.Context, pluginID, groupID string) error {
	pluginID = strings.TrimSpace(pluginID)
	groupID = strings.TrimSpace(groupID)
	if pluginID == "" || groupID == "" {
		return errors.New("plugin and group are required")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM plugin_group_policies WHERE plugin_id=? AND group_id=?", pluginID, groupID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM plugin_admins WHERE plugin_id=? AND group_id=?", pluginID, groupID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx,
		"DELETE FROM acl_rules WHERE plugin_id=? AND group_id=? AND scope='member'", pluginID, groupID); err != nil {
		return err
	}
	return tx.Commit()
}

// PolicyGroupIDs lists group IDs that have at least one policy row, so the
// permissions page can show groups that never produced an inbound message.
func (s *Store) PolicyGroupIDs(ctx context.Context) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT group_id FROM plugin_group_policies WHERE group_id<>'' ORDER BY group_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var groupID string
		if err := rows.Scan(&groupID); err != nil {
			return nil, err
		}
		result = append(result, groupID)
	}
	return result, rows.Err()
}
