package store

import (
	"context"
	"database/sql"
	"time"

	"github.com/wisdomLei/relaybot/sdk/channel/protocol"
)

// PluginPage is one stored page row. Available is false while the plugin is
// stopped, disconnected or has not registered since the last host restart.
type PluginPage struct {
	PluginID  string
	PageID    string
	Version   string
	Title     string
	Icon      string
	URL       string
	Available bool
	UpdatedAt time.Time
}

// ReplacePluginPages atomically replaces one plugin's whole page table with the
// accepted descriptors. An empty list removes every page. The rows are written
// available=1: the caller has just accepted a registration or pages.update.
func (s *Store) ReplacePluginPages(ctx context.Context, pluginID, version string, pages []protocol.PageDescriptor) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, `DELETE FROM plugin_pages WHERE plugin_id=?`, pluginID); err != nil {
		return err
	}
	stamp := nowText()
	for _, page := range pages {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plugin_pages(plugin_id, page_id, version, title, icon, url, available, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, 1, ?)`,
			pluginID, page.ID, version, page.Title, page.Icon, page.URL, stamp); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// PluginPages returns one plugin's pages in stable page-id order.
func (s *Store) PluginPages(ctx context.Context, pluginID string) ([]PluginPage, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT plugin_id, page_id, version, title, icon, url, available, updated_at
		FROM plugin_pages WHERE plugin_id=? ORDER BY page_id`, pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PluginPage
	for rows.Next() {
		var page PluginPage
		var available int
		var updated string
		if err := rows.Scan(&page.PluginID, &page.PageID, &page.Version, &page.Title,
			&page.Icon, &page.URL, &available, &updated); err != nil {
			return nil, err
		}
		page.Available = scanBool(available)
		page.UpdatedAt = parseTime(updated)
		result = append(result, page)
	}
	return result, rows.Err()
}

// PluginPage returns one page row, if the plugin has it.
func (s *Store) PluginPage(ctx context.Context, pluginID, pageID string) (PluginPage, bool, error) {
	var page PluginPage
	var available int
	var updated string
	err := s.db.QueryRowContext(ctx, `
		SELECT plugin_id, page_id, version, title, icon, url, available, updated_at
		FROM plugin_pages WHERE plugin_id=? AND page_id=?`, pluginID, pageID).
		Scan(&page.PluginID, &page.PageID, &page.Version, &page.Title,
			&page.Icon, &page.URL, &available, &updated)
	if err == sql.ErrNoRows {
		return PluginPage{}, false, nil
	}
	if err != nil {
		return PluginPage{}, false, err
	}
	page.Available = scanBool(available)
	page.UpdatedAt = parseTime(updated)
	return page, true, nil
}

// SetPluginPagesAvailable flips one plugin's pages between available and
// unavailable. Rows are kept either way; only the display state changes.
func (s *Store) SetPluginPagesAvailable(ctx context.Context, pluginID string, available bool) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE plugin_pages SET available=? WHERE plugin_id=?`, boolInt(available), pluginID)
	return err
}

// MarkAllPluginPagesUnavailable runs at host startup: a persisted page table
// belongs to a plugin that has not registered in this process yet, so every
// page starts unavailable until the plugin comes online again.
func (s *Store) MarkAllPluginPagesUnavailable(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE plugin_pages SET available=0 WHERE available<>0`)
	return err
}

// DeletePluginPages removes one plugin's page rows (uninstall path).
func (s *Store) DeletePluginPages(ctx context.Context, pluginID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM plugin_pages WHERE plugin_id=?`, pluginID)
	return err
}
