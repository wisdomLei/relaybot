package store

import (
	"context"
	"encoding/json"
	"errors"
)

// AdapterInstallation is one installed adapter package. It exists whether or
// not the adapter process is running: installation is a host record, not a
// process. Entry is the absolute path the runner needs; the panel never renders
// it.
type AdapterInstallation struct {
	AdapterID      string
	Version        string
	DisplayName    string
	Entry          string
	Args           []string
	Env            map[string]string
	Autostart      bool
	Manifest       json.RawMessage
	PackageHash    string
	ExecutableHash string
	PlatformOS     string
	PlatformArch   string
	Private        []string
	InstalledAt    string
}

func (s *Store) SaveAdapterInstallation(ctx context.Context, item AdapterInstallation) error {
	if item.AdapterID == "" || item.Version == "" || item.Entry == "" {
		return errors.New("store: adapter installation needs id, version and entry")
	}
	args, err := json.Marshal(item.Args)
	if err != nil {
		return err
	}
	env, err := json.Marshal(item.Env)
	if err != nil {
		return err
	}
	private, err := json.Marshal(item.Private)
	if err != nil {
		return err
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO adapter_installations(
			adapter_id, version, display_name, entry, args_json, env_json, autostart,
			manifest_json, package_hash, executable_hash, platform_os, platform_arch,
			private_json, installed_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(adapter_id) DO UPDATE SET
			version=excluded.version, display_name=excluded.display_name,
			entry=excluded.entry, args_json=excluded.args_json, env_json=excluded.env_json,
			autostart=excluded.autostart, manifest_json=excluded.manifest_json,
			package_hash=excluded.package_hash, executable_hash=excluded.executable_hash,
			platform_os=excluded.platform_os, platform_arch=excluded.platform_arch,
			private_json=excluded.private_json, installed_at=excluded.installed_at`,
		item.AdapterID, item.Version, item.DisplayName, item.Entry, string(args), string(env),
		boolInt(item.Autostart), string(item.Manifest), item.PackageHash,
		item.ExecutableHash, item.PlatformOS, item.PlatformArch, string(private), nowText())
	return err
}

func (s *Store) AdapterInstallation(ctx context.Context, adapterID string) (AdapterInstallation, bool, error) {
	rows, err := s.queryAdapterInstallations(ctx, `WHERE adapter_id=?`, adapterID)
	if err != nil {
		return AdapterInstallation{}, false, err
	}
	if len(rows) == 0 {
		return AdapterInstallation{}, false, nil
	}
	return rows[0], true, nil
}

func (s *Store) ListAdapterInstallations(ctx context.Context) ([]AdapterInstallation, error) {
	return s.queryAdapterInstallations(ctx, `ORDER BY adapter_id`)
}

func (s *Store) queryAdapterInstallations(ctx context.Context, suffix string, args ...any) ([]AdapterInstallation, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT adapter_id, version, display_name, entry, args_json, env_json, autostart,
		       manifest_json, package_hash, executable_hash, platform_os, platform_arch,
		       private_json, installed_at
		FROM adapter_installations `+suffix, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []AdapterInstallation
	for rows.Next() {
		var item AdapterInstallation
		var argsJSON, envJSON, manifest, privateJSON, installedAt string
		var autostart int
		if err := rows.Scan(&item.AdapterID, &item.Version, &item.DisplayName, &item.Entry,
			&argsJSON, &envJSON, &autostart, &manifest, &item.PackageHash,
			&item.ExecutableHash, &item.PlatformOS, &item.PlatformArch,
			&privateJSON, &installedAt); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(argsJSON), &item.Args)
		_ = json.Unmarshal([]byte(envJSON), &item.Env)
		item.Autostart = scanBool(autostart)
		item.Manifest = json.RawMessage(manifest)
		_ = json.Unmarshal([]byte(privateJSON), &item.Private)
		item.InstalledAt = installedAt
		result = append(result, item)
	}
	return result, rows.Err()
}

func (s *Store) DeleteAdapterInstallation(ctx context.Context, adapterID string) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM adapter_installations WHERE adapter_id=?`, adapterID)
	return err
}

// SetAdapterAutostart updates only the autostart flag of an installed adapter.
// The panel's switch is the only writer; the package manifest seeds the value
// at install time.
func (s *Store) SetAdapterAutostart(ctx context.Context, adapterID string, autostart bool) error {
	_, err := s.db.ExecContext(ctx,
		`UPDATE adapter_installations SET autostart=? WHERE adapter_id=?`,
		boolInt(autostart), adapterID)
	return err
}
