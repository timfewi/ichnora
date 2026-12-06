package core

import (
	"database/sql"
	"io"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"testing"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

func TestSessionRetentionLosesOnlySelectedSourceRefs(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "db.sqlite"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO projects (id, name, created_at) VALUES ('alpha', 'alpha', 'now'), ('beta', 'beta', 'now');
			INSERT INTO sessions (id, harness, native_id, project_id, parent_id, first_seen, last_seen) VALUES
				('parent', 'claude', 'parent', 'alpha', NULL, 'now', 'now'),
				('child', 'claude', 'child', 'alpha', 'parent', 'now', 'now'),
				('independent', 'claude', 'independent', 'alpha', NULL, 'now', 'now'),
				('foreign', 'claude', 'foreign', 'beta', NULL, 'now', 'now');
			INSERT INTO events (id, session_id, native_id, id_basis, project_id, turn_id, kind, ingested_at, source, source_digest, adapter_version)
				SELECT 'evt_' || id, id, 'one', 'native', project_id, 'trn_' || id, 'user', 'now', 'synthetic', 'digest', 'v1' FROM sessions;
			INSERT INTO turns (id, session_id, project_id, first_event, last_event, text, digest)
				SELECT turn_id, session_id, project_id, id, id, 'testsource ' || session_id, 'digest' FROM events;
			INSERT INTO claims (id, project_id, kind, title, body, asserted, status, origin, lineage, created_at) VALUES
				('clm_lost', 'alpha', 'observation', 'Lost claim', '', 'observed', 'observed', '{}', 'old', 'now'),
				('clm_mixed', 'alpha', 'observation', 'Mixed claim', '', 'observed', 'observed', '{}', 'old', 'now'),
				('clm_foreign', 'beta', 'observation', 'Foreign claim', '', 'observed', 'observed', '{}', 'unchanged', 'now');
			INSERT INTO refs (claim_id, role, kind, ref, root, state, lost_reason) VALUES
				('clm_lost', 'support', 'event', 'evt_parent', 'event:evt_parent', 'ok', ''),
				('clm_lost', 'support', 'turn', 'trn_child', 'turn:trn_child', 'ok', ''),
				('clm_mixed', 'depends', 'event', 'evt_child', '', 'lost', 'previous loss'),
				('clm_mixed', 'support', 'turn', 'trn_parent', 'turn:trn_parent', 'ok', ''),
				('clm_mixed', 'support', 'event', 'evt_independent', 'event:evt_independent', 'ok', ''),
				('clm_foreign', 'support', 'turn', 'trn_foreign', 'turn:trn_foreign', 'ok', '');`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := New(st, config.Config{}, make([]byte, 32), slog.New(slog.NewTextHandler(io.Discard, nil)))
	admin := Caller{Roles: map[contract.Role]bool{contract.RoleAdmin: true}}
	req := contract.AdminRequest{Selector: "session", Target: "parent"}
	counts := map[string]int{"sessions": 2, "events": 2, "turns": 2, "claims": 0, "tasks": 0}
	deps := []string{"clm_lost", "clm_mixed"}
	preview, err := c.RetentionPreview(ctx, admin, req)
	if err != nil || preview.Applied || !maps.Equal(preview.Counts, counts) || !slices.Equal(preview.Dependants, deps) {
		t.Fatalf("preview: %+v, %v", preview, err)
	}
	req.Confirm = preview.Confirm
	applied, err := c.RetentionApply(ctx, admin, req)
	if err != nil || !applied.Applied || !maps.Equal(applied.Counts, counts) || !slices.Equal(applied.Dependants, deps) {
		t.Fatalf("apply: %+v, %v", applied, err)
	}

	db := st.Read()
	for _, want := range []struct{ claim, kind, ref, state, reason string }{
		{"clm_lost", "event", "evt_parent", "lost", "source deleted"},
		{"clm_lost", "turn", "trn_child", "lost", "source deleted"},
		{"clm_mixed", "event", "evt_child", "lost", "source deleted"},
		{"clm_mixed", "turn", "trn_parent", "lost", "source deleted"},
		{"clm_mixed", "event", "evt_independent", "ok", ""},
		{"clm_foreign", "turn", "trn_foreign", "ok", ""},
	} {
		var state, reason string
		err := db.QueryRowContext(ctx, `SELECT state, lost_reason FROM refs WHERE claim_id = ? AND kind = ? AND ref = ?`, want.claim, want.kind, want.ref).Scan(&state, &reason)
		if err != nil || state != want.state || reason != want.reason {
			t.Errorf("ref %s/%s: got %q, %q, %v; want %q, %q", want.claim, want.ref, state, reason, err, want.state, want.reason)
		}
	}
	for _, want := range []struct{ claim, status, lineage string }{
		{"clm_lost", "unsupported", "self:clm_lost"},
		{"clm_mixed", "observed", lineageOf("clm_mixed", []string{"event:evt_independent"})},
		{"clm_foreign", "observed", "unchanged"},
	} {
		var status, lineage string
		err := db.QueryRowContext(ctx, `SELECT status, lineage FROM claims WHERE id = ?`, want.claim).Scan(&status, &lineage)
		if err != nil || status != want.status || lineage != want.lineage {
			t.Errorf("claim %s: got %q, %q, %v; want %q, %q", want.claim, status, lineage, err, want.status, want.lineage)
		}
	}
	for _, want := range []struct {
		query string
		count int
	}{
		{`SELECT count(*) FROM sessions WHERE id IN ('parent', 'child')`, 0},
		{`SELECT count(*) FROM events WHERE session_id IN ('parent', 'child')`, 0},
		{`SELECT count(*) FROM turns WHERE session_id IN ('parent', 'child')`, 0},
		{`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH 'testsource'`, 2},
		{`SELECT count(*) FROM turns_fts WHERE turns_fts MATCH 'parent OR child'`, 0},
		{`SELECT count(*) FROM tombstones`, 2},
	} {
		var n int
		if err := db.QueryRowContext(ctx, want.query).Scan(&n); err != nil || n != want.count {
			t.Errorf("%s: got %d, %v; want %d", want.query, n, err, want.count)
		}
	}
}
