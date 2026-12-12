package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strconv"
)

var errUnknownSchema = errors.New("not an Ichnora database: unexpected schema")

type schemaReader interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// Verify checks a database file read-only before its contents are used for restore.
func Verify(ctx context.Context, path string) (int, error) {
	db, err := sql.Open(driverName, fileURI(path)+"?mode=ro")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	all, err := knownMigrations()
	if err != nil {
		return 0, err
	}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	v, err := verifySchema(ctx, tx, all)
	if err != nil {
		return v, err
	}
	if err := verifyIntegrity(ctx, tx); err != nil {
		return 0, err
	}
	if v == all[len(all)-1].version {
		if err := verifyRecords(ctx, tx); err != nil {
			return 0, err
		}
	}
	return v, nil
}

// PrepareRestore verifies, migrates and checks a private staged snapshot.
// The backup source and current database must never be passed here.
func PrepareRestore(ctx context.Context, path string) (int, error) {
	db, err := sql.Open(driverName, fileURI(path)+"?mode=rw&_synchronous=FULL")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	all, err := knownMigrations()
	if err != nil {
		return 0, err
	}
	v, err := verifySchema(ctx, db, all)
	if err != nil {
		return v, err
	}
	if v != all[len(all)-1].version {
		if err := migrate(ctx, db, all); err != nil {
			return 0, err
		}
		v, err = verifySchema(ctx, db, all)
		if err != nil {
			return v, err
		}
	}
	if err := verifyIntegrity(ctx, db); err != nil {
		return 0, err
	}
	if err := verifySearchIndexes(ctx, db); err != nil {
		return 0, err
	}
	if err := verifyRecords(ctx, db); err != nil {
		return 0, err
	}
	// A restore is a new history boundary. No retry or synchronization
	// token issued against the old state can safely survive it.
	if _, err := db.ExecContext(ctx, `DELETE FROM write_receipts;
      INSERT OR REPLACE INTO meta(key,value) VALUES ('restore_epoch',lower(hex(randomblob(16))))`); err != nil {
		return 0, err
	}
	return v, checkpoint(ctx, db)
}

func verifySchema(ctx context.Context, db schemaReader, all []migration) (int, error) {
	prefix, err := migrationPrefix(ctx, db, all)
	if err != nil {
		return prefix, err
	}
	actual, err := schemaManifest(ctx, db)
	if err != nil {
		return 0, err
	}
	known, err := sql.Open(driverName, ":memory:")
	if err != nil {
		return 0, err
	}
	defer known.Close()
	known.SetMaxOpenConns(1)
	if err := migrate(ctx, known, all[:prefix]); err != nil {
		return 0, fmt.Errorf("build expected schema: %w", err)
	}
	expected, err := schemaManifest(ctx, known)
	if err != nil {
		return 0, err
	}
	if !slices.Equal(actual, expected) {
		return 0, errUnknownSchema
	}
	var generation string
	if err := db.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'generation'`).Scan(&generation); err != nil {
		return 0, fmt.Errorf("invalid database generation: %w", err)
	}
	if _, err := strconv.ParseInt(generation, 10, 64); err != nil {
		return 0, errors.New("invalid database generation")
	}
	return all[prefix-1].version, nil
}

func migrationPrefix(ctx context.Context, db schemaReader, all []migration) (int, error) {
	var latest int
	if err := db.QueryRowContext(ctx, `SELECT coalesce(max(version), 0) FROM schema_migrations`).Scan(&latest); err != nil {
		return 0, fmt.Errorf("read migration ledger: %w", err)
	}
	if len(all) > 0 && latest > all[len(all)-1].version {
		return latest, ErrNewerSchema
	}
	rows, err := db.QueryContext(ctx, `SELECT version, name FROM schema_migrations ORDER BY version`)
	if err != nil {
		return 0, err
	}
	defer rows.Close()
	n := 0
	for rows.Next() {
		var m migration
		if err := rows.Scan(&m.version, &m.name); err != nil {
			return 0, err
		}
		if n == len(all) || m != all[n] {
			return 0, errUnknownSchema
		}
		n++
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	if n == 0 {
		return 0, errUnknownSchema
	}
	return n, nil
}

type schemaObject struct{ kind, name, table, definition string }

// SQLite strips IF NOT EXISTS but preserves the indentation of the body.
// Older stores created the same migration ledger with two tabs.
const legacyLedgerDefinition = `CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL) STRICT`

// Compare SQLite's stored definitions, not physical layout, planner statistics
// or implicit indexes. The declared constraints already define those indexes.
func schemaManifest(ctx context.Context, db schemaReader) ([]schemaObject, error) {
	rows, err := db.QueryContext(ctx, `SELECT type, name, tbl_name, sql FROM main.sqlite_schema
		WHERE name NOT GLOB 'sqlite_*' ORDER BY type, name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var result []schemaObject
	for rows.Next() {
		var obj schemaObject
		if err := rows.Scan(&obj.kind, &obj.name, &obj.table, &obj.definition); err != nil {
			return nil, err
		}
		if obj.kind == "table" && obj.name == "schema_migrations" && obj.definition == legacyLedgerDefinition {
			obj.definition = "CREATE TABLE " + migrationLedgerTable
		}
		result = append(result, obj)
	}
	return result, rows.Err()
}

func verifyIntegrity(ctx context.Context, db schemaReader) error {
	var check string
	if err := db.QueryRowContext(ctx, `PRAGMA main.integrity_check`).Scan(&check); err != nil {
		return fmt.Errorf("database integrity check: %w", err)
	}
	if check != "ok" {
		return errors.New("database integrity check failed")
	}
	rows, err := db.QueryContext(ctx, `PRAGMA main.foreign_key_check`)
	if err != nil {
		return fmt.Errorf("foreign key check: %w", err)
	}
	defer rows.Close()
	if rows.Next() {
		return errors.New("database foreign key check failed")
	}
	return rows.Err()
}

// FTS5's rank=1 integrity command also compares each index to its external
// content table. It needs a writable connection, even though no change is kept.
func verifySearchIndexes(ctx context.Context, db *sql.DB) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, query := range []string{
		`INSERT INTO claims_fts (claims_fts, rank) VALUES ('integrity-check', 1)`,
		`INSERT INTO turns_fts (turns_fts, rank) VALUES ('integrity-check', 1)`,
	} {
		if _, err := tx.ExecContext(ctx, query); err != nil {
			return fmt.Errorf("FTS integrity check: %w", err)
		}
	}
	return tx.Rollback()
}
