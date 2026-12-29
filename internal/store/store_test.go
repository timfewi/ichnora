package store

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ichnora.db")
	s, err := Open(context.Background(), path, Options{Readers: 2, QueueDepth: 2})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s, path
}

// The linked SQLite library must support FTS5, and every connection
// carries the required pragmas.
func TestLinkedSQLiteAndPragmas(t *testing.T) {
	s, path := open(t)
	ctx := context.Background()
	if v := s.SQLiteVersion(ctx); !strings.HasPrefix(v, "3.") {
		t.Fatalf("sqlite version %q", v)
	}
	var opts []string
	rows, _ := s.Read().QueryContext(ctx, `PRAGMA compile_options`)
	for rows.Next() {
		var o string
		rows.Scan(&o)
		opts = append(opts, o)
	}
	rows.Close()
	if !strings.Contains(strings.Join(opts, " "), "ENABLE_FTS5") {
		t.Fatal("linked SQLite lacks FTS5")
	}
	check := func(db *sql.DB, pragma, want string) {
		t.Helper()
		var got string
		if err := db.QueryRowContext(ctx, `PRAGMA `+pragma).Scan(&got); err != nil || got != want {
			t.Fatalf("%s = %q (%v), want %q", pragma, got, err, want)
		}
	}
	for _, db := range []*sql.DB{s.writer, s.reader} {
		check(db, "foreign_keys", "1")
		check(db, "busy_timeout", "5000")
		check(db, "secure_delete", "1")
		check(db, "journal_mode", "wal")
	}
	check(s.writer, "synchronous", "2")
	for _, suffix := range []string{"", "-wal", "-shm"} {
		if st, err := os.Stat(path + suffix); err == nil && st.Mode().Perm() != 0o600 {
			t.Fatalf("%s mode %v", suffix, st.Mode().Perm())
		}
	}
	if err := s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO roots (path, project_id, worktree_id, kind, added_at) VALUES ('/x', 'missing', 'w', 'primary', 'now')`)
		return err
	}); err == nil {
		t.Fatal("foreign keys are not enforced")
	}
}

// A cancelled write never commits; a full queue rejects instead of waiting.
func TestCancellationAndQueueBound(t *testing.T) {
	s, _ := open(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO meta (key, value) VALUES ('cancelled', '1')`)
		return err
	}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled write: %v", err)
	}
	var n int
	s.Read().QueryRow(`SELECT count(*) FROM meta WHERE key = 'cancelled'`).Scan(&n)
	if n != 0 {
		t.Fatal("a cancelled write committed")
	}
	release := make(chan struct{})
	started := make(chan struct{})
	go s.Write(context.Background(), func(*sql.Tx) error { close(started); <-release; return nil })
	<-started
	for i := 0; i < 2; i++ {
		go s.Write(context.Background(), func(*sql.Tx) error { return nil })
	}
	time.Sleep(50 * time.Millisecond)
	if err := s.Write(context.Background(), func(*sql.Tx) error { return nil }); !errors.Is(err, ErrBusy) {
		t.Fatalf("full queue must return ErrBusy, got %v", err)
	}
	close(release)
	// A long read is interrupted by its context.
	rctx, rcancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer rcancel()
	var max int64
	err := s.Read().QueryRowContext(rctx, `WITH RECURSIVE c(x) AS (SELECT 1 UNION ALL SELECT x + 1 FROM c) SELECT max(x) FROM c`).Scan(&max)
	if err == nil {
		t.Fatal("unbounded read was not interrupted")
	}
}

