package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

// Synthetic fixtures live only in a temporary state directory. The first
// three claims reference the same path via the three supported ref kinds.
// The oldest conflict has to survive traversal, even on the last batch.
func retrievalFixture(t testing.TB, n int) (*Core, Caller, Scope) {
	t.Helper()
	c, user := syntheticCore(t)
	ctx := t.Context()
	s, err := c.scope(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	content := []byte(`{"port":9090}`)
	for _, path := range []string{"target.json", "rest.json"} {
		if err := os.WriteFile(filepath.Join(user.Cwd, path), content, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.store.Write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `WITH RECURSIVE seq(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM seq WHERE i<?)
    INSERT INTO claims (id,project_id,worktree_id,kind,title,body,asserted,status,origin,lineage,created_at)
    SELECT printf('clm_%024x',i),?,?,'decision',printf('Synthetic %d',i),'file decision','observed','observed','{}',printf('self:%d',i),
     strftime('%Y-%m-%dT%H:%M:%f000000Z','2026-01-01',printf('+%d seconds',i)) FROM seq`, n, s.ProjectID, s.Worktree); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO refs (claim_id,role,kind,ref,detail)
    SELECT id,'depends',kind,CASE kind WHEN 'ast' THEN path||'#Key' WHEN 'json_field' THEN json_array(path,'port') ELSE path END,
    json_object('kind',kind,'path',path,'sha256',?,'symbol',CASE WHEN kind='ast' THEN 'Key' ELSE '' END,
    'field',CASE WHEN kind='json_field' THEN 'port' ELSE '' END,'value',CASE WHEN kind='json_field' THEN '9090' ELSE '' END)
    FROM (SELECT id,CASE rowid WHEN 2 THEN 'ast' WHEN 3 THEN 'json_field' ELSE 'file' END kind,
          CASE WHEN rowid<=3 THEN 'target.json' ELSE 'rest.json' END path FROM claims)`, digestBytes(content)); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO links VALUES (printf('clm_%024x',2),printf('clm_%024x',1),'contradicts')`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return c, user, s
}

type queryMeter struct {
	querier
	calls        int
	candidateSQL string
	args         []any
}

func (m *queryMeter) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	m.calls++
	if m.candidateSQL == "" && strings.Contains(query, "c.rowid > ?") {
		m.candidateSQL, m.args = query, args
	}
	return m.querier.QueryContext(ctx, query, args...)
}
func (m *queryMeter) QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row {
	m.calls++
	return m.querier.QueryRowContext(ctx, query, args...)
}
func (m *queryMeter) explain(t testing.TB) {
	t.Helper()
	rows, err := m.querier.QueryContext(t.Context(), "EXPLAIN QUERY PLAN "+m.candidateSQL, m.args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var i, j, k int
		var detail string
		if err := rows.Scan(&i, &j, &k, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log(strings.Join(plan, " | "))
}

func TestExactFileFilterAtCandidateLimit(t *testing.T) {
	c, user, s := retrievalFixture(t, 10001)
	ctx := t.Context()
	req := contract.SearchRequest{FileFilter: "target.json", Projection: "compact"}
	visited := 0
	if err := walkClaims(ctx, c.store.Read(), s, req, "", "", "", func(cl claimRow) error { visited++; return nil }); err != nil || visited != 3 {
		t.Fatalf("examined %d: %v", visited, err)
	}
	r, _, err := c.Search(ctx, user, req)
	if err != nil || !r.Complete || r.Totals.Conflicts != 2 || r.Totals.Working != 1 || len(r.Items) != 3 || r.Items[0].ConflictCount != 1 || r.Items[0].Title != "" {
		t.Fatalf("narrow search: %+v %v", r, err)
	}
	if _, _, err := c.Search(ctx, user, contract.SearchRequest{}); !errors.Is(err, errSearchTooBroad) {
		t.Fatalf("broad search: %v", err)
	}
}

// The meter wraps the real ranking path. Keep latency samples and plans in
// the benchmark output only. Measure after population and before teardown.
func BenchmarkScopedRetrieval(b *testing.B) {
	for _, n := range []int{200, 504, 5000, 10000, 10001} {
		b.Run(fmt.Sprint(n), func(b *testing.B) {
			c, _, s := retrievalFixture(b, n)
			for _, filter := range []string{"", "target.json"} {
				if n > maxSearchCandidates && filter == "" {
					continue
				}
				name := "broad"
				if filter != "" {
					name = "exact"
				}
				b.Run(name, func(b *testing.B) {
					ctx := b.Context()
					req := contract.SearchRequest{View: "working", Limit: 10, FileFilter: filter}
					visited := 0
					if err := walkClaims(ctx, c.store.Read(), s, req, "", "", "", func(claimRow) error { visited++; return nil }); err != nil {
						b.Fatal(err)
					}
					samples := make([]time.Duration, 0, b.N)
					var m *queryMeter
					var size int
					b.ReportAllocs()
					b.ResetTimer()
					for range b.N {
						start := time.Now()
						tx, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
						if err != nil {
							b.Fatal(err)
						}
						m = &queryMeter{querier: tx}
						ev, err := c.evaluator(ctx, m)
						if err != nil {
							b.Fatal(err)
						}
						r, err := c.searchPage(ctx, m, s, ev, req, 8192, "", "", nil)
						if err != nil {
							b.Fatal(err)
						}
						data, err := contract.Encode("search", r, 8192)
						if err != nil {
							b.Fatal(err)
						}
						size = len(data)
						tx.Rollback()
						samples = append(samples, time.Since(start))
					}
					b.StopTimer()
					slices.Sort(samples)
					b.ReportMetric(float64(samples[len(samples)/2].Microseconds()), "p50-us")
					b.ReportMetric(float64(samples[(len(samples)*95-1)/100].Microseconds()), "p95-us")
					b.ReportMetric(float64(m.calls), "SQL/op")
					b.ReportMetric(float64(size), "response-B")
					b.ReportMetric(float64(visited), "candidates/op")
					m.querier = c.store.Read()
					m.explain(b)
				})
			}
		})
	}
}

// The scalar path is the reference for ordering, lost-state markers,
// transitive roots and conflicts. Include ancestors outside the batch.
func TestBatchEvidenceMatchesIndividualReads(t *testing.T) {
	c, user, s := retrievalFixture(t, 504)
	ctx := t.Context()
	parent := fmt.Sprintf("clm_%024x", 1)
	refs := []contract.Ref{{Kind: "file", Path: "target.json"}, {Kind: "file", Path: "rest.json"}}
	derived, err := c.Capture(ctx, user, contract.CaptureRequest{Claims: []contract.ClaimInput{
		{Kind: "summary", Title: "Derivative", Support: refs, Depends: refs, DerivedFrom: []string{parent}},
		{Kind: "decision", Title: "Conflicting", Contradicts: []string{parent}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Update(ctx, user, contract.UpdateRequest{ID: derived.IDs[1], Status: "invalidated", Reason: "unsupported"}); err != nil {
		t.Fatal(err)
	}
	q := c.store.Read()
	ev, err := c.evaluator(ctx, q)
	if err != nil {
		t.Fatal(err)
	}
	req := contract.SearchRequest{Files: []string{"target.json"}}
	compared := 0
	err = walkClaimBatches(ctx, q, s, req, "", "", "", func(batch []claimRow) error {
		ids := make([]string, len(batch))
		for i, cl := range batch {
			ids[i] = cl.ID
		}
		evidence, err := batchEvidence(ctx, q, s, ids, ev.now)
		if err != nil {
			return err
		}
		for _, cl := range batch {
			refs, err := loadRefs(ctx, q, cl.ID)
			if err != nil {
				return err
			}
			conflicts, err := conflictsOf(ctx, q, s, cl.ID, ev.now)
			if err != nil {
				return err
			}
			if !slices.Equal(refs, evidence[cl.ID].refs) || !slices.Equal(conflicts, evidence[cl.ID].conflicts) {
				t.Fatalf("different batch evidence for %s", cl.ID)
			}
			roots, err := claimSupportRoots(ctx, q, s.ProjectID, cl.ID, 0, map[string][]string{})
			if err != nil {
				return err
			}
			v, err := ev.effective(q, s, cl, refs, 0)
			if err != nil {
				return err
			}
			cl.Lineage = lineageOf(cl.ID, roots)
			want := rankEvaluatedClaim(cl, req, nil, s, refs, v, conflicts, len(roots), ev.at)
			got, err := c.rankClaim(ctx, q, ev, s, cl, evidence[cl.ID], req, nil, map[string][]string{}, ev.at, false)
			if err != nil {
				return err
			}
			if mustJSON(got.item) != mustJSON(want.item) || got.score != want.score || got.duplicateKey != want.duplicateKey || got.unknown != want.unknown {
				t.Fatalf("ranking drift: %s", cl.ID)
			}
			compared++
		}
		return nil
	})
	if err != nil || compared != 506 {
		t.Fatalf("compared %d: %v", compared, err)
	}
}
