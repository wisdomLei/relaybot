package store

import (
	"context"
	"errors"
	"strings"
	"time"
)

// PluginAdmin grants one member control over a single plugin inside one group.
// It is the narrowest role: no other group, no other plugin, and it may never
// create further administrators.
type PluginAdmin struct {
	PluginID  string
	GroupID   string
	Username  string
	CreatedAt time.Time
}

func (s *Store) SetPluginAdmin(ctx context.Context, pluginID, groupID, username string) error {
	pluginID = strings.TrimSpace(pluginID)
	groupID = strings.TrimSpace(groupID)
	username = strings.TrimSpace(username)
	if pluginID == "" || groupID == "" || username == "" {
		return errors.New("plugin admin requires plugin, group and member")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_admins(plugin_id, group_id, username, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(plugin_id, group_id, username) DO NOTHING`,
		pluginID, groupID, username, nowText())
	return err
}

func (s *Store) DeletePluginAdmin(ctx context.Context, pluginID, groupID, username string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM plugin_admins WHERE plugin_id=? AND group_id=? AND username=?`,
		strings.TrimSpace(pluginID), strings.TrimSpace(groupID), strings.TrimSpace(username))
	return err
}

// ListPluginAdmins returns grants for one plugin. An empty groupID means "all
// groups"; an empty pluginID means "all plugins".
func (s *Store) ListPluginAdmins(ctx context.Context, pluginID, groupID string) ([]PluginAdmin, error) {
	query := `SELECT plugin_id, group_id, username, created_at FROM plugin_admins WHERE 1=1`
	var args []any
	if pluginID = strings.TrimSpace(pluginID); pluginID != "" {
		query += " AND plugin_id=?"
		args = append(args, pluginID)
	}
	if groupID = strings.TrimSpace(groupID); groupID != "" {
		query += " AND group_id=?"
		args = append(args, groupID)
	}
	query += " ORDER BY group_id, plugin_id, username"
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PluginAdmin
	for rows.Next() {
		var item PluginAdmin
		var created string
		if err := rows.Scan(&item.PluginID, &item.GroupID, &item.Username, &created); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(created)
		result = append(result, item)
	}
	return result, rows.Err()
}

// PluginAdminGroups lists every plugin grant held by one member, across all
// groups. The permission resolver uses it to work in private chats.
func (s *Store) PluginAdminGroups(ctx context.Context, username string) ([]PluginAdmin, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT plugin_id, group_id, username, created_at FROM plugin_admins
		WHERE username=? ORDER BY group_id, plugin_id`, strings.TrimSpace(username))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PluginAdmin
	for rows.Next() {
		var item PluginAdmin
		var created string
		if err := rows.Scan(&item.PluginID, &item.GroupID, &item.Username, &created); err != nil {
			return nil, err
		}
		item.CreatedAt = parseTime(created)
		result = append(result, item)
	}
	return result, rows.Err()
}

// GroupAdminGroups lists groups where the member holds the local "admin" role.
func (s *Store) GroupAdminGroups(ctx context.Context, username string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT DISTINCT group_id FROM local_roles
		WHERE username=? AND lower(role_name)='admin' ORDER BY group_id`,
		strings.TrimSpace(username))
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
