package core

import (
	"context"

	"github.com/timfewi/ichnora/internal/contract"
)

// rankedPage binds a continuation to current authorization, query and data.
// Synchronization tokens have a separate, stable upper-bound protocol.
func (c *Core) rankedPage(ctx context.Context, q querier, s Scope, kind string, filters any, cursor string, limit, budget int) (contract.Page, int, error) {
	p := contract.Page{Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}}
	if limit == 0 {
		limit = 20
	}
	if limit < 1 || limit > 50 {
		return p, 0, contract.Errf(contract.CodeInvalid, "limit must be between 1 and 50")
	}
	gen, err := c.scopeGeneration(ctx, q, s)
	if err != nil {
		return p, 0, err
	}
	scope := c.sign(s.ProjectID, s.Worktree)[:16]
	query := c.sign(kind, mustJSON(filters))[:16]
	if cursor != "" {
		p.Start, err = c.decodeCursor(cursor, gen, scope, query)
		if err != nil {
			return p, 0, err
		}
	}
	p.Cursor = func(n int) string { return c.encodeCursor(n, gen, scope, query) }
	return p, limit, nil
}

// recordChunk runs only after normal read authorization and projection.
// Bind offsets to those precise bytes as even a file edit can change a
// record without a database write.
func (c *Core) recordChunk(ctx context.Context, q querier, s Scope, cursor string, r *contract.ReadResult) error {
	data, err := contract.Marshal(r.Records[0])
	if err != nil {
		return err
	}
	digest := digestBytes(data)
	budget := r.Budget.MaxBytes
	p, _, err := c.rankedPage(ctx, q, s, "read", digest, cursor, 1, budget)
	if err != nil {
		return err
	}
	if p.Start >= len(data) {
		return errCursor
	}
	r.Records = r.Records[:0]
	r.Chunk = &contract.RecordChunk{Offset: p.Start, Total: len(data), SHA256: digest}
	// The last fragment has no cursor and can hold more data. Try it first,
	// then search the monotone prefix sizes for a non-final fragment.
	remaining := len(data) - p.Start
	window := string(data[p.Start:min(len(data), p.Start+budget+1)])
	fits := func(n int) (bool, error) {
		r.Chunk.Data, _ = contract.Truncate(window, n)
		r.Complete = len(r.Chunk.Data) == remaining
		r.NextCursor = ""
		if !r.Complete {
			r.NextCursor = p.Cursor(p.Start + len(r.Chunk.Data))
		}
		raw, err := contract.Marshal(contract.Response{Contract: contract.Version, OK: true, Op: "read", Result: r})
		return len(raw) <= budget, err
	}
	if remaining <= budget {
		if ok, err := fits(remaining); ok || err != nil {
			return err
		}
	}
	lo, hi := 0, min(remaining-1, budget)
	for lo < hi {
		mid := lo + (hi-lo+1)/2
		ok, err := fits(mid)
		if err != nil {
			return err
		}
		if ok {
			lo = mid
		} else {
			hi = mid - 1
		}
	}
	if _, err := fits(lo); err != nil {
		return err
	}
	if len(r.Chunk.Data) == 0 {
		return contract.Errf(contract.CodeInsufficientBudget, "read fragment exceeds max_bytes")
	}
	return nil
}
