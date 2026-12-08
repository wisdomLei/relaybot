package store

import (
	"context"
	"database/sql"
	"encoding/json"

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
	runtimeName := item.Runtime
	if runtimeName == "" {
		runtimeName = pluginpkg.RuntimeProcess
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
	row := installRow{
		ID: item.PluginID, Version: item.Version, DisplayName: item.DisplayName,
		Entry: item.Entry, ArgsJSON: string(args), EnvJSON: string(env),
		Autostart: item.Autostart, Manifest: string(item.Manifest),
		PackageHash: item.PackageHash, ExecutableHash: item.ExecutableHash,
		InstalledAt: nowText(), Runtime: runtimeName, Engine: item.Engine,
		LimitsJSON: string(limits), PermissionsJSON: string(permissions),
	}
	return s.saveInstallRecord(ctx, pluginInstallKind, row, row.pluginValues())
}

func (s *Store) PluginInstallation(ctx context.Context, pluginID string) (PluginInstallation, bool, error) {
	rows, err := s.queryInstallRecords(ctx, pluginInstallKind,
		`WHERE plugin_id=?`, scanPluginInstallRow, pluginID)
	if err != nil {
		return PluginInstallation{}, false, err
	}
	if len(rows) == 0 {
		return PluginInstallation{}, false, nil
	}
	return pluginInstallationFromRow(rows[0]), true, nil
}

func (s *Store) ListPluginInstallations(ctx context.Context) ([]PluginInstallation, error) {
	rows, err := s.queryInstallRecords(ctx, pluginInstallKind,
		`ORDER BY plugin_id`, scanPluginInstallRow)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	result := make([]PluginInstallation, 0, len(rows))
	for _, row := range rows {
		result = append(result, pluginInstallationFromRow(row))
	}
	return result, nil
}

// scanPluginInstallRow scans plugin_installations in installKind column order.
func scanPluginInstallRow(rows *sql.Rows) (installRow, error) {
	var row installRow
	var argsJSON, envJSON, manifest, installedAt string
	var limitsJSON, permissionsJSON string
	var autostart int
	if err := rows.Scan(&row.ID, &row.Version, &row.DisplayName, &row.Entry,
		&argsJSON, &envJSON, &autostart, &manifest, &row.PackageHash,
		&row.ExecutableHash, &installedAt, &row.Runtime, &row.Engine,
		&limitsJSON, &permissionsJSON); err != nil {
		return installRow{}, err
	}
	row.ArgsJSON = argsJSON
	row.EnvJSON = envJSON
	row.Autostart = scanBool(autostart)
	row.Manifest = manifest
	row.InstalledAt = installedAt
	row.LimitsJSON = limitsJSON
	row.PermissionsJSON = permissionsJSON
	return row, nil
}

func pluginInstallationFromRow(row installRow) PluginInstallation {
	runtimeName := row.Runtime
	if runtimeName == "" {
		runtimeName = pluginpkg.RuntimeProcess
	}
	item := PluginInstallation{
		PluginID: row.ID, Version: row.Version, DisplayName: row.DisplayName,
		Entry: row.Entry, Autostart: row.Autostart,
		Manifest:    json.RawMessage(row.Manifest),
		PackageHash: row.PackageHash, ExecutableHash: row.ExecutableHash,
		InstalledAt: row.InstalledAt, Runtime: runtimeName, Engine: row.Engine,
	}
	_ = json.Unmarshal([]byte(row.ArgsJSON), &item.Args)
	_ = json.Unmarshal([]byte(row.EnvJSON), &item.Env)
	_ = json.Unmarshal([]byte(row.LimitsJSON), &item.Limits)
	_ = json.Unmarshal([]byte(row.PermissionsJSON), &item.RuntimePermissions)
	return item
}

func (s *Store) DeletePluginInstallation(ctx context.Context, pluginID string) error {
	return s.deleteInstallRecord(ctx, pluginInstallKind, pluginID)
}

// SetPluginAutostart updates only the autostart flag of an installed plugin.
// The panel's switch is the only writer; the package manifest seeds the value
// at install time.
func (s *Store) SetPluginAutostart(ctx context.Context, pluginID string, autostart bool) error {
	return s.setInstallAutostart(ctx, pluginInstallKind, pluginID, autostart)
}
