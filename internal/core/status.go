package core

import (
	"context"
	"maps"
	"slices"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

type historicalAdapter struct {
	ObservedBoundaries map[string]int `json:"observed_boundaries"`
}

// StatusResult is the bounded health and coverage report.
type StatusResult struct {
	Features    []string                     `json:"features,omitempty"`
	Service     map[string]any               `json:"service"`
	Scope       *contract.ScopeInfo          `json:"scope"`
	ScopeGap    string                       `json:"scope_gap,omitempty"`
	Storage     map[string]any               `json:"storage"`
	Environment map[string]any               `json:"environment"`
	Adapters    map[string]historicalAdapter `json:"adapters"`
	Tools       map[string]bool              `json:"evidence_tools"`
	Counts      map[string]int               `json:"counts,omitempty"`
	Gaps        []string                     `json:"gaps"`
	Omitted     int                          `json:"omitted_budget"`
	Complete    bool                         `json:"complete"`
	Budget      contract.BudgetInfo          `json:"budget"`
}

// Trim drops historical adapter observations, gap texts, then per-project counts.
func (r *StatusResult) Trim() bool {
	switch {
	case len(r.Adapters) > 0:
		delete(r.Adapters, slices.Min(slices.Collect(maps.Keys(r.Adapters))))
	case len(r.Gaps) > 0:
		r.Gaps = r.Gaps[:len(r.Gaps)-1]
	case r.Counts != nil:
		r.Counts = nil
	case len(r.Features) > 0:
		r.Features = nil
	default:
		return false
	}
	r.Omitted++
	r.Complete = false
	return true
}

// Status reports health, scope, storage, environment and historical boundaries.
func (c *Core) Status(ctx context.Context, caller Caller, req contract.StatusRequest) (*StatusResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	// Scope, generation and all counts must describe one committed state.
	db, err := c.beginScopedRead(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	defer db.Rollback()
	s, scopeErr := c.scopeAt(ctx, db, caller)
	if scopeErr != nil && (caller.BoundRoot != "" || scopeErr != errNoScope) {
		return nil, 0, scopeErr
	}
	schema, sqlite, err := store.Versions(ctx, db)
	if err != nil {
		return nil, 0, err
	}
	gen, err := store.Generation(ctx, db)
	if err != nil {
		return nil, 0, err
	}
	epoch, err := store.RestoreEpoch(ctx, db)
	if err != nil {
		return nil, 0, err
	}
	res := &StatusResult{
		Features: []string{"evidence_codes", "checkpoint_patch", "chunked_read", "search_retry", "request_id", "claim_preconditions", "timeline", "effective_dates", "file_filter", "compact_search", "task_pages", "task_changes", "executions_v1", "context_explain", "cleanup_control_v1", "relocation_v1", "recovery_v1", "spaces_v1"},
		Service: map[string]any{"version": contract.ReleaseVersion, "contract": contract.Version, "sqlite": sqlite,
			"schema": schema, "generation": gen, "restore_epoch": epoch, "model_calls": "none"},
		Storage:  map[string]any{"bytes": c.store.Size(), "write_limit_bytes": c.cfg.Limits.MaxDBBytes + c.cfg.Limits.CaptureReserve},
		Adapters: map[string]historicalAdapter{}, Tools: map[string]bool{}, Gaps: []string{}, Complete: true,
		Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit},
	}
	if caller.BoundRoot != "" {
		res.Features = []string{"evidence_codes", "chunked_read", "search_retry", "file_filter", "compact_search", "context_explain", "recovery_v1"}
	}
	res.Features = append(res.Features, "working_set_v1", "context_objective")
	if env, gap := c.environment(); env != nil {
		res.Environment = map[string]any{"epoch": env.ActivationEpoch, "format": env.Format}
	} else {
		res.Environment = map[string]any{"epoch": nil, "gap": gap}
	}
	for _, t := range []string{"tabula", "agent-evidence", "ast-index"} {
		res.Tools[t] = c.tools.Available(t)
		if !res.Tools[t] && c.tools.Configured(t) {
			res.Gaps = append(res.Gaps, t+": missing_adapter; core retrieval continues without it")
		}
	}
	if scopeErr == errNoScope {
		if res.ScopeGap, err = c.scopeGap(ctx, db, caller.Cwd); err != nil {
			return nil, 0, err
		}
	} else {
		info := s.info()
		res.Scope = &info
		res.Counts = map[string]int{}
		for name, q := range map[string]string{
			"claims_active":        `SELECT count(*) FROM claims WHERE project_id = ? AND status IN ('observed', 'inferred')`,
			"claims_unsupported":   `SELECT count(*) FROM claims WHERE project_id = ? AND status = 'unsupported'`,
			"claims_disputed":      `SELECT count(*) FROM claims WHERE project_id = ? AND status = 'disputed'`,
			"claims_history":       `SELECT count(*) FROM claims WHERE project_id = ? AND status IN ('superseded', 'invalidated')`,
			"tasks_open":           `SELECT count(*) FROM tasks WHERE project_id = ? AND state IN ('active', 'blocked', 'reopened')`,
			"sessions":             `SELECT count(*) FROM sessions WHERE project_id = ?`,
			"events":               `SELECT count(*) FROM events WHERE project_id = ?`,
			"unattributed_events":  `SELECT count(*) FROM events e JOIN sessions x ON x.id = e.session_id WHERE x.project_id = ? AND e.project_id IS NULL`,
			"malformed_lines":      `SELECT coalesce(sum(k.malformed), 0) FROM cursors k JOIN sessions x ON x.id = k.session_id WHERE x.project_id = ?`,
			"oversized_lines":      `SELECT coalesce(sum(k.oversized), 0) FROM cursors k JOIN sessions x ON x.id = k.session_id WHERE x.project_id = ?`,
			"transcript_rotations": `SELECT coalesce(sum(k.rotations), 0) FROM cursors k JOIN sessions x ON x.id = k.session_id WHERE x.project_id = ?`,
		} {
			var n int
			if err := db.QueryRowContext(ctx, q, s.ProjectID).Scan(&n); err != nil {
				return nil, 0, err
			}
			res.Counts[name] = n
		}
		if res.Counts["unattributed_events"] > 0 {
			res.Gaps = append(res.Gaps, "some session events could not be attributed to this project and are excluded from retrieval")
		}
		if !req.Detail {
			for name, n := range res.Counts {
				if n == 0 {
					delete(res.Counts, name)
				}
			}
		}
		rows, err := db.QueryContext(ctx, `SELECT x.harness, j.key, sum(j.value) FROM sessions x, json_each(x.boundaries) j
			WHERE x.project_id = ? GROUP BY x.harness, j.key`, s.ProjectID)
		if err != nil {
			return nil, 0, err
		}
		defer rows.Close()
		for rows.Next() {
			var harness, boundary string
			var n int
			if err := rows.Scan(&harness, &boundary, &n); err != nil {
				return nil, 0, err
			}
			adapter, ok := res.Adapters[harness]
			if !ok {
				adapter = historicalAdapter{ObservedBoundaries: map[string]int{}}
				res.Adapters[harness] = adapter
			}
			adapter.ObservedBoundaries[boundary] = n
		}
		if err := rows.Err(); err != nil {
			return nil, 0, err
		}
	}
	return res, budget, nil
}