// Reopening applies nothing twice; a newer schema and foreign files are refused.
func TestMigrationsAndVerify(t *testing.T) {
	s, path := open(t)
	ctx := context.Background()
	v, _ := s.SchemaVersion(ctx)
	s.Close()
	s2, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if v2, _ := s2.SchemaVersion(ctx); v2 != v {
		t.Fatalf("reopen changed schema %d -> %d", v, v2)
	}
	backup := filepath.Join(t.TempDir(), "b.db")
	if _, err := s2.Backup(ctx, backup); err != nil {
		t.Fatal(err)
	}
	if got, err := Verify(ctx, backup); err != nil || got != v {
		t.Fatalf("verify backup: %d %v", got, err)
	}
	s2.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO schema_migrations (version, name, applied_at) VALUES (999, 'future', 'now')`)
		return err
	})
	s2.Close()
	if _, err := Open(ctx, path, Options{}); !errors.Is(err, ErrNewerSchema) {
		t.Fatalf("newer schema must be refused: %v", err)
	}
	foreign := filepath.Join(t.TempDir(), "other.db")
	os.WriteFile(foreign, []byte("not a database"), 0o600)
	if _, err := Verify(ctx, foreign); err == nil {
		t.Fatal("a foreign file passed verification")
	}
}

func TestVerifyRejectsEmptyOrUnrecognizedSchema(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name      string
		version   int
		migration string
	}{
		{name: "empty migration history"},
		{name: "unknown migration", version: 1, migration: "foreign.sql"},
		{name: "migration history without store schema", version: 1, migration: "0001_init.sql"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "foreign.db")
			db, err := sql.Open(driverName, "file:"+path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.Exec(`CREATE TABLE schema_migrations (
				version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL) STRICT`); err != nil {
				db.Close()
				t.Fatal(err)
			}
			if tt.version != 0 {
				if _, err := db.Exec(`INSERT INTO schema_migrations VALUES (?, ?, 'now')`, tt.version, tt.migration); err != nil {
					db.Close()
					t.Fatal(err)
				}
			}
			if err := db.Close(); err != nil {
				t.Fatal(err)
			}
			if version, err := Verify(ctx, path); err == nil {
				t.Fatalf("unrecognized SQLite file passed verification at version %d", version)
			}
		})
	}
}

func TestSupportRootFormatMigrationPreservesLegacyData(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "legacy.db")
	db, err := sql.Open(driverName, "file:"+path)
	if err != nil {
		t.Fatal(err)
	}
	initial, err := migrations.ReadFile("migrations/0001_init.sql")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, string(initial)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE schema_migrations (version INTEGER PRIMARY KEY, name TEXT NOT NULL, applied_at TEXT NOT NULL) STRICT;
		INSERT INTO schema_migrations VALUES (1, '0001_init.sql', '2026-01-01');
		INSERT INTO meta (key, value) VALUES ('legacy_fixture', 'preserved');`); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	all, err := knownMigrations()
	if err != nil {
		t.Fatal(err)
	}
	if version, err := s.SchemaVersion(ctx); err != nil || version != all[len(all)-1].version {
		t.Fatalf("support root format must fence schema-1 binaries: version=%d err=%v", version, err)
	}
	for key, want := range map[string]string{"support_root_format": "3", "legacy_fixture": "preserved"} {
		var got string
		if err := s.Read().QueryRowContext(ctx, `SELECT value FROM meta WHERE key = ?`, key).Scan(&got); err != nil || got != want {
			t.Fatalf("migration metadata %s=%q, want %q: %v", key, got, want, err)
		}
	}
}

