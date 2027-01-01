package core

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"testing"

	"github.com/timfewi/ichnora/internal/store"
)

const derivedFlags = `{"derived":true}`

func supportFixture(t *testing.T, fn func(context.Context, *sql.Tx) error) {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "memory.db"), store.Options{})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES ('project', 'synthetic', '2026-01-01')`); err != nil {
			return err
		}
		for _, id := range []string{"ses_first", "ses_second"} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO sessions (id, harness, native_id, project_id, first_seen, last_seen)
				VALUES (?, 'synthetic-client', ?, 'project', '2026-01-01', '2026-01-01')`, id, id); err != nil {
				return err
			}
		}
		return fn(ctx, tx)
	}); err != nil {
		t.Fatal(err)
	}
}

func seedSupportEvent(ctx context.Context, tx *sql.Tx, session, turn, version, flags, invalid string) (string, error) {
	id := "evt_" + digestBytes([]byte(session + "\x00" + version))[:24]
	if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO turns (id, session_id, project_id, first_event, last_event, text, digest)
		VALUES (?, ?, 'project', ?, ?, 'synthetic source', 'digest')`, turn, session, id, id); err != nil {
		return "", err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO events (id, session_id, native_id, id_basis, project_id, turn_id, kind,
		ingested_at, source, source_digest, adapter_version, flags, text, invalid)
		VALUES (?, ?, ?, 'native', 'project', ?, 'user', '2026-01-01', 'synthetic', 'digest', 'synthetic-adapter/1', ?, 'synthetic source', ?)`,
		id, session, version, turn, flags, invalid)
	return id, err
}

func capturedSupportRoots(ctx context.Context, tx *sql.Tx, refs []preparedRef) ([]string, []preparedRef, error) {
	const id = "clm_target"
	if _, err := tx.ExecContext(ctx, `INSERT INTO claims (id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
		VALUES (?, 'project', 'summary', 'Synthetic summary', '', 'inferred', 'inferred', '{}', ?, '2026-01-01')`, id, "self:"+id); err != nil {
		return nil, nil, err
	}
	for i := range refs {
		if err := bindRef(ctx, tx, Scope{ProjectID: "project"}, &refs[i]); err != nil {
			return nil, nil, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO refs (claim_id, role, kind, ref, root, state, lost_reason)
			VALUES (?, 'support', ?, ?, ?, ?, ?)`, id, refs[i].kind, refs[i].ref, refs[i].root, refs[i].state, refs[i].lost); err != nil {
			return nil, nil, err
		}
	}
	roots, err := supportRoots(ctx, tx, id, 0, map[string][]string{})
	return roots, refs, err
}

func TestStoredSourcesSupportByTheirOwnIdentity(t *testing.T) {
	var roots []string
	var refs []preparedRef
	supportFixture(t, func(ctx context.Context, tx *sql.Tx) error {
		first, err := seedSupportEvent(ctx, tx, "ses_first", "trn_first", "first", "{}", "")
		if err != nil {
			return err
		}
		if _, err := seedSupportEvent(ctx, tx, "ses_second", "trn_second", "second", "{}", ""); err != nil {
			return err
		}
		derived, err := seedSupportEvent(ctx, tx, "ses_first", "trn_first", "injected", derivedFlags, "")
		if err != nil {
			return err
		}
		invalid, err := seedSupportEvent(ctx, tx, "ses_first", "trn_first", "invalid", "{}", "synthetic correction")
		if err != nil {
			return err
		}
		if _, err := seedSupportEvent(ctx, tx, "ses_first", "trn_injected", "only injected", derivedFlags, ""); err != nil {
			return err
		}
		if _, err := seedSupportEvent(ctx, tx, "ses_first", "trn_invalid", "only invalid", "{}", "synthetic correction"); err != nil {
			return err
		}
		roots, refs, err = capturedSupportRoots(ctx, tx, []preparedRef{
			{role: "support", kind: "event", ref: first, state: "ok"},
			{role: "support", kind: "turn", ref: "trn_second", state: "ok"},
			{role: "support", kind: "event", ref: derived, state: "ok"},
			{role: "support", kind: "event", ref: invalid, state: "ok"},
			{role: "support", kind: "turn", ref: "trn_injected", state: "ok"},
			{role: "support", kind: "turn", ref: "trn_invalid", state: "ok"},
		})
		return err
	})
	if want := []string{refs[0].root, "turn:trn_second"}; !slices.Equal(roots, want) {
		t.Fatalf("support roots = %v, want %v", roots, want)
	}
	for _, ref := range refs[2:] {
		if ref.state != "lost" || ref.lost == "" {
			t.Errorf("derived or invalidated source still corroborates: %+v", ref)
		}
	}
}

// A reference can be stored as ok although its source never qualified.
func TestStoredReferencesRecheckTheirSource(t *testing.T) {
	supportFixture(t, func(ctx context.Context, tx *sql.Tx) error {
		derived, err := seedSupportEvent(ctx, tx, "ses_first", "trn_derived", "derived", derivedFlags, "")
		if err != nil {
			return err
		}
		invalid, err := seedSupportEvent(ctx, tx, "ses_first", "trn_invalid", "invalid", "{}", "synthetic correction")
		if err != nil {
			return err
		}
		if _, _, err := capturedSupportRoots(ctx, tx, []preparedRef{
			{role: "support", kind: "event", ref: derived, state: "ok"},
			{role: "support", kind: "event", ref: invalid, state: "ok"},
			{role: "support", kind: "turn", ref: "trn_derived", state: "ok"},
			{role: "support", kind: "turn", ref: "trn_invalid", state: "ok"},
		}); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE refs SET state = 'ok', lost_reason = ''`); err != nil {
			return err
		}
		stored, err := supportRoots(ctx, tx, "clm_target", 0, map[string][]string{})
		if len(stored) != 0 {
			t.Errorf("derived or invalidated sources corroborate: %v", stored)
		}
		if err != nil {
			return err
		}
		refs, err := loadRefs(ctx, tx, "clm_target")
		for _, r := range refs {
			if r.State != "lost" || r.Lost != ineligibleSource {
				t.Errorf("%s %s reads as %q (%s)", r.Kind, r.Ref, r.State, r.Lost)
			}
		}
		if len(refs) != 4 {
			t.Errorf("read %d references, want 4", len(refs))
		}
		return err
	})
}
