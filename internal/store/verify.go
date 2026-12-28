package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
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
	// Schema 9 adds a root format marker. Both versions use the same tables.
	if v >= 8 {
		if err := verifyRecords(ctx, tx); err != nil {
			return 0, err
		}
	}
	if v >= 10 {
		if err := verifyRootState(ctx, tx); err != nil {
			return 0, err
		}
	}
	if v >= 11 {
		if err := verifyRunMarkers(ctx, tx); err != nil {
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
	if err := errors.Join(verifyRecords(ctx, db), verifyRootState(ctx, db), verifyRunMarkers(ctx, db)); err != nil {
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

// A crash can leave an empty file or just the ledger before the first
// migration commits. Only startup may initialize either of those states.
func verifyStartupSchema(ctx context.Context, db schemaReader, all []migration) error {
	objects, err := schemaManifest(ctx, db)
	if err != nil || len(objects) == 0 {
		return err
	}
	if len(objects) == 1 && objects[0].definition == "CREATE TABLE "+migrationLedgerTable {
		var started bool
		if err := db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM schema_migrations)").Scan(&started); err != nil || !started {
			return err
		}
	}
	_, err = verifySchema(ctx, db, all)
	return err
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
	// Validate the semantic format against the exact migration prefix.
	// A mismatched marker must never be overwritten by a later migration.
	const format = "SELECT (SELECT value FROM meta WHERE key = 'support_root_format')"
	var got, want sql.NullString
	if err := db.QueryRowContext(ctx, format).Scan(&got); err != nil {
		return 0, err
	}
	if err := known.QueryRowContext(ctx, format).Scan(&want); err != nil {
		return 0, err
	}
	if got != want {
		return 0, errUnknownSchema
	}
	// Policy and per-project counters, together with the restore epoch,
	// distinguish snapshots used by cursors and retention confirmations.
	var valid bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM meta WHERE key='generation')
		AND NOT EXISTS(SELECT 1 FROM meta WHERE (key='generation' OR key GLOB 'generation:*')
			AND NOT (`+validGeneration+`))`).Scan(&valid); err != nil {
		return 0, err
	}
	if !valid {
		return 0, fmt.Errorf("%w: invalid generation", errUnknownSchema)
	}
	if prefix >= 4 {
		if err := db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM meta WHERE key='restore_epoch'
			AND length(value)=32 AND length(CAST(value AS BLOB))=32 AND value NOT GLOB '*[^0-9a-f]*')`).Scan(&valid); err != nil {
			return 0, err
		}
		if !valid {
			return 0, fmt.Errorf("%w: invalid restore epoch", errUnknownSchema)
		}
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
// Older stores created the same migration ledger with different whitespace.
const legacyLedgerDefinition = `CREATE TABLE schema_migrations (
		version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL) STRICT`
const compactLedgerDefinition = "CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL) STRICT"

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
		if obj.kind == "table" && obj.name == "schema_migrations" &&
			(obj.definition == legacyLedgerDefinition || obj.definition == compactLedgerDefinition) {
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
