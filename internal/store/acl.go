package store

import (
	"context"
	"database/sql"

	"relaybot/internal/domain"
)

func (s *Store) ACLRules(ctx context.Context, pluginID string) ([]domain.ACLRule, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, plugin_id, effect, scope, group_id, subject, created_at
		FROM acl_rules WHERE plugin_id=? ORDER BY id`, pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.ACLRule
	for rows.Next() {
		var item domain.ACLRule
		var created string
		if err := rows.Scan(&item.ID, &item.PluginID, &item.Effect, &item.Scope,
			&item.GroupID, &item.Subject, &created); err != nil {
			return nil, err
		}
		item.Created = parseTime(created)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) ReplaceACLRules(ctx context.Context, pluginID string, rules []domain.ACLRule) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM acl_rules WHERE plugin_id=?", pluginID); err != nil {
		return err
	}
	now := nowText()
	for _, rule := range rules {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO acl_rules(plugin_id, effect, scope, group_id, subject, created_at)
			VALUES (?, ?, ?, ?, ?, ?)`,
			pluginID, rule.Effect, rule.Scope, rule.GroupID, rule.Subject, now); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// AddACLRule appends one rule without rewriting the whole plugin ACL. The
// permissions page uses it so a concurrent edit in the raw textarea is not
// silently clobbered by an unrelated single-member change.
func (s *Store) AddACLRule(ctx context.Context, rule domain.ACLRule) (int64, error) {
	result, err := s.db.ExecContext(ctx, `
		INSERT INTO acl_rules(plugin_id, effect, scope, group_id, subject, created_at)
		VALUES (?, ?, ?, ?, ?, ?)`,
		rule.PluginID, rule.Effect, rule.Scope, rule.GroupID, rule.Subject, nowText())
	if err != nil {
		return 0, err
	}
	return result.LastInsertId()
}

// DeleteACLRule removes one rule, scoped to its plugin so an ID from another
// plugin cannot be used through the form.
func (s *Store) DeleteACLRule(ctx context.Context, pluginID string, id int64) error {
	_, err := s.db.ExecContext(ctx,
		"DELETE FROM acl_rules WHERE id=? AND plugin_id=?", id, pluginID)
	return err
}

func (s *Store) Roles(ctx context.Context, groupID, username string) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT role_name FROM local_roles WHERE group_id=? AND username=? ORDER BY role_name`,
		groupID, username)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var role string
		if err := rows.Scan(&role); err != nil {
			return nil, err
		}
		result = append(result, role)
	}
	return result, rows.Err()
}

func (s *Store) ListRoles(ctx context.Context, groupID string) ([]DomainRole, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, group_id, username, role_name FROM local_roles
		WHERE (?='' OR group_id=?) ORDER BY group_id, username, role_name`, groupID, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []DomainRole
	for rows.Next() {
		var item DomainRole
		if err := rows.Scan(&item.ID, &item.GroupID, &item.Username, &item.RoleName); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

type DomainRole struct {
	ID       int64
	GroupID  string
	Username string
	RoleName string
}

func (s *Store) DeleteRole(ctx context.Context, groupID, username, role string) error {
	_, err := s.db.ExecContext(ctx, `
		DELETE FROM local_roles WHERE group_id=? AND username=? AND role_name=?`,
		groupID, username, role)
	return err
}

func (s *Store) SetRole(ctx context.Context, groupID, username, role string) error {
	if role == "" {
		_, err := s.db.ExecContext(ctx, `
			DELETE FROM local_roles WHERE group_id=? AND username=?`, groupID, username)
		return err
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO local_roles(group_id, username, role_name, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(group_id, username, role_name) DO NOTHING`,
		groupID, username, role, nowText())
	return err
}

func (s *Store) AllACLRules(ctx context.Context, pluginIDs []string) (map[string][]domain.ACLRule, error) {
	result := make(map[string][]domain.ACLRule, len(pluginIDs))
	for _, id := range pluginIDs {
		rules, err := s.ACLRules(ctx, id)
		if err != nil {
			return nil, err
		}
		result[id] = rules
	}
	return result, nil
}

func AclAllows(rules []domain.ACLRule, roles []string, chatType, groupID, senderID string) bool {
	if chatType != domain.ChatGroup {
		for _, rule := range rules {
			if rule.Effect != "deny" {
				continue
			}
			if rule.GroupID != "" {
				continue
			}
			switch rule.Scope {
			case "member":
				if rule.Subject != "" && rule.Subject == senderID {
					return false
				}
			case "role":
				if rule.Subject == "" {
					return false
				}
				for _, role := range roles {
					if role == rule.Subject {
						return false
					}
				}
			case "group":
				if rule.Subject == "" || rule.Subject == senderID {
					return false
				}
			}
		}
		return true
	}

	// Explicit deny always wins, including when a matching allow rule exists.
	for _, rule := range rules {
		if rule.Effect != "deny" {
			continue
		}
		switch rule.Scope {
		case "group":
			if rule.GroupID == "" || rule.GroupID == groupID {
				return false
			}
		case "member":
			if rule.GroupID != "" && rule.GroupID != groupID {
				continue
			}
			if rule.Subject == "" || rule.Subject == senderID {
				return false
			}
		case "role":
			if rule.GroupID != "" && rule.GroupID != groupID {
				continue
			}
			if rule.Subject == "" {
				return false
			}
			for _, role := range roles {
				if role == rule.Subject {
					return false
				}
			}
		}
	}

	groupAllowRules := 0
	groupAllowed := false
	memberAllowRules := 0
	memberAllowed := false
	for _, rule := range rules {
		if rule.Effect != "allow" {
			continue
		}
		switch rule.Scope {
		case "group":
			groupAllowRules++
			if rule.GroupID == "" || rule.GroupID == groupID {
				groupAllowed = true
			}
		case "member":
			// Member allow lists are scoped to their group. A rule for another
			// group must not make this group's member list non-empty.
			if rule.GroupID != "" && rule.GroupID != groupID {
				continue
			}
			memberAllowRules++
			if rule.Subject == "" || rule.Subject == senderID {
				memberAllowed = true
			}
		case "role":
			if rule.GroupID != "" && rule.GroupID != groupID {
				continue
			}
			memberAllowRules++
			if rule.Subject == "" {
				memberAllowed = true
				continue
			}
			for _, role := range roles {
				if role == rule.Subject {
					memberAllowed = true
					break
				}
			}
		}
	}
	if groupAllowRules > 0 && !groupAllowed {
		return false
	}
	if memberAllowRules > 0 && !memberAllowed {
		return false
	}
	return true
}

func (s *Store) GetAdminPassword(ctx context.Context) (string, error) {
	var hash string
	err := s.db.QueryRowContext(ctx, "SELECT password_hash FROM admins LIMIT 1").Scan(&hash)
	if err == sql.ErrNoRows {
		return "", nil
	}
	return hash, err
}
