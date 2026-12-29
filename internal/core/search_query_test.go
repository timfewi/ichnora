package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mattn/go-sqlite3"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

func TestCandidateExaminationLimitFailsExplicitlyAfterSQLFilters(t *testing.T) {
	ctx := context.Background()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "synthetic.db"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES ('p', 'synthetic', '')`); err != nil {
			return err
		}
		insert, err := tx.PrepareContext(ctx, `INSERT INTO claims
			(id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
			VALUES (?, 'p', ?, 'Synthetic', '', 'observed', 'observed', '{}', ?, '')`)
		if err != nil {
			return err
		}
		defer insert.Close()
		for n := 0; n <= maxSearchCandidates; n++ {
			id := fmt.Sprintf("synthetic-%05d", n)
			if _, err := insert.ExecContext(ctx, id, "note", id); err != nil {
				return err
			}
		}
		_, err = insert.ExecContext(ctx, "selected-decision", "decision", "selected-decision")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	visited := 0
	err = walkClaims(ctx, st.Read(), Scope{ProjectID: "p"}, contract.SearchRequest{}, searchTerms{}, "", "", func(claimRow) error {
		visited++
		return nil
	})
	if !errors.Is(err, errSearchTooBroad) || visited != maxSearchCandidates {
		t.Fatalf("broad search did not fail explicitly at its examination bound: visited=%d err=%v", visited, err)
	}
	visited = 0
	err = walkClaims(ctx, st.Read(), Scope{ProjectID: "p"}, contract.SearchRequest{Kinds: []string{"decision"}}, searchTerms{}, "", "", func(cl claimRow) error {
		visited++
		if cl.ID != "selected-decision" {
			t.Fatalf("kind filter selected %s", cl.ID)
		}
		return nil
	})
	if err != nil || visited != 1 {
		t.Fatalf("SQL filter did not narrow before examination limit: visited=%d err=%v", visited, err)
	}
}

// The index offers every word with the same beginning. Only real matches may
// use up the limit.
func TestLongerWordsDoNotExhaustTheLimit(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "synthetic.db"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES ('p', 'synthetic', '');
			INSERT INTO sessions (id, harness, native_id, project_id, first_seen, last_seen) VALUES ('s', 'test', 's', 'p', '', '');
			WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 10000)
			INSERT INTO turns (id, session_id, project_id, first_event, last_event, text, digest)
			SELECT 'turn-' || i, 's', 'p', '', '', iif(i < 10000, 'theme', 'them') || ' clm_0123456789abcdef01234567', '' FROM n;
			WITH RECURSIVE n(i) AS (SELECT 0 UNION ALL SELECT i + 1 FROM n WHERE i < 10000)
			INSERT INTO claims (id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
			SELECT 'claim-' || i, 'p', 'note', iif(i < 10000, 'theme', 'them'), 'clm_0123456789abcdef01234567', 'observed', 'observed', '{}', i, '' FROM n`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := st.Read().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	s := Scope{ProjectID: "p"}
	// Neither do hidden claim IDs, not even one that the query guessed.
	for query, want := range map[string]int{"theme": maxSearchCandidates, "themselves clm_0123456789abcdef01234567": 0} {
		terms := parseTerms(query)
		turns, err := turnCandidates(ctx, tx, s, contract.SearchRequest{}, terms, "", "")
		if err != nil || len(turns) != want {
			t.Errorf("%s: %d turns: %v", query, len(turns), err)
		}
		claims := 0
		if err := walkClaims(ctx, tx, s, contract.SearchRequest{}, terms, "", "", func(claimRow) error {
			claims++
			return nil
		}); err != nil || claims != want {
			t.Errorf("%s: %d claims: %v", query, claims, err)
		}
	}
}

func TestEnrollmentResultsUseTheWriteTransaction(t *testing.T) {
	root := t.TempDir()
	project := filepath.Join(root, "code", "project")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), filepath.Join(root, "state.db"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	c := New(st, config.Config{WorkspaceRoots: []string{filepath.Dir(project)}}, make([]byte, 32), slog.Default())
	caller := Caller{Roles: map[contract.Role]bool{contract.RoleAdmin: true}}
	req := contract.AdminRequest{Path: project}
	initial, err := c.Enroll(t.Context(), caller, req)
	if err != nil {
		t.Fatal(err)
	}
	// A post-commit read would block and report a failure for an already
	// committed policy change while the only reader is occupied.
	reader, err := st.Read().Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	p, err := c.Withdraw(ctx, caller, contract.AdminRequest{Project: initial.ID})
	if err != nil || p.Enrolled || p.ID != initial.ID || len(p.Roots) != 1 {
		t.Fatalf("withdraw: %+v, %v", p, err)
	}
	if _, err := c.Withdraw(ctx, caller, contract.AdminRequest{Project: initial.ID}); err != nil {
		t.Fatal(err)
	}
	p, err = c.Enroll(ctx, caller, req)
	if err != nil || !p.Enrolled || p.ID != initial.ID || len(p.Roots) != 1 || p.Roots[0] != initial.Roots[0] {
		t.Fatalf("re-enroll: %+v, %v", p, err)
	}
	if _, err := c.Enroll(ctx, caller, req); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Generation(ctx, reader); err != nil || got != 3 {
		t.Fatalf("only three changes should invalidate cursors, got %d: %v", got, err)
	}
}

func TestStatusReadsOneGeneration(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	root := t.TempDir()
	project := filepath.Join(root, "code", "project")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(root, "status.db"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `
			INSERT INTO projects(id,name,created_at) VALUES ('p','example','');
			INSERT INTO claims(id,project_id,kind,title,body,asserted,status,origin,lineage,created_at)
				VALUES ('c','p','note','fixture','','observed','observed','{}','source','');
			INSERT INTO roots(path,project_id,worktree_id,kind,added_at) VALUES (?,'p','w','primary','')`, project)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// Commit a dispute during the version lookup, without racing a sleep
	// against the status queries. Each committed generation has one claim.
	conn, err := st.Read().Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	changed := false
	err = conn.Raw(func(raw any) error {
		return raw.(*sqlite3.SQLiteConn).RegisterFunc("sqlite_version", func() (string, error) {
			changed = true
			return "test", st.Write(ctx, func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, "UPDATE claims SET status='disputed' WHERE id='c'"); err != nil {
					return err
				}
				return store.BumpGeneration(ctx, tx)
			})
		}, false)
	})
	conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	c := New(st, config.Config{WorkspaceRoots: []string{filepath.Dir(project)}}, make([]byte, 32), slog.Default())
	caller := Caller{Cwd: project, Roles: map[contract.Role]bool{contract.RoleReader: true}}
	status, _, err := c.Status(ctx, caller, contract.StatusRequest{Detail: true})
	if err != nil {
		t.Fatal(err)
	}
	generation := status.Service["generation"].(int64)
	if !changed || status.Counts["claims_active"] != 1-int(generation) || status.Counts["claims_disputed"] != int(generation) {
		t.Fatalf("mixed generations: %d, counts %+v", generation, status.Counts)
	}
}

