package store

import (
	"context"
	"strings"
)

// GroupInfo aggregates every local name a group is known by: the conversation
// title captured from messages, and the contact record (remark, nickname or
// display name) written by the background name resolver. Host commands match
// user input against the whole list, so a group can be found by any of them.
type GroupInfo struct {
	ID    string
	Title string
	Names []string
}

func (s *Store) GroupInfos(ctx context.Context) ([]GroupInfo, error) {
	infos := make(map[string]*GroupInfo)
	order := make([]string, 0, 32)
	ensure := func(id string) *GroupInfo {
		id = strings.TrimSpace(id)
		if info, ok := infos[id]; ok {
			return info
		}
		info := &GroupInfo{ID: id}
		infos[id] = info
		order = append(order, id)
		return info
	}
	addName := func(info *GroupInfo, name string) {
		name = strings.TrimSpace(name)
		if name == "" {
			return
		}
		for _, existing := range info.Names {
			if existing == name {
				return
			}
		}
		info.Names = append(info.Names, name)
	}

	conversations, err := s.db.QueryContext(ctx, `
		SELECT id, title FROM conversations WHERE chat_type='group' ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for conversations.Next() {
		var id, title string
		if err := conversations.Scan(&id, &title); err != nil {
			conversations.Close()
			return nil, err
		}
		info := ensure(id)
		if trimmed := strings.TrimSpace(title); trimmed != "" {
			if info.Title == "" {
				info.Title = trimmed
			}
			addName(info, trimmed)
		}
	}
	if err := conversations.Err(); err != nil {
		conversations.Close()
		return nil, err
	}
	conversations.Close()

	contacts, err := s.db.QueryContext(ctx, `
		SELECT username, remark, display_name, nickname FROM contacts
		WHERE kind='group' ORDER BY username`)
	if err != nil {
		return nil, err
	}
	defer contacts.Close()
	for contacts.Next() {
		var username, remark, display, nickname string
		if err := contacts.Scan(&username, &remark, &display, &nickname); err != nil {
			return nil, err
		}
		info := ensure(username)
		for _, name := range []string{remark, display, nickname} {
			addName(info, name)
			if info.Title == "" {
				if trimmed := strings.TrimSpace(name); trimmed != "" {
					info.Title = trimmed
				}
			}
		}
	}
	if err := contacts.Err(); err != nil {
		return nil, err
	}

	result := make([]GroupInfo, 0, len(order))
	for _, id := range order {
		result = append(result, *infos[id])
	}
	return result, nil
}

// FindContactsByName returns usernames whose any stored name equals the query.
// Host commands use it to resolve a member written as a nickname outside a
// group context.
func (s *Store) FindContactsByName(ctx context.Context, name string) ([]string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return nil, nil
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT username FROM contacts
		WHERE display_name=? COLLATE NOCASE OR remark=? COLLATE NOCASE OR nickname=? COLLATE NOCASE
		ORDER BY username`, name, name, name)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []string
	for rows.Next() {
		var username string
		if err := rows.Scan(&username); err != nil {
			return nil, err
		}
		result = append(result, username)
	}
	return result, rows.Err()
}