func TestMeasuredRootMigration(t *testing.T) {
	ctx := t.Context()
	all, err := knownMigrations()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "schema8.db")
	db, err := sql.Open(driverName, fileURI(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(ctx, db, all[:8]); err != nil {
		t.Fatal(err)
	}
	const root = "file:input.json@aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	if _, err := db.ExecContext(ctx, `
		INSERT INTO projects (id, name, created_at) VALUES ('prj_a', 'alpha', 'now');
		INSERT INTO claims (id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
			VALUES ('clm_a', 'prj_a', 'observation', 'example', '', 'observed', 'observed', '{}', 'legacy', 'now');
		INSERT INTO refs (claim_id, role, kind, ref, detail, root)
			VALUES ('clm_a', 'support', 'file', 'input.json',
				'{"kind":"file","path":"input.json","sha256":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"}', ?)`, root); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := s.Read().QueryRowContext(ctx, "SELECT root FROM refs").Scan(&got); err != nil || got != root {
		t.Errorf("legacy root was reinterpreted: %q, %v", got, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := migrate(ctx, db, all[:8]); !errors.Is(err, ErrNewerSchema) {
		t.Fatalf("schema 8 binary accepted measured roots: %v", err)
	}
}

func TestStartupChecksHistoryBeforeMigrating(t *testing.T) {
	ctx := t.Context()
	all, err := knownMigrations()
	if err != nil {
		t.Fatal(err)
	}
	for _, change := range []string{
		"DELETE FROM schema_migrations WHERE version=4",
		"UPDATE schema_migrations SET name='foreign.sql' WHERE version=8",
		"UPDATE meta SET value='99' WHERE key='support_root_format'",
		"DELETE FROM meta WHERE key='support_root_format'",
		"UPDATE meta SET value='-1' WHERE key='generation'",
		"INSERT INTO meta(key,value) VALUES('generation:p','bad')",
		"DELETE FROM meta WHERE key='restore_epoch'",
		"UPDATE meta SET value='broken' WHERE key='restore_epoch'",
		"DROP INDEX claims_scope",
	} {
		t.Run(change, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "damaged.db")
			db, err := sql.Open(driverName, fileURI(path))
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if err := migrate(ctx, db, all[:8]); err != nil {
				t.Fatal(err)
			}
			if _, err := db.ExecContext(ctx, change); err != nil {
				t.Fatal(err)
			}
			if _, err := Verify(ctx, path); !errors.Is(err, errUnknownSchema) {
				t.Errorf("backup verification accepted unexpected schema: %v", err)
			}
			if s, err := Open(ctx, path, Options{}); !errors.Is(err, errUnknownSchema) {
				if s != nil {
					s.Close()
				}
				t.Errorf("startup accepted unexpected schema: %v", err)
			}
			var last int
			if err := db.QueryRowContext(ctx, "SELECT max(version) FROM schema_migrations").Scan(&last); err != nil || last != 8 {
				t.Errorf("unexpected migration after failed verification: %d, %v", last, err)
			}
		})
	}
}

func TestGenerationBumpCannotCommitInvalidCounters(t *testing.T) {
	ctx := t.Context()
	s, _ := open(t)
	for _, key := range []string{"generation", "generation:p"} {
		bump := func(tx *sql.Tx) error {
			if key == "generation" {
				return BumpGeneration(ctx, tx)
			}
			return BumpProject(ctx, tx, "p")
		}
		if _, err := s.writer.ExecContext(ctx, "INSERT OR REPLACE INTO meta(key,value) VALUES (?,'9223372036854775806')", key); err != nil {
			t.Fatal(err)
		}
		if err := s.Write(ctx, bump); err != nil {
			t.Fatal(err)
		}
		var last string
		if err := s.reader.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", key).Scan(&last); err != nil || last != "9223372036854775807" {
			t.Fatalf("last valid %s increment: %q, %v", key, last, err)
		}
		for _, value := range []string{"-1", "unknown", "9223372036854775807", "9223372036854775808"} {
			if _, err := s.writer.ExecContext(ctx, "INSERT OR REPLACE INTO meta(key,value) VALUES (?,?)", key, value); err != nil {
				t.Fatal(err)
			}
			if err := s.Write(ctx, bump); err == nil {
				t.Errorf("advanced invalid or exhausted %s=%q", key, value)
			}
			var got string
			if err := s.reader.QueryRowContext(ctx, "SELECT value FROM meta WHERE key=?", key).Scan(&got); err != nil || got != value {
				t.Errorf("%s changed from %q to %q: %v", key, value, got, err)
			}
		}
	}
	if _, err := s.writer.ExecContext(ctx, "DELETE FROM meta WHERE key='generation'"); err != nil {
		t.Fatal(err)
	}
	if err := s.Write(ctx, func(tx *sql.Tx) error { return BumpGeneration(ctx, tx) }); err == nil {
		t.Error("acknowledged a policy change without a generation")
	}
}

func TestResumeAfterCreatingMigrationLedger(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "interrupted.db")
	db, err := sql.Open(driverName, fileURI(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, createMigrationLedger); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := Verify(ctx, path); err != nil {
		t.Fatal(err)
	}
}

func TestSpacesMigrationKeepsShares(t *testing.T) {
	ctx := t.Context()
	all, err := knownMigrations()
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "schema11.db")
	db, err := sql.Open(driverName, fileURI(path))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := migrate(ctx, db, all[:11]); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, `
		INSERT INTO projects (id, name, created_at) VALUES ('prj_a', 'alpha', 'now'), ('prj_b', 'beta', 'now');
		INSERT INTO claims (id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
			VALUES ('clm_a', 'prj_a', 'decision', 'example', '', 'observed', 'observed', '{}', 'legacy', 'now');
		INSERT INTO shares (id, claim_id, to_project, origin, created_at, revoked_at) VALUES
			('shr_1', 'clm_a', 'prj_b', '{"by":"one"}', '2026-01-01', '2026-01-02'),
			('shr_2', 'clm_a', 'prj_b', '{"by":"two"}', '2026-01-03', NULL),
			('shr_3', 'clm_a', 'prj_b', '{"by":"three"}', '2026-01-04', NULL)`); err != nil {
		t.Fatal(err)
	}
	const shares = `SELECT group_concat(concat_ws('|', id, claim_id, to_project, origin, created_at, coalesce(revoked_at, '-')), ' ' ORDER BY id) FROM shares`
	var before, after string
	if err := db.QueryRowContext(ctx, shares).Scan(&before); err != nil {
		t.Fatal(err)
	}
	s, err := Open(ctx, path, Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.Read().QueryRowContext(ctx, shares).Scan(&after); err != nil || after != before {
		t.Errorf("shares changed from %q to %q: %v", before, after, err)
	}
	var grants, spaces int
	if err := s.Read().QueryRowContext(ctx, `SELECT count(*), (SELECT count(*) FROM shares WHERE to_space IS NOT NULL)
		FROM grants WHERE claim_id = 'clm_a' AND project_id = 'prj_b'`).Scan(&grants, &spaces); err != nil || grants != 2 || spaces != 0 {
		t.Errorf("got %d grants and %d space shares, want 2 and 0: %v", grants, spaces, err)
	}
}
