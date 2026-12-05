package store

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"
)

func TestGenerateCompatibilityBackup(t *testing.T) {
	out := os.Getenv("ICHNORA_FIXTURE_OUTPUT")
	if out == "" {
		t.Fatal("set ICHNORA_FIXTURE_OUTPUT to a new absolute scratch path")
	}
	ctx := context.Background()
	st, err := Open(ctx, filepath.Join(t.TempDir(), "synthetic.db"), Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE schema_migrations SET applied_at = '2026-01-01T00:00:00Z';
			INSERT INTO projects (id, name, created_at) VALUES ('prj_fixture', 'Synthetic project', '2026-01-01T00:00:00Z');
			INSERT INTO sessions (id, harness, native_id, project_id, first_seen, last_seen)
			VALUES ('ses_fixture', 'claude', 'fixture-session', 'prj_fixture', '2026-01-01T00:00:00Z', '2026-01-01T00:00:00Z');
			INSERT INTO turns (id, session_id, project_id, first_event, last_event, text, digest)
			VALUES ('trn_fixture', 'ses_fixture', 'prj_fixture', 'evt_fixture', 'evt_fixture', 'synthetic transcript', 'fixture-digest');
			INSERT INTO events (id, session_id, native_id, id_basis, project_id, turn_id, kind, ingested_at, source, source_digest, adapter_version, text)
			VALUES ('evt_fixture', 'ses_fixture', 'fixture-event', 'native', 'prj_fixture', 'trn_fixture', 'user', '2026-01-01T00:00:00Z', 'fixture', 'fixture-digest', 'fixture', 'synthetic transcript');
			INSERT INTO claims (id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
			VALUES ('clm_fixture', 'prj_fixture', 'note', 'Synthetic compatibility claim', '', 'observed', 'observed', '{}', 'self:clm_fixture', '2026-01-01T00:00:00Z');
			INSERT INTO refs (claim_id, role, kind, ref, root) VALUES ('clm_fixture', 'support', 'turn', 'trn_fixture', 'turn:trn_fixture');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Backup(ctx, out); err != nil {
		t.Fatal(err)
	}
	var source string
	if err := st.Read().QueryRowContext(ctx, `SELECT sqlite_source_id()`).Scan(&source); err != nil {
		t.Fatal(err)
	}
	t.Logf("SQLite %s (%s)", st.SQLiteVersion(ctx), source)
}
