package core

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

// Evidence validates each support reference and dependency of a claim
// against current sources and returns bounded excerpts where available.
func (c *Core) Evidence(ctx context.Context, caller Caller, req contract.EvidenceRequest) (*contract.EvidenceResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	if req.ExcerptLines == 0 {
		req.ExcerptLines = 20
	}
	if req.ExcerptLines < 1 || req.ExcerptLines > 40 {
		return nil, 0, contract.Errf(contract.CodeInvalid, "excerpt_lines must be 1-40")
	}
	db, err := c.beginScopedRead(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	defer db.Rollback()
	s, err := c.scopeAt(ctx, db, caller)
	if err != nil {
		return nil, 0, err
	}
	if _, ok, err := inScopeClaim(ctx, db, s, req.ID); err != nil {
		return nil, 0, err
	} else if !ok {
		return nil, 0, contract.Errf(contract.CodeNotFound, "no such claim in the caller's scope")
	}
	cl, err := scanClaim(db.QueryRowContext(ctx, `SELECT `+claimColumns+` FROM claims c WHERE c.id = ?`, req.ID))
	if err != nil {
		return nil, 0, err
	}
	refs, err := loadRefs(ctx, db, req.ID)
	if err != nil {
		return nil, 0, err
	}
	ev, err := c.evaluator(ctx, db)
	if err != nil {
		return nil, 0, err
	}
	ev.fieldResults = make(map[fieldQuery]fieldResult)
	v, err := ev.effective(db, s, cl, refs, 0)
	if err != nil {
		return nil, 0, err
	}
	if err := projectClaim(ctx, db, s, &cl); err != nil {
		return nil, 0, err
	}
	res := &contract.EvidenceResult{ID: req.ID, Revision: cl.Revision, Status: cl.Status, Applicability: v.state, Checks: []contract.SupportCheck{},
		Gaps: []string{}, Complete: true, Notice: Notice, Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}}
	res.Reasons = firstN(v.reasons, 8)
	res.CheckedAt, res.ReasonCode = ev.now, v.code
	res.ValidFrom, res.ReviewDueAt, res.ExpiresAt = cl.ValidFrom, cl.ReviewDueAt, cl.Expires
	res.ReviewDue = cl.ReviewDueAt != "" && cl.ReviewDueAt <= ev.now
	res.DecisionRecord = cl.Kind == "decision"
	_, res.Author = originLabel(cl.Origin)
	projected, err := projectRefs(ctx, db, s, refs, cl.Project != s.ProjectID)
	if err != nil {
		return nil, 0, err
	}
	graph := supportGraph{project: s.ProjectID, memo: map[string][]string{}, observations: ev}
	roots, err := graph.fromRefs(ctx, db, cl.ID, cl.Kind, cl.Created, cl.Worktree, projected, 0)
	if err != nil {
		return nil, 0, err
	}
	// Roots are deduplicated across the visible graph. Caller assertions,
	// including references to Tabula sections, are not measurements.
	for _, root := range roots {
		prefix, _, _ := strings.Cut(root, ":")
		switch prefix {
		case "measured", "event", "turn", "message":
			res.Observations++
		}
	}
	res.ConflictsWith, err = conflictsOf(ctx, db, s, cl.ID, ev.now)
	if err != nil {
		return nil, 0, err
	}
	res.ConflictCount = len(res.ConflictsWith)
	if cl.Project == s.ProjectID && cl.Worktree != s.Worktree {
		res.SourceWorktree = cl.Worktree
	}
	root := ev.root(cl.Worktree)
	// Sharing a claim shares its statement and validation, not the origin
	// project's source text.
	shared := cl.Project != s.ProjectID
	if shared {
		res.Gaps = append(res.Gaps, "excerpts withheld: claim shared from another project")
	}
	if len(projected) != len(refs) {
		res.Gaps = append(res.Gaps, "some claim support is unavailable in scope")
	}
	for _, r := range projected {
		detail, err := r.stored(ctx, db, cl.Project, shared)
		if err != nil {
			return nil, 0, err
		}
		chk := contract.SupportCheck{Role: r.Role, Kind: r.Kind, Ref: r.displayRef(), Stored: raw(detail), State: r.State, CheckedAt: ev.now, Basis: "stored_record", Outcome: "not_checked"}
		if r.State == "lost" {
			gap := r.Lost
			if chk.Ref != "" {
				gap = r.Kind + " " + chk.Ref + ": " + gap
			}
			res.Gaps = append(res.Gaps, gap)
		}
		switch r.Kind {
		case "attempt":
			chk.ReasonCode = "historical_attempt"
			chk.Validation = "observed attempt; historical evidence"
			if !shared {
				problem, attempt, _ := strings.Cut(r.Ref, "/")
				var prediction, outcome string
				err := db.QueryRowContext(ctx, `SELECT prediction, outcome FROM sim_attempts
					WHERE project_id = ? AND problem = ? AND attempt = ? AND observed_at != ''`, cl.Project, problem, attempt).Scan(&prediction, &outcome)
				if errors.Is(err, sql.ErrNoRows) {
					chk.Outcome, chk.ReasonCode = "unknown", "attempt_missing"
					chk.Validation = "missing observed attempt"
					res.Gaps = append(res.Gaps, chk.Validation)
				} else if err != nil {
					return nil, 0, err
				} else {
					if err := visibleFields(ctx, db, s, &prediction, &outcome); err != nil {
						return nil, 0, err
					}
					chk.Excerpt = raw(map[string]string{"prediction": prediction, "outcome": outcome})
				}
			}
		case "checkpoint":
			var accepted bool
			err := db.QueryRowContext(ctx, `SELECT k.accepted FROM checkpoints k JOIN tasks t ON k.task_id=t.id WHERE k.id=? AND t.project_id=?`, r.Ref, cl.Project).Scan(&accepted)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				chk.Outcome, chk.ReasonCode, chk.Validation = "unknown", "checkpoint_missing", "missing checkpoint"
				res.Gaps = append(res.Gaps, chk.Validation)
			case err != nil:
				return nil, 0, err
			case accepted:
				chk.ReasonCode, chk.Validation = "checkpoint_accepted", "accepted checkpoint"
			default:
				chk.ReasonCode, chk.Validation = "checkpoint_unaccepted", "unaccepted checkpoint"
			}
		case "event", "turn":
			table := map[string]string{"event": "events", "turn": "turns"}[r.Kind]
			var text, invalid string
			err := db.QueryRowContext(ctx, `SELECT text, invalid FROM `+table+` WHERE id = ? AND project_id = ?`, r.Ref, cl.Project).Scan(&text, &invalid)
			switch {
			case errors.Is(err, sql.ErrNoRows):
				chk.Outcome, chk.ReasonCode = "unknown", "source_missing"
				chk.Validation = "missing: source record deleted or expired"
				res.Gaps = append(res.Gaps, r.Kind+" "+r.Ref+": source record missing")
			case err != nil:
				return nil, 0, err
			case invalid != "":
				if err := visibleFields(ctx, db, s, &invalid); err != nil {
					return nil, 0, err
				}
				chk.ReasonCode = "source_invalidated"
				chk.Validation = "invalidated: " + invalid
			default:
				chk.ReasonCode = "source_present"
				chk.Validation = "present"
				if !shared {
					if err := visibleFields(ctx, db, s, &text); err != nil {
						return nil, 0, err
					}
					ex, _ := contract.Truncate(text, 2048)
					chk.Excerpt = raw(map[string]string{"text": ex})
				}
			}
		case "claim":
			if r.State == "lost" {
				chk.ReasonCode = "support_lost"
				chk.Validation = r.Lost
				break
			}
			sv, err := ev.premise(db, s, cl, r.Ref, 1)
			if err != nil {
				return nil, 0, err
			}
			chk.Outcome, chk.ReasonCode = sv.comparison().Outcome, sv.code
			chk.Basis = "premise"
			chk.Validation = "source applicability: " + sv.state
			if !shared && len(sv.reasons) > 0 {
				chk.Validation += " (" + sv.reasons[0] + ")"
			}
		case "file", "ast", "json_field", "revision", "environment", "tabula":
			dv := verdict{state: ApCurrent}
			ev.dep(&dv, root, r.Detail)
			chk.Outcome, chk.ReasonCode = dv.comparison().Outcome, dv.code
			switch {
			case r.Kind == "environment":
				chk.Basis = "environment"
			case cl.Worktree == s.Worktree:
				chk.Basis = "calling_worktree"
			default:
				chk.Basis = "source_worktree"
				if r.Role == "depends" {
					calling := contract.Comparison{Outcome: "unknown", ReasonCode: "foreign_worktree"}
					if !shared {
						var target verdict
						ev.dep(&target, s.Root, r.Detail)
						calling = target.comparison()
					}
					chk.Calling = &calling
				}
			}
			chk.Validation = dv.state + ": " + strings.Join(dv.reasons, "; ")
			if r.Kind == "file" || r.Kind == "ast" {
				c.fileEvidence(ctx, ev, root, r, req.ExcerptLines, !shared, &chk, res)
			}
			if r.Kind == "tabula" {
				chk.Adapter = "tabula"
			}
		default:
			chk.ReasonCode = "caller_assertion"
			chk.Validation = "unverifiable: caller assertion"
		}
		if r.State == "lost" && chk.ReasonCode == "source_present" {
			chk.ReasonCode = "support_lost"
		}
		res.Checks = append(res.Checks, chk)
	}
	if len(refs) == 0 {
		res.Gaps = append(res.Gaps, "no support or dependencies recorded")
	}
	res.GapsTotal = len(res.Gaps)
	return res, budget, nil
}