func TestSearchResolvesEnrollmentInItsReadSnapshot(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	project := filepath.Join(workspace, "project")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(root, "synthetic.db"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES ('p', 'synthetic', '')`); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO roots (path, project_id, worktree_id, kind, added_at) VALUES (?, 'p', 'w', 'primary', '')`, project)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	c := New(st, config.Config{WorkspaceRoots: []string{workspace}}, make([]byte, 32), slog.New(slog.NewTextHandler(io.Discard, nil)))
	var once sync.Once
	// The request clock is called while preparing external applicability state.
	// Withdraw then, before the read snapshot starts, to reproduce the race with
	// a previously resolved scope without nondeterministic goroutine timing.
	c.Now = func() time.Time {
		once.Do(func() {
			if err := st.Write(ctx, func(tx *sql.Tx) error {
				if _, err := tx.ExecContext(ctx, `UPDATE projects SET enrolled = 0 WHERE id = 'p'`); err != nil {
					return err
				}
				return store.BumpGeneration(ctx, tx)
			}); err != nil {
				t.Fatal(err)
			}
		})
		return time.Now()
	}
	_, _, err = c.Search(ctx, Caller{Cwd: project, Roles: map[contract.Role]bool{contract.RoleReader: true}}, contract.SearchRequest{})
	if !errors.Is(err, errNoScope) {
		t.Fatalf("withdrawn enrollment was reused outside the data snapshot: %v", err)
	}
}

