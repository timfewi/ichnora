package core

import (
	"context"
	"database/sql"
	"errors"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

// Timeline explains retained state. It never uses today's local checkout
// to validate an earlier observation.
func (c *Core) Timeline(ctx context.Context, caller Caller, req contract.TimelineRequest) (*contract.TimelineResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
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
	known, err := parseTime("known_at", req.KnownAt)
	if err != nil {
		return nil, 0, err
	}
	valid, err := parseTime("valid_at", req.ValidAt)
	if err != nil {
		return nil, 0, err
	}
	if valid == "" {
		valid = known
	}
	page, limit, err := c.rankedPage(ctx, db, s, "timeline", []string{req.ID, known, valid}, req.Cursor, req.Limit, budget)
	if err != nil {
		return nil, 0, err
	}
	r := &contract.TimelineResult{Page: page, ID: req.ID, HistoryComplete: true, Verification: "unknown", Notice: Notice}
	if valid != "" {
		if known == "" {
			known = c.now()
		}
		r.ValidAt, r.KnownAt = valid, known
	}
	var entries []contract.TimelineEntry
	switch {
	case strings.HasPrefix(req.ID, "tsk_"):
		if valid != "" {
			return nil, 0, contract.Errf(contract.CodeInvalid, "effective dates apply to decision timelines only")
		}
		entries, err = taskHistory(ctx, db, s, req.ID)
	case strings.HasPrefix(req.ID, "clm_"):
		entries, err = decisionHistory(ctx, db, s, req.ID, r)
	default:
		return nil, 0, contract.Errf(contract.CodeInvalid, "timeline requires a decision or task ID")
	}
	if err != nil {
		return nil, 0, err
	}
	if len(entries) == 0 {
		return nil, 0, contract.Errf(contract.CodeNotFound, "no retained history in scope")
	}
	if len(entries) > maxSearchCandidates {
		return nil, 0, errSearchTooBroad
	}
	if page.Start >= len(entries) {
		return nil, 0, errCursor
	}
	r.Total = len(entries)
	for i := range entries {
		if entries[i].Sequence > 0 {
			if err := contract.StoredTime(entries[i].RecordedAt); err != nil {
				return nil, 0, err
			}
		}
		if entries[i].Incomplete {
			r.HistoryComplete = false
		}
	}
	if valid != "" {
		if err := asOf(ctx, db, s, r, entries); err != nil {
			return nil, 0, err
		}
	}
	r.Entries = entries[r.Start:min(len(entries), r.Start+limit)]
	for i := range r.Entries {
		e := &r.Entries[i]
		e.Reason, err = visibleText(ctx, db, s, e.Reason)
		if err != nil {
			return nil, 0, err
		}
		if e.Action == "created" || e.Action == "baseline" {
			e.Decision, err = decisionDetail(ctx, db, s, e.ID, known)
			if err != nil {
				return nil, 0, err
			}
			if e.Decision.LinksTruncated {
				r.HistoryComplete = false
			}
		}
	}
	r.SetLength(len(r.Entries))
	if r.AssertionsOmitted > 0 {
		r.Complete = false
	}
	return r, budget, nil
}

func taskHistory(ctx context.Context, q querier, s Scope, id string) ([]contract.TimelineEntry, error) {
	rows, err := q.QueryContext(ctx, `SELECT revision,at,action,prior,status,reason,related,seq,position FROM (
  SELECT k.revision,k.created_at at,'checkpoint' action,'' prior,'' status,'' reason,k.id related,coalesce(j.seq,0) seq,coalesce(j.position,0) position
  FROM checkpoints k JOIN tasks t ON k.task_id=t.id LEFT JOIN task_changes j ON j.task_id=t.id AND j.revision=k.revision
  WHERE k.task_id=? AND t.project_id=? AND k.accepted=1
  UNION ALL
  SELECT x.revision,x.at,'transition',x.from_state,x.to_state,x.reason,'',coalesce(j.seq,0),coalesce(j.position,0)
  FROM transitions x JOIN tasks t ON x.task_id=t.id LEFT JOIN task_changes j ON j.task_id=t.id AND j.revision=x.revision
  WHERE x.task_id=? AND t.project_id=?) ORDER BY revision LIMIT ?`, id, s.ProjectID, id, s.ProjectID, maxSearchCandidates+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []contract.TimelineEntry
	for rows.Next() {
		e := contract.TimelineEntry{ID: id}
		if err := rows.Scan(&e.Revision, &e.RecordedAt, &e.Action, &e.Previous, &e.Status, &e.Reason, &e.RelatedID, &e.Sequence, &e.Position); err != nil {
			return nil, err
		}
		if e.Revision == 1 && e.Action == "checkpoint" {
			e.Action = "create"
			e.Status = "active"
		}
		e.Incomplete = e.Sequence == 0
		out = append(out, e)
	}
	return out, rows.Err()
}

func decisionHistory(ctx context.Context, q querier, s Scope, id string, r *contract.TimelineResult) ([]contract.TimelineEntry, error) {
	var owner, kind string
	err := q.QueryRowContext(ctx, `SELECT c.project_id,c.kind FROM claims c WHERE c.id=? AND `+visibleClaimSQL, id, s.ProjectID, s.ProjectID).Scan(&owner, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if kind != "decision" {
		return nil, contract.Errf(contract.CodeInvalid, "claim timeline requires a decision")
	}
	if owner != s.ProjectID {
		if r.KnownAt != "" {
			return nil, contract.Errf(contract.CodeOutOfScope, "historical cutoffs require the owning project")
		}
		// Never expose the owner's private sequence, links, history or attempts.
		cl, err := scanClaim(q.QueryRowContext(ctx, "SELECT "+claimColumns+" FROM claims c WHERE c.id=?", id))
		if err != nil {
			return nil, err
		}
		if err := projectClaim(ctx, q, s, &cl); err != nil {
			return nil, err
		}
		r.Shared = true
		return []contract.TimelineEntry{{ID: id, Action: "shared_projection", Status: cl.Status, Incomplete: true,
			Decision: &contract.DecisionDetail{Title: cl.Title, Body: cl.Body, CreatedAt: cl.Created, ExpiresAt: cl.Expires, ValidFrom: cl.ValidFrom, ReviewDueAt: cl.ReviewDueAt}}}, nil
	}
	rows, err := q.QueryContext(ctx, `WITH RECURSIVE family(id) AS (
   SELECT ? WHERE ?='' OR EXISTS (SELECT 1 FROM claim_changes WHERE claim_id=? AND recorded_at<=?)
   UNION SELECT c.id
     FROM family f JOIN links l ON (l.from_id=f.id OR l.to_id=f.id) AND l.relation='supersedes'
     JOIN claims c ON c.id=CASE WHEN l.from_id=f.id THEN l.to_id ELSE l.from_id END
     WHERE c.project_id=? AND (?='' OR EXISTS (SELECT 1 FROM claim_changes WHERE claim_id=c.id AND recorded_at<=?))
     LIMIT ?
  ) SELECT j.claim_id,j.revision,j.seq,j.position,j.recorded_at,j.action,j.previous_status,j.status,j.reason,
    coalesce(j.related_id,''),j.incomplete,
    EXISTS (SELECT 1 FROM family member JOIN claim_changes gap ON gap.claim_id=member.id WHERE gap.incomplete)
   FROM claim_changes j JOIN family f ON j.claim_id=f.id WHERE j.project_id=? AND (?='' OR j.recorded_at<=?)
   ORDER BY j.seq,j.position LIMIT ?`, id, r.KnownAt, id, r.KnownAt, s.ProjectID, r.KnownAt, r.KnownAt, maxSearchCandidates+1, s.ProjectID, r.KnownAt, r.KnownAt, maxSearchCandidates+1)
	if err != nil {
		return nil, err
	}
	var out []contract.TimelineEntry
	for rows.Next() {
		var e contract.TimelineEntry
		var gap bool
		if err := rows.Scan(&e.ID, &e.Revision, &e.Sequence, &e.Position, &e.RecordedAt, &e.Action, &e.Previous, &e.Status, &e.Reason, &e.RelatedID, &e.Incomplete, &gap); err != nil {
			rows.Close()
			return nil, err
		}
		// Erasure removes links even from views predating the pruning entry.
		if gap {
			r.HistoryComplete = false
		}
		out = append(out, e)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	for i := range out {
		e := &out[i]
		if e.RelatedID != "" {
			_, visible, err := inScopeClaim(ctx, q, s, e.RelatedID)
			if err != nil {
				return nil, err
			}
			if !visible {
				e.RelatedID, e.Reason, e.Incomplete = "", "", true
			}
		}
	}
	return out, nil
}

// Keep the original assertion and rejection rationale in one retrievable
// unit. Long experiment prose is available via the indicated SIM key.
func decisionDetail(ctx context.Context, q querier, s Scope, id, known string) (*contract.DecisionDetail, error) {
	d := &contract.DecisionDetail{}
	var alternatives, consequences string
	err := q.QueryRowContext(ctx, `SELECT title,body,rationale,alternatives,consequences,created_at,
  coalesce(event_time,''),coalesce(expires_at,''),coalesce(valid_from,''),coalesce(review_due_at,'') FROM claims WHERE id=? AND project_id=?`, id, s.ProjectID).
		Scan(&d.Title, &d.Body, &d.Rationale, &alternatives, &consequences, &d.CreatedAt, &d.EventTime, &d.ExpiresAt, &d.ValidFrom, &d.ReviewDueAt)
	if err != nil {
		return nil, err
	}
	if err := contract.StoredValidity(d.ValidFrom, d.ExpiresAt, d.ReviewDueAt); err != nil {
		return nil, err
	}
	d.Alternatives, err = contract.StoredList(alternatives)
	if err != nil {
		return nil, err
	}
	d.Consequences, err = contract.StoredList(consequences)
	if err != nil {
		return nil, err
	}
	for _, p := range []*string{&d.Title, &d.Body, &d.Rationale} {
		*p, err = visibleText(ctx, q, s, *p)
		if err != nil {
			return nil, err
		}
	}
	for _, list := range [][]string{d.Alternatives, d.Consequences} {
		for i, text := range list {
			list[i], err = visibleText(ctx, q, s, text)
			if err != nil {
				return nil, err
			}
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT l.relation,l.from_id=?,c.id FROM links l
   JOIN claims c ON c.id=CASE WHEN l.from_id=? THEN l.to_id ELSE l.from_id END
   WHERE (l.from_id=? OR l.to_id=?) AND `+visibleClaimSQL+`
   AND (l.relation!='derived_from' OR l.from_id=?)
   AND (?='' OR CASE WHEN c.project_id=? THEN EXISTS
       (SELECT 1 FROM claim_changes j WHERE j.claim_id=c.id AND j.recorded_at<=?) ELSE c.created_at<=? END)
   ORDER BY l.relation,c.id LIMIT 101`, id, id, id, id, s.ProjectID, s.ProjectID, id, known, s.ProjectID, known, known)
	if err != nil {
		return nil, err
	}
	n := 0
	for rows.Next() {
		var relation, other string
		var outgoing bool
		if err := rows.Scan(&relation, &outgoing, &other); err != nil {
			rows.Close()
			return nil, err
		}
		n++
		if n > 100 {
			d.LinksTruncated = true
			break
		}
		switch {
		case relation == "contradicts":
			d.Conflicts = append(d.Conflicts, other)
		case relation == "derived_from":
			d.Premises = append(d.Premises, other)
		case outgoing:
			d.Predecessors = append(d.Predecessors, other)
		default:
			d.Replacements = append(d.Replacements, other)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	refs, err := loadRefs(ctx, q, id)
	if err != nil {
		return nil, err
	}
	for _, ref := range refs {
		if ref.Kind != "attempt" || ref.State == "lost" {
			continue
		}
		problem, attempt, _ := strings.Cut(ref.Ref, "/")
		a := contract.AttemptLink{Ref: ref.Ref}
		err := q.QueryRowContext(ctx, `SELECT prediction,outcome,evidence,evidence_sha256,evidence_worktree,observed_at
    FROM sim_attempts WHERE project_id=? AND problem=? AND attempt=? AND observed_at!=''`, s.ProjectID, problem, attempt).
			Scan(&a.Prediction, &a.Outcome, &a.Evidence, &a.Digest, &a.Worktree, &a.ObservedAt)
		if errors.Is(err, sql.ErrNoRows) {
			d.LinksTruncated = true
			continue
		}
		if err != nil {
			return nil, err
		}
		if err := visibleFields(ctx, q, s, &a.Ref, &a.Evidence, &a.Prediction, &a.Outcome); err != nil {
			return nil, err
		}
		for _, part := range []*string{&a.Prediction, &a.Outcome} {
			v, cut := contract.Truncate(*part, contract.PreviewBytes)
			*part = v
			a.Truncated = a.Truncated || cut
		}
		d.Attempts = append(d.Attempts, a)
	}
	return d, nil
}
