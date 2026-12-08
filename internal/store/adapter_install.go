package store

import (
	"context"
	"database/sql"
	"encoding/json"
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
	row := installRow{
		ID: item.AdapterID, Version: item.Version, DisplayName: item.DisplayName,
		Entry: item.Entry, ArgsJSON: string(args), EnvJSON: string(env),
		Autostart: item.Autostart, Manifest: string(item.Manifest),
		PackageHash: item.PackageHash, ExecutableHash: item.ExecutableHash,
		PlatformOS: item.PlatformOS, PlatformArch: item.PlatformArch,
		PrivateJSON: string(private), InstalledAt: nowText(),
	}
	return s.saveInstallRecord(ctx, adapterInstallKind, row, row.adapterValues())
}

func (s *Store) AdapterInstallation(ctx context.Context, adapterID string) (AdapterInstallation, bool, error) {
	rows, err := s.queryInstallRecords(ctx, adapterInstallKind,
		`WHERE adapter_id=?`, scanAdapterInstallRow, adapterID)
	if err != nil {
		return AdapterInstallation{}, false, err
	}
	if len(rows) == 0 {
		return AdapterInstallation{}, false, nil
	}
	return adapterInstallationFromRow(rows[0]), true, nil
}

func (s *Store) ListAdapterInstallations(ctx context.Context) ([]AdapterInstallation, error) {
	rows, err := s.queryInstallRecords(ctx, adapterInstallKind,
		`ORDER BY adapter_id`, scanAdapterInstallRow)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, nil
	}
	result := make([]AdapterInstallation, 0, len(rows))
	for _, row := range rows {
		result = append(result, adapterInstallationFromRow(row))
	}
	return result, nil
}

// scanAdapterInstallRow scans adapter_installations in installKind column order.
func scanAdapterInstallRow(rows *sql.Rows) (installRow, error) {
	var row installRow
	var argsJSON, envJSON, manifest, privateJSON, installedAt string
	var autostart int
	if err := rows.Scan(&row.ID, &row.Version, &row.DisplayName, &row.Entry,
		&argsJSON, &envJSON, &autostart, &manifest, &row.PackageHash,
		&row.ExecutableHash, &row.PlatformOS, &row.PlatformArch,
		&privateJSON, &installedAt); err != nil {
		return installRow{}, err
	}
	row.ArgsJSON = argsJSON
	row.EnvJSON = envJSON
	row.Autostart = scanBool(autostart)
	row.Manifest = manifest
	row.PrivateJSON = privateJSON
	row.InstalledAt = installedAt
	return row, nil
}

func adapterInstallationFromRow(row installRow) AdapterInstallation {
	item := AdapterInstallation{
		AdapterID: row.ID, Version: row.Version, DisplayName: row.DisplayName,
		Entry: row.Entry, Autostart: row.Autostart,
		Manifest:    json.RawMessage(row.Manifest),
		PackageHash: row.PackageHash, ExecutableHash: row.ExecutableHash,
		PlatformOS: row.PlatformOS, PlatformArch: row.PlatformArch,
		InstalledAt: row.InstalledAt,
	}
	_ = json.Unmarshal([]byte(row.ArgsJSON), &item.Args)
	_ = json.Unmarshal([]byte(row.EnvJSON), &item.Env)
	_ = json.Unmarshal([]byte(row.PrivateJSON), &item.Private)
	return item
}

func (s *Store) DeleteAdapterInstallation(ctx context.Context, adapterID string) error {
	return s.deleteInstallRecord(ctx, adapterInstallKind, adapterID)
}

// SetAdapterAutostart updates only the autostart flag of an installed adapter.
// The panel's switch is the only writer; the package manifest seeds the value
// at install time.
func (s *Store) SetAdapterAutostart(ctx context.Context, adapterID string, autostart bool) error {
	return s.setInstallAutostart(ctx, adapterInstallKind, adapterID, autostart)
}