// Legacy stored lineage strings can differ even when current source resolution
// identifies the same evidence. Search must collapse their resolved lineage.
func TestSearchDeduplicatesResolvedSupportDespiteStoredLineage(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	project := filepath.Join(workspace, "project")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0o700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(ctx, filepath.Join(root, "synthetic.db"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES ('p', 'synthetic', '')`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO roots (path, project_id, worktree_id, kind, added_at) VALUES (?, 'p', 'w', 'primary', '')`, project); err != nil {
			return err
		}
		for _, id := range []string{"clm_first", "clm_second"} {
			if _, err := tx.ExecContext(ctx, `INSERT INTO claims
				(id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
				VALUES (?, 'p', 'summary', 'Synthetic summary', '', 'inferred', 'inferred', '{}', ?, '')`, id, "legacy:"+id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO refs (claim_id, role, kind, ref, root) VALUES (?, 'support', 'external', 'same-source', 'external:synthetic-shared-root')`, id); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	c := New(st, config.Config{WorkspaceRoots: []string{workspace}}, make([]byte, 32), slog.New(slog.NewTextHandler(io.Discard, nil)))
	out, _, err := c.Search(ctx, Caller{Cwd: project, Roles: map[contract.Role]bool{contract.RoleReader: true}}, contract.SearchRequest{})
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 1 || out.Omitted.Duplicates != 1 || out.Items[0].Provenance.Support != 1 {
		t.Fatalf("resolved shared evidence was treated as independent lineages: %+v", out)
	}
}

// The index does not know the lower case of some letters, but it ignores the
// case of a hidden ID. Correct and wrong guesses must still agree.
func TestGuessedIDsChangeNoResult(t *testing.T) {
	ctx := t.Context()
	st, err := store.Open(ctx, filepath.Join(t.TempDir(), "synthetic.db"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	if err := st.Write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, created_at) VALUES ('p', 'synthetic', '');
			INSERT INTO sessions (id, harness, native_id, project_id, first_seen, last_seen) VALUES ('s', 'test', 's', 'p', '', '');
			INSERT INTO turns (id, session_id, project_id, first_event, last_event, text, digest)
			VALUES ('turn', 's', 'p', '', '', 'Ꭰ pump clm_00000000000000000000000clm_0123456789abcdef01234567', ''),
				('loop', 's', 'p', '', '', 'clm_111111111111111111111111 111111111111111111111111 111111111111111111111111', '');
			INSERT INTO claims (id, project_id, kind, title, body, asserted, status, origin, lineage, created_at)
			VALUES ('claim', 'p', 'note', 'Ꭰ', 'pump clm_00000000000000000000000clm_0123456789abcdef01234567', 'observed', 'observed', '{}', 'a', ''),
				('loop', 'p', 'note', 'Loop', 'clm_111111111111111111111111 111111111111111111111111 111111111111111111111111', 'observed', 'observed', '{}', 'b', '')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	tx, err := st.Read().BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	s := Scope{ProjectID: "p"}
	digits, loops := strings.Repeat("1", 24), 0
	repeated := parseTerms(digits + "_" + digits)
	if turns, err := turnCandidates(ctx, tx, s, contract.SearchRequest{}, repeated, "", ""); err != nil || len(turns) != 1 {
		t.Errorf("a phrase that also overlaps a hidden ID: %d turns: %v", len(turns), err)
	}
	if err := walkClaims(ctx, tx, s, contract.SearchRequest{}, repeated, "", "", func(claimRow) error {
		loops++
		return nil
	}); err != nil || loops != 1 {
		t.Errorf("a phrase that also overlaps a hidden ID: %d claims: %v", loops, err)
	}
	for text, want := range map[string]bool{"Key[unavailable]": false, "[unavailable]key": false, "[unavailable]": false,
		"Key [unavailable]": true, "[unavailable]/key": true} {
		if got, err := visibleMatch(ctx, `"key" OR "unavailable"`, "", text); err != nil || got != want {
			t.Errorf("%s: %t, %v", text, got, err)
		}
	}
	joined := "clm_00000000000000000000000clm_0123456789abcdef01234567"
	if got, err := visibleText(ctx, tx, s, "a "+joined+" b"); err != nil || got != "a [unavailable] b" {
		t.Errorf("IDs that share a character: %q, %v", got, err)
	}
	if got := hideSpans(joined, claimSpans(joined)[:1]); got != "[unavailable]"+joined[28:] {
		t.Errorf("only the first ID is hidden: %q", got)
	}
	if got := hideSpans(joined, claimSpans(joined)[1:]); got != joined[:27]+"[unavailable]" {
		t.Errorf("only the second ID is hidden: %q", got)
	}
	for _, id := range []string{"CLM_0123456789ABCDEF01234567", "0123456789abcdef01234567", "CLM_FEDCBA987654321001234567"} {
		terms := parseTerms("ꭰ " + id)
		turns, err := turnCandidates(ctx, tx, s, contract.SearchRequest{}, terms, "", "")
		if err != nil || len(turns) != 0 {
			t.Errorf("%s: %d turns: %v", id, len(turns), err)
		}
		// The index merges a phrase with the word that it overlaps.
		overlap, claims := parseTerms("pump pump_"+id), 0
		if turns, err = turnCandidates(ctx, tx, s, contract.SearchRequest{}, overlap, "", ""); err != nil || len(turns) != 1 {
			t.Errorf("pump_%s: %d turns: %v", id, len(turns), err)
		}
		if err := walkClaims(ctx, tx, s, contract.SearchRequest{}, overlap, "", "", func(claimRow) error {
			claims++
			return nil
		}); err != nil || claims != 1 {
			t.Errorf("pump_%s: %d claims: %v", id, claims, err)
		}
		if err := walkClaims(ctx, tx, s, contract.SearchRequest{}, terms, "", "", func(cl claimRow) error {
			t.Errorf("%s selects %s", id, cl.ID)
			return nil
		}); err != nil {
			t.Error(err)
		}
	}
}
