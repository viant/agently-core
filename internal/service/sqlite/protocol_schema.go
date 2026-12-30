package sqlite

import (
	"context"
	"database/sql"
	"fmt"
	"strings"

	iscript "github.com/viant/agently-core/internal/script"
)

// Add columns from the bootstrap DDL before loadSchema creates their indexes.
func ensureProtocolAndWorkspaceResourceColumns(ctx context.Context, db *sql.DB) error {
	for _, table := range []string{"conversation", "run", "call_payload", "workspace_resources"} {
		exists, err := sqliteTableExists(ctx, db, table)
		if err != nil {
			return fmt.Errorf("inspect schema %s: %w", table, err)
		}
		if !exists {
			continue
		}
		start := strings.Index(iscript.SqlListScript, "CREATE TABLE IF NOT EXISTS "+table+" (")
		if start < 0 {
			return fmt.Errorf("schema table %s is not declared", table)
		}
		body := iscript.SqlListScript[start:]
		end := strings.Index(body, "\n);")
		if end < 0 {
			return fmt.Errorf("schema table %s is incomplete", table)
		}
		for _, line := range strings.Split(body[:end], "\n")[1:] {
			definition := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(line), ","))
			fields := strings.Fields(definition)
			if len(fields) < 2 {
				continue
			}
			column := fields[0]
			selected := strings.HasPrefix(column, "protocol_") || table == "run" && column == "run_kind" || table == "call_payload" && (column == "run_id" || column == "sequence")
			if table == "workspace_resources" {
				switch column {
				case "resource_scope", "resource_key", "resource_uri", "revision", "format_version", "title", "archived", "fingerprint", "request_key", "request_hash":
					selected = true
				}
			}
			if !selected {
				continue
			}
			present, err := sqliteColumnExists(ctx, db, table, column)
			if err != nil {
				return fmt.Errorf("inspect column %s.%s: %w", table, column, err)
			}
			if present {
				continue
			}
			statement := "ALTER TABLE " + table + " ADD COLUMN " + definition
			if _, err := db.ExecContext(ctx, statement); err != nil && !isDuplicateSQLiteColumnError(statement, err) {
				return fmt.Errorf("upgrade column %s.%s: %w", table, column, err)
			}
		}
	}
	return nil
}

// These four tables belong only to the unreleased protocol POC. The user has
// explicitly authorized discarding their sandbox contents; original application
// tables and records are never removed here.
func dropRetiredProtocolPOCTables(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, table := range []string{"agui_lease", "agui_event", "agui_run", "agui_thread"} {
		if _, err := tx.ExecContext(ctx, "DROP TABLE IF EXISTS "+table); err != nil {
			return fmt.Errorf("remove retired protocol POC table %s: %w", table, err)
		}
	}
	return tx.Commit()
}
