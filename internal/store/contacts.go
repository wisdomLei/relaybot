package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/wisdomLei/relaybot/internal/domain"
)

var ErrInvalidContactSelector = errors.New("invalid contact selector")

// FindContact implements the Golem v1 selector contract. Matching is always on
// complete values and result ties are resolved by username, never by row order.
func (s *Store) FindContact(ctx context.Context, selector string) (domain.Contact, bool, error) {
	selector = strings.TrimSpace(selector)
	if selector == "" {
		return domain.Contact{}, false, fmt.Errorf("%w: selector is empty", ErrInvalidContactSelector)
	}
	strategy := "username"
	value := selector
	if strings.Contains(selector, "::") {
		parts := strings.SplitN(selector, "::", 2)
		strategy = strings.ToLower(strings.TrimSpace(parts[0]))
		value = strings.TrimSpace(parts[1])
		switch strategy {
		case "username", "nickname", "remark":
		default:
			return domain.Contact{}, false, fmt.Errorf(
				"%w: unknown selector prefix %q", ErrInvalidContactSelector, parts[0])
		}
	}
	if value == "" {
		return domain.Contact{}, false, fmt.Errorf(
			"%w: selector value is empty", ErrInvalidContactSelector)
	}

	column := "username"
	switch strategy {
	case "nickname":
		column = "display_name"
	case "remark":
		column = "remark"
	}
	var contact domain.Contact
	err := s.db.QueryRowContext(ctx, `
		SELECT username, display_name, kind, remark FROM contacts
		WHERE `+column+`=?
		ORDER BY username COLLATE BINARY ASC LIMIT 1`, value).
		Scan(&contact.Username, &contact.DisplayName, &contact.Kind, &contact.Remark)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Contact{}, false, nil
	}
	if err != nil {
		return domain.Contact{}, false, err
	}
	return contact, true, nil
}
