package store

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/wisdomLei/relaybot/internal/pluginpkg"
)

// PluginInstallation is one installed plugin package. It exists whether or not
// the plugin is running: installation is a host record, not a process.
type PluginInstallation struct {
	PluginID       string
	Version        string
	DisplayName    string
	Entry          string
	Args           []string
	Env            map[string]string
	Autostart      bool
	Manifest       json.RawMessage
	PackageHash    string
	ExecutableHash string
	InstalledAt    string
	// Runtime metadata. Rows written before script plugins existed read back as
	// Runtime "process" with empty engine/limits/permissions.
	Runtime            string
	Engine             string
	Limits             pluginpkg.Limits
	RuntimePermissions pluginpkg.Permissions
}

func (s *Store) SavePluginInstallation(ctx context.Context, item PluginInstallation) error {
	if item.PluginID == "" || item.Version == "" || item.Entry == "" {
		return errors.New("store: plugin installation needs id, version and entry")
	}
	runtime := item.Runtime
	if runtime == "" {
		runtime = pluginpkg.RuntimeProcess
	}
	args, err := json.Marshal(item.Args)
	if err != nil {
		return err
	}
	env, err := json.Marshal(item.Env)
	if err != nil {
		return err
	}
	limits, err := json.Marshal(item.Limits)
	if err != nil {
		return err
	}
	permissions, err := json.Marshal(item.RuntimePermissions)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO plugin_installations(
			plugin_id, version, display_name, entry, args_json, env_json, autostart,
			manifest_json, package_hash, executable_hash, installed_at,
			runtime, engine, limits_json, permissions_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(plugin_id) DO UPDATE SET
			version=excluded.version, display_name=excluded.display_name,
			entry=excluded.entry, args_json=excluded.args_json, env_json=excluded.env_json,
			autostart=excluded.autostart, manifest_json=excluded.manifest_json,
			package_hash=excluded.package_hash, executable_hash=excluded.executable_hash,
			installed_at=excluded.installed_at, runtime=excluded.runtime,
			engine=excluded.engine, limits_json=excluded.limits_json,
			permissions_json=excluded.permissions_json`,
		item.PluginID, item.Version, item.DisplayName, item.Entry, string(args), string(env),
		boolInt(item.Autostart), string(item.Manifest), item.PackageHash,
		item.ExecutableHash, nowText(), runtime, item.Engine, string(limits), string(permissions))
	return err
}

func (s *Store) PluginInstallation(ctx context.Context, pluginID string) (PluginInstallation, bool, error) {
	rows, err := s.queryPluginInstallations(ctx, `WHERE plugin_id=?`, pluginID)
	if err != nil {
		return PluginInstallation{}, false, err
	}
	if len(rows) == 0 {
		return PluginInstallation{}, false, nil
	}
	return rows[0], true, nil
}

func (s *Store) ListPluginInstallations(ctx context.Context) ([]PluginInstallation, error) {
	return s.queryPluginInstallations(ctx, `ORDER BY plugin_id`)
}

func (s *Store) queryPluginInstallations(ctx context.Context, suffix string, args ...any) ([]PluginInstallation, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT plugin_id, version, display_name, entry, args_json, env_json, autostart,
		       manifest_json, package_hash, executable_hash, installed_at,
		       runtime, engine, limits_json, permissions_json
		FROM plugin_installations `+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []PluginInstallation
	for rows.Next() {
		var item PluginInstallation
		var argsJSON, envJSON, manifest, installedAt string
		var limitsJSON, permissionsJSON string
		var autostart int
		if err := rows.Scan(&item.PluginID, &item.Version, &item.DisplayName, &item.Entry,
			&argsJSON, &envJSON, &autostart, &manifest, &item.PackageHash,
			&item.ExecutableHash, &installedAt, &item.Runtime, &item.Engine,
			&limitsJSON, &permissionsJSON); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(argsJSON), &item.Args)
		_ = json.Unmarshal([]byte(envJSON), &item.Env)
		item.Autostart = scanBool(autostart)
		item.Manifest = json.RawMessage(manifest)
		item.InstalledAt = installedAt
		if item.Runtime == "" {
			item.Runtime = pluginpkg.RuntimeProcess
		}
		_ = json.Unmarshal([]byte(limitsJSON), &item.Limits)
		_ = json.Unmarshal([]byte(permissionsJSON), &item.RuntimePermissions)
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) DeletePluginInstallation(ctx context.Context, pluginID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM plugin_installations WHERE plugin_id=?`, pluginID)
	return err
}

// SetPluginAutostart updates only the autostart flag of an installed plugin.
// The panel's switch is the only writer; the package manifest seeds the value
// at install time.
func (s *Store) SetPluginAutostart(ctx context.Context, pluginID string, autostart bool) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE plugin_installations SET autostart=? WHERE plugin_id=?`,
		boolInt(autostart), pluginID)
	return err
}
