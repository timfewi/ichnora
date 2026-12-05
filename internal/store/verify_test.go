package store

import (
	"context"
	"database/sql"
	"path/filepath"
	"strconv"
	"testing"
)

func TestRestoreMigratesKnownSchemaPrefixes(t *testing.T) {
	ctx := context.Background()
	all, err := knownMigrations()
	if err != nil {
		t.Fatal(err)
	}
	latest := all[len(all)-1].version
	for n, m := range all {
		t.Run(strconv.Itoa(m.version), func(t *testing.T) {
			backup := filepath.Join(t.TempDir(), "legacy.db")
			db, err := sql.Open(driverName, fileURI(backup))
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { db.Close() })
			if err := migrate(ctx, db, all[:n+1]); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES ('old', 'Legacy project', '');
				INSERT INTO claims (rowid, id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
				VALUES (3, 'record', 'old', 'note', 'Legacy searchable record', '', 'observed', 'observed', '{}', '{}', '');
				ANALYZE`); err != nil {
				t.Fatal(err)
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if v, err := Verify(ctx, backup); err != nil || v != m.version {
				t.Fatalf("verify schema prefix: version=%d err=%v", v, err)
			}
			staged := filepath.Join(t.TempDir(), "staged.db")
			if _, err := Snapshot(ctx, backup, staged); err != nil {
				t.Fatal(err)
			}
			if v, err := PrepareRestore(ctx, staged); err != nil || v != latest {
				t.Fatalf("migrate schema prefix: version=%d err=%v", v, err)
			}
			if v, err := Verify(ctx, backup); err != nil || v != m.version {
				t.Fatalf("restore changed backup: version=%d err=%v", v, err)
			}
			restored, err := Open(ctx, staged, Options{})
			if err != nil {
				t.Fatal(err)
			}
			defer restored.Close()
			var id string
			query := `SELECT c.id FROM claims AS c JOIN claims_fts ON c.rowid = claims_fts.rowid WHERE claims_fts MATCH 'searchable'`
			if err := restored.Read().QueryRowContext(ctx, query).Scan(&id); err != nil || id != "record" {
				t.Fatalf("restore lost the legacy searchable record: id=%q err=%v", id, err)
			}
		})
	}
}
