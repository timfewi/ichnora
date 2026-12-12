package store

import (
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/base64"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

func TestRestoreAcceptsBackupFromRelease050(t *testing.T) {
	ctx := context.Background()
	encoded, err := os.ReadFile("testdata/backup-0.5.0.db.gz.base64")
	if err != nil {
		t.Fatal(err)
	}
	unzip, err := gzip.NewReader(base64.NewDecoder(base64.StdEncoding, bytes.NewReader(encoded)))
	if err != nil {
		t.Fatal(err)
	}
	defer unzip.Close()
	original, err := io.ReadAll(unzip)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	backup, staged := filepath.Join(dir, "backup.db"), filepath.Join(dir, "staged.db")
	if err := os.WriteFile(backup, original, 0o600); err != nil {
		t.Fatal(err)
	}
	if v, err := Verify(ctx, backup); err != nil || v != 3 {
		t.Fatalf("verify release backup: version=%d err=%v", v, err)
	}
	if _, err := Snapshot(ctx, backup, staged); err != nil {
		t.Fatal(err)
	}
	all, err := knownMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if v, err := PrepareRestore(ctx, staged); err != nil || v != all[len(all)-1].version {
		t.Fatalf("restore release backup: version=%d err=%v", v, err)
	}
	if after, err := os.ReadFile(backup); err != nil || !bytes.Equal(after, original) {
		t.Fatalf("restore changed the source backup: %v", err)
	}
	restored, err := Open(ctx, staged, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var claim, turn string
	err = restored.Read().QueryRowContext(ctx, `SELECT c.id, t.id FROM claims AS c
		JOIN claims_fts ON claims_fts.rowid = c.rowid
		JOIN refs AS r ON r.claim_id = c.id AND r.kind = 'turn' AND r.role = 'support'
		JOIN turns AS t ON t.id = r.ref JOIN turns_fts ON turns_fts.rowid = t.rowid
		WHERE claims_fts MATCH 'compatibility' AND turns_fts MATCH 'transcript'`).Scan(&claim, &turn)
	if err != nil || claim != "clm_fixture" || turn != "trn_fixture" {
		t.Fatalf("restore did not retain the searchable claim and its source: claim=%q turn=%q err=%v", claim, turn, err)
	}
}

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
			if m.version >= 5 {
				// A synthetic insert after journal introduction includes
				// the matching creation in the same project.
				if _, err := db.ExecContext(ctx, `UPDATE projects SET change_seq=1 WHERE id='old';
                    INSERT INTO claim_changes(project_id,claim_id,revision,seq,position,recorded_at,action,status)
                    VALUES('old','record',1,1,1,'2026-01-01T00:00:00.000000000Z','created','observed')`); err != nil {
					t.Fatal(err)
				}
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
