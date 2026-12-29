package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func TestProjectionMatchesScalar(t *testing.T) {
	c, _, s, active, revoked := projectionFixture(t)
	ctx := t.Context()
	tx, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	check := func(body string, calls int) {
		t.Helper()
		want := embeddedClaim.ReplaceAllStringFunc(body, func(id string) string {
			_, ok, err := inScopeClaim(ctx, tx, s, id)
			if err != nil {
				t.Fatal(err)
			}
			if !ok {
				return "[unavailable]"
			}
			return id
		})
		m := &queryMeter{querier: tx}
		got, err := visibleText(ctx, m, s, body)
		if err != nil || got != want || m.calls != calls {
			t.Fatalf("%d bytes: matches scalar=%t, calls=%d want %d, err=%v", len(body), got == want, m.calls, calls, err)
		}
	}
	check("plain text", 0)
	check("literal clm_example", 0)
	// A single foreign ID is looked up by owner first, then by grant.
	check(strings.Repeat(revoked, 64), 2)
	check(strings.Repeat(active.ClaimID, 64), 2)
	check(strings.Repeat("before "+revoked+" after "+active.ClaimID, 64), 1)
	check(projectionBody(active.ClaimID, revoked, 1), 2)
	for _, n := range []int{2, 4, 8, 64, 256, 257, 282} {
		check(projectionBody(active.ClaimID, revoked, n), (n+255)/256)
	}
	// Fill an 8192-byte field with adjacent IDs, including a revoked
	// grant and an absent ID in the second chunk.
	local := strings.Builder{}
	for i := 1; i <= 289; i++ {
		fmt.Fprintf(&local, "clm_%024x", i)
	}
	check(local.String()+active.ClaimID+revoked+"clm_ffffffffffffffffffffffff"+strings.Repeat("x", 16), 2)
}

type betweenChunks struct {
	querier
	calls int
	next  func()
}

func (q *betweenChunks) QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error) {
	q.calls++
	if q.calls == 2 {
		q.next()
	}
	return q.querier.QueryContext(ctx, query, args...)
}

func TestProjectionReadSnapshot(t *testing.T) {
	c, user, s, active, revoked := projectionFixture(t)
	ctx := t.Context()
	tx, err := c.beginScopedRead(ctx, user)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	// The active grant is first checked after a separate writer commits.
	prefix := projectionBody("clm_000000000000000000000001", revoked, 256)
	body := prefix + " " + active.ClaimID
	q := &betweenChunks{querier: tx, next: func() {
		if _, err := c.Revoke(ctx, user, contract.AdminRequest{ShareID: active.ID}); err != nil {
			t.Fatal(err)
		}
	}}
	before, err := visibleText(ctx, q, s, body)
	if err != nil || q.calls != 2 || !strings.HasSuffix(before, active.ClaimID) {
		t.Fatalf("read lost its snapshot: calls=%d, err=%v", q.calls, err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	after, err := visibleText(ctx, c.store.Read(), s, body)
	if err != nil || after != strings.TrimSuffix(before, active.ClaimID)+"[unavailable]" {
		t.Fatalf("fresh read did not reflect revocation: %v", err)
	}

	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	q = &betweenChunks{querier: c.store.Read(), next: cancel}
	if got, err := visibleText(cancelled, q, s, body); !errors.Is(err, context.Canceled) || got != "" {
		t.Fatalf("cancelled projection returned %d bytes: %v", len(got), err)
	}
	for _, input := range []string{active.ClaimID, body} {
		if got, err := visibleText(ctx, tx, s, input); !errors.Is(err, sql.ErrTxDone) || got != "" {
			t.Fatalf("closed transaction returned %d bytes: %v", len(got), err)
		}
	}
}
