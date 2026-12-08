package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
)

// installKind describes one installation table. The adapter and plugin tables
// have different names, id columns and extra columns, but the same CRUD shape,
// so every statement and scan is generated from this description. The column
// order is the INSERT/SELECT order and must stay stable: existing databases and
// the per-kind scan functions depend on it.
type installKind struct {
	table         string
	idColumn      string
	noun          string   // used in error text: "adapter" or "plugin"
	columns       []string // id first, then the common columns and the kind extras
	upsertColumns []string // refreshed by ON CONFLICT; the id column is excluded
}

var adapterInstallKind = installKind{
	table:    "adapter_installations",
	idColumn: "adapter_id",
	noun:     "adapter",
	columns: []string{
		"adapter_id", "version", "display_name", "entry", "args_json", "env_json",
		"autostart", "manifest_json", "package_hash", "executable_hash",
		"platform_os", "platform_arch", "private_json", "installed_at",
	},
	upsertColumns: []string{
		"version", "display_name", "entry", "args_json", "env_json", "autostart",
		"manifest_json", "package_hash", "executable_hash", "platform_os",
		"platform_arch", "private_json", "installed_at",
	},
}

var pluginInstallKind = installKind{
	table:    "plugin_installations",
	idColumn: "plugin_id",
	noun:     "plugin",
	columns: []string{
		"plugin_id", "version", "display_name", "entry", "args_json", "env_json",
		"autostart", "manifest_json", "package_hash", "executable_hash",
		"installed_at", "runtime", "engine", "limits_json", "permissions_json",
	},
	upsertColumns: []string{
		"version", "display_name", "entry", "args_json", "env_json", "autostart",
		"manifest_json", "package_hash", "executable_hash", "installed_at",
		"runtime", "engine", "limits_json", "permissions_json",
	},
}

func (k installKind) insertSQL() string {
	placeholders := make([]string, len(k.columns))
	for index := range placeholders {
		placeholders[index] = "?"
	}
	updates := make([]string, len(k.upsertColumns))
	for index, column := range k.upsertColumns {
		updates[index] = column + "=excluded." + column
	}
	return "INSERT INTO " + k.table + "(" + strings.Join(k.columns, ", ") +
		") VALUES (" + strings.Join(placeholders, ", ") +
		") ON CONFLICT(" + k.idColumn + ") DO UPDATE SET " + strings.Join(updates, ", ")
}

func (k installKind) selectSQL(suffix string) string {
	return "SELECT " + strings.Join(k.columns, ", ") + " FROM " + k.table + " " + suffix
}

func (k installKind) deleteSQL() string {
	return "DELETE FROM " + k.table + " WHERE " + k.idColumn + "=?"
}

func (k installKind) autostartSQL() string {
	return "UPDATE " + k.table + " SET autostart=? WHERE " + k.idColumn + "=?"
}

// installRow is the union of the columns both installation tables carry. The
// per-kind value builders below place them in each table's column order.
type installRow struct {
	ID          string
	Version     string
	DisplayName string
	Entry       string
	ArgsJSON    string
	EnvJSON     string
	Autostart   bool
	Manifest    string

	PackageHash    string
	ExecutableHash string
	InstalledAt    string

	// Adapter-only columns.
	PlatformOS   string
	PlatformArch string
	PrivateJSON  string

	// Plugin-only columns.
	Runtime         string
	Engine          string
	LimitsJSON      string
	PermissionsJSON string
}

// adapterValues returns the bind values in adapter_installations column order.
func (r installRow) adapterValues() []any {
	return []any{
		r.ID, r.Version, r.DisplayName, r.Entry, r.ArgsJSON, r.EnvJSON,
		boolInt(r.Autostart), r.Manifest, r.PackageHash, r.ExecutableHash,
		r.PlatformOS, r.PlatformArch, r.PrivateJSON, r.InstalledAt,
	}
}

// pluginValues returns the bind values in plugin_installations column order.
func (r installRow) pluginValues() []any {
	return []any{
		r.ID, r.Version, r.DisplayName, r.Entry, r.ArgsJSON, r.EnvJSON,
		boolInt(r.Autostart), r.Manifest, r.PackageHash, r.ExecutableHash,
		r.InstalledAt, r.Runtime, r.Engine, r.LimitsJSON, r.PermissionsJSON,
	}
}

// saveInstallRecord validates and upserts one row. values must be built by the
// kind's value builder so the bind order matches installKind.columns.
func (s *Store) saveInstallRecord(ctx context.Context, kind installKind, row installRow, values []any) error {
	if row.ID == "" || row.Version == "" || row.Entry == "" {
		return fmt.Errorf("store: %s installation needs id, version and entry", kind.noun)
	}
	_, err := s.db.ExecContext(ctx, kind.insertSQL(), values...)
	return err
}

// queryInstallRecords runs one SELECT for the kind and decodes each row with
// scan, which owns the kind-specific Scan targets.
func (s *Store) queryInstallRecords(ctx context.Context, kind installKind, suffix string,
	scan func(*sql.Rows) (installRow, error), args ...any) ([]installRow, error) {
	rows, err := s.db.QueryContext(ctx, kind.selectSQL(suffix), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []installRow
	for rows.Next() {
		row, err := scan(rows)
		if err != nil {
			return nil, err
		}
		result = append(result, row)
	}
	return result, rows.Err()
}

func (s *Store) deleteInstallRecord(ctx context.Context, kind installKind, id string) error {
	_, err := s.db.ExecContext(ctx, kind.deleteSQL(), id)
	return err
}

func (s *Store) setInstallAutostart(ctx context.Context, kind installKind, id string, autostart bool) error {
	_, err := s.db.ExecContext(ctx, kind.autostartSQL(), boolInt(autostart), id)
	return err
}