func (c *Core) fileEvidence(ctx context.Context, ev *evaluator, root string, r refRow, lines int, excerpt bool, chk *contract.SupportCheck, res *contract.EvidenceResult) {
	if root == "" {
		chk.Validation = "unknown: worktree root no longer mapped"
		return
	}
	f := ev.file(root, r.Detail.Path)
	legacy := r.legacyFileSupport()
	switch {
	case f.err != nil:
		chk.Validation = "missing: file unavailable: " + r.Detail.Path
		res.Gaps = append(res.Gaps, "file "+r.Detail.Path+" unavailable")
		return
	case legacy && f.digest != r.Detail.SHA256:
		chk.Outcome, chk.ReasonCode = "unknown", "legacy_digest_unverified"
		chk.Validation = "current file differs from a digest of unknown origin"
		res.Gaps = append(res.Gaps, "cannot confirm historical digest for "+r.Detail.Path)
		return
	case legacy:
		chk.Validation = "matches the recorded digest now"
	case f.digest != r.Detail.SHA256:
		chk.Validation = "changed since capture"
		if excerpt {
			chk.Current = f.digest
		}
	default:
		chk.Validation = "unchanged"
	}
	if !excerpt {
		return
	}
	// Exact excerpts come from agent-evidence with the stored digest as guard.
	start := r.Detail.Line
	if start < 1 {
		start = 1
	}
	out := c.tools.Read(ctx, root, r.Detail.Path, start, lines, 4096, r.Detail.SHA256)
	chk.Adapter = "agent-evidence:" + out.Status
	if out.Status == "ok" {
		chk.Excerpt = out.Output
	}
	if r.Kind == "ast" {
		abs, err := c.pol.Source(root, r.Detail.Path)
		if err == nil {
			a := c.tools.ASTFreshness(ctx, abs)
			chk.Adapter += "; ast-index:" + a.Status
		}
	}
}
