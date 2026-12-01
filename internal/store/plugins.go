package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"relaybot/internal/domain"
	"relaybot/internal/pluginabi"
)

func (s *Store) ListPlugins(ctx context.Context) ([]domain.Plugin, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, author, version, install_dir, executable, sha256,
		       manifest_json, descriptor_json, enabled, builtin, system, sort_order,
		       timeout_seconds, concurrency, status, last_error, created_at, updated_at
		FROM plugins ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.Plugin
	for rows.Next() {
		item, err := scanPlugin(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) ListEnabledPlugins(ctx context.Context) ([]domain.Plugin, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, name, description, author, version, install_dir, executable, sha256,
		       manifest_json, descriptor_json, enabled, builtin, system, sort_order,
		       timeout_seconds, concurrency, status, last_error, created_at, updated_at
		FROM plugins WHERE enabled=1 ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.Plugin
	for rows.Next() {
		item, err := scanPlugin(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) GetPlugin(ctx context.Context, id string) (domain.Plugin, bool, error) {
	row := s.db.QueryRowContext(ctx, `
		SELECT id, name, description, author, version, install_dir, executable, sha256,
		       manifest_json, descriptor_json, enabled, builtin, system, sort_order,
		       timeout_seconds, concurrency, status, last_error, created_at, updated_at
		FROM plugins WHERE id=?`, id)
	item, err := scanPlugin(row)
	if errors.Is(err, sql.ErrNoRows) {
		return domain.Plugin{}, false, nil
	}
	return item, err == nil, err
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanPlugin(scanner rowScanner) (domain.Plugin, error) {
	var item domain.Plugin
	var enabled, builtin, system int
	var created, updated string
	err := scanner.Scan(&item.ID, &item.Name, &item.Description, &item.Author,
		&item.Version, &item.InstallDir, &item.Executable, &item.SHA256,
		&item.ManifestJSON, &item.DescriptorJSON, &enabled, &builtin, &system, &item.SortOrder,
		&item.TimeoutSeconds, &item.Concurrency, &item.Status, &item.LastError,
		&created, &updated)
	if err != nil {
		return item, err
	}
	item.Enabled = scanBool(enabled)
	item.Builtin = scanBool(builtin)
	item.System = scanBool(system)
	item.CreatedAt = parseTime(created)
	item.UpdatedAt = parseTime(updated)
	return item, nil
}

func (s *Store) UpsertPlugin(ctx context.Context, plugin domain.Plugin) error {
	if plugin.ID == "" {
		return errors.New("plugin ID is empty")
	}
	now := nowText()
	if plugin.CreatedAt.IsZero() {
		plugin.CreatedAt = time.Now()
	}
	if plugin.TimeoutSeconds <= 0 {
		plugin.TimeoutSeconds = 15
	}
	if plugin.Concurrency <= 0 {
		plugin.Concurrency = 4
	}
	if plugin.Status == "" {
		plugin.Status = "stopped"
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	var existingVersion, existingSHA string
	err = tx.QueryRowContext(ctx, "SELECT version, sha256 FROM plugins WHERE id=?", plugin.ID).
		Scan(&existingVersion, &existingSHA)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO plugins(
			id, name, description, author, version, install_dir, executable, sha256,
			manifest_json, descriptor_json, enabled, builtin, system, sort_order, timeout_seconds,
			concurrency, status, last_error, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET
			name=excluded.name, description=excluded.description, author=excluded.author,
			version=excluded.version, install_dir=excluded.install_dir,
			executable=excluded.executable, sha256=excluded.sha256,
			manifest_json=excluded.manifest_json, descriptor_json=excluded.descriptor_json,
			enabled=excluded.enabled, builtin=excluded.builtin, system=excluded.system,
			sort_order=excluded.sort_order,
			timeout_seconds=excluded.timeout_seconds, concurrency=excluded.concurrency,
			status=excluded.status, last_error=excluded.last_error, updated_at=excluded.updated_at`,
		plugin.ID, plugin.Name, plugin.Description, plugin.Author, plugin.Version,
		plugin.InstallDir, plugin.Executable, plugin.SHA256, plugin.ManifestJSON,
		plugin.DescriptorJSON, boolInt(plugin.Enabled), boolInt(plugin.Builtin), boolInt(plugin.System),
		plugin.SortOrder, plugin.TimeoutSeconds, plugin.Concurrency, plugin.Status,
		plugin.LastError, formatTime(plugin.CreatedAt), now); err != nil {
		return err
	}
	versionUnchanged := err == nil && existingVersion == plugin.Version && existingSHA == plugin.SHA256
	if versionUnchanged {
		return tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, "UPDATE plugin_versions SET active=0 WHERE plugin_id=?", plugin.ID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `
		INSERT INTO plugin_versions(plugin_id, version, install_dir, executable, sha256,
			manifest_json, active, installed_at) VALUES (?, ?, ?, ?, ?, ?, 1, ?)`,
		plugin.ID, plugin.Version, plugin.InstallDir, plugin.Executable, plugin.SHA256,
		plugin.ManifestJSON, now); err != nil {
		return err
	}
	return tx.Commit()
}

func (s *Store) ReplacePluginRoutes(ctx context.Context, pluginID string, keywords []domain.KeywordSpec, commands []domain.CommandSpec) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM plugin_keywords WHERE plugin_id=?", pluginID); err != nil {
		return err
	}
	for index, keyword := range keywords {
		if keyword.Keyword == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plugin_keywords(plugin_id, keyword, alias, sort_order)
			VALUES (?, ?, ?, ?)`, pluginID, keyword.Keyword, keyword.Alias, index); err != nil {
			return err
		}
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM plugin_commands WHERE plugin_id=?", pluginID); err != nil {
		return err
	}
	for _, command := range commands {
		aliases, _ := json.Marshal(command.Aliases)
		path, _ := json.Marshal(command.Path)
		scope := "user"
		if command.Scope == pluginabi.ScopeOwner {
			scope = "owner"
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plugin_commands(plugin_id, root, aliases_json, scope, schema_json, path_json)
			VALUES (?, ?, ?, ?, ?, ?)`, pluginID, command.Root, string(aliases), scope, command.SchemaJSON, string(path)); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// ReplacePluginKeywords updates only panel-owned keyword routing. Descriptor
// command metadata is preserved.
func (s *Store) ReplacePluginKeywords(ctx context.Context, pluginID string, keywords []domain.KeywordSpec) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, "DELETE FROM plugin_keywords WHERE plugin_id=?", pluginID); err != nil {
		return err
	}
	for index, keyword := range keywords {
		if strings.TrimSpace(keyword.Keyword) == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO plugin_keywords(plugin_id, keyword, alias, sort_order)
			VALUES (?, ?, ?, ?)`, pluginID, strings.TrimSpace(keyword.Keyword), keyword.Alias, index); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) PluginKeywords(ctx context.Context, pluginID string) ([]domain.KeywordSpec, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, keyword, alias FROM plugin_keywords
		WHERE plugin_id=? ORDER BY sort_order, id`, pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.KeywordSpec
	for rows.Next() {
		var item domain.KeywordSpec
		if err := rows.Scan(&item.ID, &item.Keyword, &item.Alias); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) UpdatePluginSettings(ctx context.Context, id string, sortOrder, timeout, concurrency int, enabled bool) error {
	if timeout < 1 {
		timeout = 1
	}
	if concurrency < 1 {
		concurrency = 1
	}
	if concurrency > 16 {
		concurrency = 16
	}
	_, err := s.db.ExecContext(ctx, `
		UPDATE plugins SET sort_order=?, timeout_seconds=?, concurrency=?, enabled=?,
			updated_at=? WHERE id=?`,
		sortOrder, timeout, concurrency, boolInt(enabled), nowText(), id)
	return err
}

func (s *Store) UpdatePluginEnabled(ctx context.Context, id string, enabled bool) error {
	_, err := s.db.ExecContext(ctx,
		"UPDATE plugins SET enabled=?, updated_at=? WHERE id=?",
		boolInt(enabled), nowText(), id)
	return err
}

// SetPluginSortOrders writes the display order of every listed plugin in one
// transaction. index 0 becomes sort_order 10, index 1 becomes 20, and so on,
// leaving room to insert a plugin between two cards later.
func (s *Store) SetPluginSortOrders(ctx context.Context, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := nowText()
	for index, id := range ids {
		if _, err := tx.ExecContext(ctx,
			"UPDATE plugins SET sort_order=?, updated_at=? WHERE id=?",
			(index+1)*10, now, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) UpdatePluginStatus(ctx context.Context, id, status, lastError string) error {
	_, err := s.db.ExecContext(ctx, `
		UPDATE plugins SET status=?, last_error=?, updated_at=? WHERE id=?`,
		status, lastError, nowText(), id)
	return err
}

func (s *Store) DeletePlugin(ctx context.Context, id string) error {
	_, err := s.db.ExecContext(ctx, "DELETE FROM plugins WHERE id=? AND builtin=0 AND system=0", id)
	return err
}

func (s *Store) PluginConfig(ctx context.Context, id string) ([]byte, bool, error) {
	var value string
	err := s.db.QueryRowContext(ctx,
		"SELECT config_json FROM plugin_configs WHERE plugin_id=?", id).Scan(&value)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return []byte(value), err == nil, err
}

func (s *Store) SetPluginConfig(ctx context.Context, id string, value []byte) error {
	if len(value) == 0 {
		value = []byte("{}")
	}
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO plugin_configs(plugin_id, config_json, updated_at) VALUES (?, ?, ?)
		ON CONFLICT(plugin_id) DO UPDATE SET config_json=excluded.config_json,
			updated_at=excluded.updated_at`, id, string(value), nowText())
	return err
}

func (s *Store) PluginVersionHistory(ctx context.Context, id string) ([]domain.PluginVersion, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT id, plugin_id, version, install_dir, executable, sha256, manifest_json,
		       active, installed_at FROM plugin_versions
		WHERE plugin_id=? ORDER BY installed_at DESC`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.PluginVersion
	for rows.Next() {
		var item domain.PluginVersion
		var active int
		var installed string
		if err := rows.Scan(&item.ID, &item.PluginID, &item.Version, &item.InstallDir,
			&item.Executable, &item.SHA256, &item.ManifestJSON, &active, &installed); err != nil {
			return nil, err
		}
		item.Active = scanBool(active)
		item.InstalledAt = parseTime(installed)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) CommandDefinitions(ctx context.Context) ([]commandDefinitionRow, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.plugin_id, c.root, c.aliases_json, c.scope, c.path_json
		FROM plugin_commands c JOIN plugins p ON p.id=c.plugin_id
		WHERE p.enabled=1 ORDER BY p.sort_order, p.id, c.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []commandDefinitionRow
	for rows.Next() {
		var item commandDefinitionRow
		if err := rows.Scan(&item.PluginID, &item.Root, &item.AliasesJSON, &item.Scope, &item.PathJSON); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

type commandDefinitionRow struct {
	PluginID    string
	Root        string
	AliasesJSON string
	Scope       string
	PathJSON    string
}

func (s *Store) ListKeywordPlugins(ctx context.Context) ([]domain.PluginSpec, error) {
	plugins, err := s.ListEnabledPlugins(ctx)
	if err != nil {
		return nil, err
	}
	result := make([]domain.PluginSpec, 0, len(plugins))
	for _, plugin := range plugins {
		keywords, err := s.PluginKeywords(ctx, plugin.ID)
		if err != nil {
			return nil, err
		}
		commands, err := s.PluginCommands(ctx, plugin.ID)
		if err != nil {
			return nil, err
		}
		spec := domain.PluginSpec{
			ID: plugin.ID, Name: plugin.Name, SortOrder: plugin.SortOrder,
			Keywords: keywords, Commands: commands, Capabilities: map[string]bool{},
		}
		if plugin.ManifestJSON != "" {
			var manifest domain.PluginManifest
			if json.Unmarshal([]byte(plugin.ManifestJSON), &manifest) == nil {
				spec.ToolGroups = manifest.ToolGroups
			}
		}
		if plugin.DescriptorJSON != "" {
			var descriptor struct {
				Capabilities []struct {
					Name string `json:"name"`
				} `json:"capabilities"`
			}
			if json.Unmarshal([]byte(plugin.DescriptorJSON), &descriptor) == nil {
				for _, capability := range descriptor.Capabilities {
					spec.Capabilities[strings.ToLower(strings.TrimSpace(capability.Name))] = true
				}
			}
			spec.AIReady = spec.Capabilities[domain.CapabilityAI]
		}
		result = append(result, spec)
	}
	return result, nil
}

func (s *Store) PluginCommands(ctx context.Context, pluginID string) ([]domain.CommandSpec, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT root, aliases_json, scope, schema_json, path_json FROM plugin_commands WHERE plugin_id=? ORDER BY id`, pluginID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []domain.CommandSpec
	for rows.Next() {
		var item domain.CommandSpec
		var aliases string
		var path string
		var scope string
		if err := rows.Scan(&item.Root, &aliases, &scope, &item.SchemaJSON, &path); err != nil {
			return nil, err
		}
		switch strings.ToLower(strings.TrimSpace(scope)) {
		case "owner":
			item.Scope = pluginabi.ScopeOwner
		case "user":
			item.Scope = pluginabi.ScopeUser
		default:
			item.Scope = pluginabi.ScopeUnknown
		}
		if err := json.Unmarshal([]byte(aliases), &item.Aliases); err != nil {
			return nil, fmt.Errorf("decode command aliases: %w", err)
		}
		if path != "" {
			if err := json.Unmarshal([]byte(path), &item.Path); err != nil {
				return nil, fmt.Errorf("decode command path: %w", err)
			}
		}
		result = append(result, item)
	}
	return result, rows.Err()
}

func NormalizeDescriptorJSON(raw []byte) (string, error) {
	raw = bytes.TrimSpace(raw)
	var descriptor pluginabi.Descriptor
	normalized, err := normalizeJSONKeys(raw)
	if err != nil {
		return "", fmt.Errorf("decode plugin descriptor: %w", err)
	}
	if err := json.Unmarshal(normalized, &descriptor); err != nil {
		return "", fmt.Errorf("decode plugin descriptor: %w", err)
	}
	type capabilityView struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	type metadataView struct {
		ID          string `json:"id"`
		Name        string `json:"name"`
		Description string `json:"description"`
		Author      string `json:"author"`
		Version     string `json:"version"`
	}
	view := struct {
		Metadata      metadataView     `json:"metadata"`
		Commands      pluginabi.Schema `json:"commands"`
		Capabilities  []capabilityView `json:"capabilities"`
		HasConfig     bool             `json:"has_config"`
		DefaultConfig []byte           `json:"default_config,omitempty"`
	}{
		Metadata: metadataView{
			ID: descriptor.Metadata.ID, Name: descriptor.Metadata.Name,
			Description: descriptor.Metadata.Description, Author: descriptor.Metadata.Author,
			Version: descriptor.Metadata.Version,
		},
		Commands: descriptor.Commands, HasConfig: descriptor.HasConfig,
		DefaultConfig: descriptor.DefaultConfig,
	}
	for _, capability := range descriptor.Capabilities {
		view.Capabilities = append(view.Capabilities, capabilityView{
			Name: strings.ToLower(strings.TrimSpace(capability.Name)), Description: capability.Description,
		})
	}
	encoded, err := json.Marshal(view)
	if err != nil {
		return "", err
	}
	return string(encoded), nil
}

func normalizeJSONKeys(raw []byte) ([]byte, error) {
	var value any
	if len(raw) == 0 {
		raw = []byte("{}")
	}
	if err := json.Unmarshal(raw, &value); err != nil {
		return nil, err
	}
	converted, err := json.Marshal(normalizeJSONValue(value, reflect.TypeOf(pluginabi.Descriptor{})))
	return converted, err
}

func normalizeJSONValue(value any, target reflect.Type) any {
	for target != nil && (target.Kind() == reflect.Pointer || target.Kind() == reflect.Slice) {
		target = target.Elem()
	}
	switch typed := value.(type) {
	case []any:
		result := make([]any, len(typed))
		elementType := target
		for index, item := range typed {
			result[index] = normalizeJSONValue(item, elementType)
		}
		return result
	case map[string]any:
		if target == nil || target.Kind() != reflect.Struct {
			return typed
		}
		result := make(map[string]any, len(typed))
		for key, item := range typed {
			name := key
			var fieldType reflect.Type
			for index := 0; index < target.NumField(); index++ {
				field := target.Field(index)
				jsonName := strings.Split(field.Tag.Get("json"), ",")[0]
				if jsonName == "-" {
					continue
				}
				if strings.EqualFold(key, field.Name) || jsonName != "" && strings.EqualFold(key, jsonName) {
					name = jsonName
					if name == "" {
						name = field.Name
					}
					fieldType = field.Type
					break
				}
			}
			result[name] = normalizeJSONValue(item, fieldType)
		}
		return result
	default:
		return value
	}
}
