package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"
)

// SchemaColumn is one column of a table in the data viewer.
type SchemaColumn struct {
	Name    string
	Type    string
	NotNull bool
	PK      bool
}

// SchemaTable describes one table or view shown by the data viewer.
type SchemaTable struct {
	Name    string
	Kind    string
	Columns []SchemaColumn
}

// Schema lists every user table and view with its columns. The data viewer
// renders it as a browsable tree and feeds the SQL autocomplete.
func (s *Store) Schema(ctx context.Context) ([]SchemaTable, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT name, type FROM sqlite_master
		WHERE type IN ('table','view') AND name NOT LIKE 'sqlite_%'
		ORDER BY name`)
	if err != nil {
		return nil, err
	}
	var tables []SchemaTable
	for rows.Next() {
		var table SchemaTable
		if err := rows.Scan(&table.Name, &table.Kind); err != nil {
			rows.Close()
			return nil, err
		}
		tables = append(tables, table)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for index := range tables {
		columns, err := s.tableColumns(ctx, tables[index].Name)
		if err != nil {
			return nil, err
		}
		tables[index].Columns = columns
	}
	return tables, nil
}

func (s *Store) tableColumns(ctx context.Context, table string) ([]SchemaColumn, error) {
	rows, err := s.db.QueryContext(ctx, "PRAGMA table_info("+quoteIdentifier(table)+")")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var columns []SchemaColumn
	for rows.Next() {
		var cid int
		var name, kind string
		var notNull, pk int
		var defaultValue any
		if err := rows.Scan(&cid, &name, &kind, &notNull, &defaultValue, &pk); err != nil {
			return nil, err
		}
		columns = append(columns, SchemaColumn{
			Name: name, Type: kind, NotNull: notNull != 0, PK: pk != 0,
		})
	}
	return columns, rows.Err()
}

// QueryResult is one read-only statement's output.
type QueryResult struct {
	Columns   []string
	Rows      [][]string
	Truncated bool
	Elapsed   time.Duration
}

// QueryReadOnly runs a single read-only statement against a dedicated
// read-only connection. Writes are refused both by the mode=ro DSN and by the
// statement whitelist, so the data viewer cannot mutate the host database.
func (s *Store) QueryReadOnly(ctx context.Context, statement string, maxRows int) (QueryResult, error) {
	started := time.Now()
	statement = strings.TrimSpace(statement)
	if !readOnlyStatement(statement) {
		return QueryResult{}, errors.New("只能执行 SELECT、WITH、PRAGMA 或 EXPLAIN 查询")
	}
	if maxRows <= 0 {
		maxRows = 200
	}
	if maxRows > 1000 {
		maxRows = 1000
	}
	db, err := s.readOnly()
	if err != nil {
		return QueryResult{}, err
	}
	rows, err := db.QueryContext(ctx, statement)
	if err != nil {
		return QueryResult{}, err
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		return QueryResult{}, err
	}
	result := QueryResult{Columns: columns}
	for rows.Next() {
		if len(result.Rows) >= maxRows {
			result.Truncated = true
			break
		}
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			return result, err
		}
		row := make([]string, len(values))
		for index, value := range values {
			row[index] = formatValue(value)
		}
		result.Rows = append(result.Rows, row)
	}
	if err := rows.Err(); err != nil {
		return result, err
	}
	result.Elapsed = time.Since(started)
	return result, nil
}

func (s *Store) readOnly() (*sql.DB, error) {
	s.readMu.Lock()
	defer s.readMu.Unlock()
	if s.readDB != nil {
		return s.readDB, nil
	}
	dsn := "file:" + filepath.ToSlash(s.path) +
		"?mode=ro&_pragma=query_only(1)&_pragma=busy_timeout(5000)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)
	s.readDB = db
	return db, nil
}

func formatValue(value any) string {
	switch typed := value.(type) {
	case nil:
		return "NULL"
	case []byte:
		return string(typed)
	case time.Time:
		return typed.Format(time.RFC3339Nano)
	case float64:
		return strings.TrimRight(strings.TrimRight(fmt.Sprintf("%f", typed), "0"), ".")
	default:
		return fmt.Sprint(typed)
	}
}

// readOnlyStatement accepts exactly one read-only statement. Semicolons inside
// strings or comments are ignored; a second statement is rejected.
func readOnlyStatement(statement string) bool {
	upper := strings.ToUpper(strings.TrimLeft(statement, " \t\r\n("))
	allowed := false
	for _, prefix := range []string{"SELECT", "WITH", "PRAGMA", "EXPLAIN"} {
		if strings.HasPrefix(upper, prefix) {
			allowed = true
			break
		}
	}
	if !allowed {
		return false
	}
	return singleStatement(statement)
}

func singleStatement(statement string) bool {
	const (
		normal = iota
		singleQuote
		doubleQuote
		backtick
		lineComment
		blockComment
	)
	state := normal
	runes := []rune(statement)
	for index := 0; index < len(runes); index++ {
		character := runes[index]
		switch state {
		case normal:
			switch character {
			case '\'':
				state = singleQuote
			case '"':
				state = doubleQuote
			case '`':
				state = backtick
			case '-':
				if index+1 < len(runes) && runes[index+1] == '-' {
					state = lineComment
					index++
				}
			case '/':
				if index+1 < len(runes) && runes[index+1] == '*' {
					state = blockComment
					index++
				}
			case ';':
				for _, rest := range runes[index+1:] {
					if rest != ' ' && rest != '\t' && rest != '\r' && rest != '\n' {
						return false
					}
				}
				return true
			}
		case singleQuote:
			if character == '\'' {
				if index+1 < len(runes) && runes[index+1] == '\'' {
					index++
					continue
				}
				state = normal
			}
		case doubleQuote:
			if character == '"' {
				if index+1 < len(runes) && runes[index+1] == '"' {
					index++
					continue
				}
				state = normal
			}
		case backtick:
			if character == '`' {
				state = normal
			}
		case lineComment:
			if character == '\n' {
				state = normal
			}
		case blockComment:
			if character == '*' && index+1 < len(runes) && runes[index+1] == '/' {
				state = normal
				index++
			}
		}
	}
	return true
}
