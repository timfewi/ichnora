package core

import (
	"context"

	"github.com/timfewi/ichnora/internal/contract"
)

// Use the same two clocks for both sides of a conflict. An annotation
// that leaves status unchanged cannot bring a deferred replacement
// forward. A removed successor must never reactivate its predecessor.
// The outer claim c must belong to the calling project.
const historicalStatusSQL = `(SELECT j.status FROM claim_changes j
    LEFT JOIN claims successor ON successor.id=j.related_id AND successor.project_id=j.project_id
    WHERE j.claim_id=c.id AND j.recorded_at<=?
      AND (j.previous_status!=j.status OR j.action IN ('created','baseline','superseded','invalidated','disputed'))
      AND (j.action!='superseded' OR j.related_id IS NULL OR coalesce(successor.valid_from,j.recorded_at)<=?)
    ORDER BY j.seq DESC,j.position DESC LIMIT 1)`

// asOf evaluates retained declarations in transaction order. No file,
// tool or environment read is used as a historical observation.
func asOf(ctx context.Context, q querier, s Scope, r *contract.TimelineResult, entries []contract.TimelineEntry) error {
	var ids []string
	for _, e := range entries {
		if e.Action == "created" || e.Action == "baseline" {
			ids = append(ids, e.ID)
		}
	}
	rows, err := q.QueryContext(ctx, `SELECT c.id,c.title,coalesce(c.valid_from,''),coalesce(c.expires_at,''),
      coalesce(`+historicalStatusSQL+`,'') FROM claims c
      WHERE c.project_id=? AND c.id IN (SELECT value FROM json_each(?))`, r.KnownAt, r.ValidAt, s.ProjectID, mustJSON(ids))
	if err != nil {
		return err
	}
	type declaration struct{ title, start, end, status string }
	claims := make(map[string]declaration, len(ids))
	for rows.Next() {
		var id string
		var d declaration
		if err := rows.Scan(&id, &d.title, &d.start, &d.end, &d.status); err != nil {
			rows.Close()
			return err
		}
		if err := contract.StoredValidity(d.start, d.end, ""); err != nil {
			rows.Close()
			return err
		}
		claims[id] = d
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	for _, id := range ids {
		d := claims[id]
		if d.status == "" {
			r.HistoryComplete = false
			continue
		}
		if (!active(d.status) && d.status != "disputed") || d.start > r.ValidAt || d.end != "" && d.end <= r.ValidAt {
			continue
		}
		if len(r.Assertions) >= 8 {
			r.AssertionsOmitted++
			continue
		}
		title, err := visibleText(ctx, q, s, d.title)
		if err != nil {
			return err
		}
		a := contract.Assertion{ID: id, Title: title, Status: d.status, Validity: "declared"}
		if d.start == "" {
			a.Validity = "unknown"
		}
		// A currently shared opponent can signal a possible conflict.
		// Never infer its past status from the owner's private journal.
		var foreign bool
		err = q.QueryRowContext(ctx, `SELECT coalesce(max(c.project_id!=?),0),
    coalesce(max(CASE WHEN c.project_id=? THEN `+historicalStatusSQL+` IN ('observed','inferred','disputed') ELSE 1 END),0)
    FROM links l JOIN claims c ON c.id=CASE WHEN l.from_id=? THEN l.to_id ELSE l.from_id END
    WHERE (l.from_id=? OR l.to_id=?) AND l.relation='contradicts' AND `+visibleClaimSQL+`
    AND c.created_at<=? AND (c.valid_from IS NULL OR c.valid_from<=?) AND (c.expires_at IS NULL OR c.expires_at>?)`,
			s.ProjectID, s.ProjectID, r.KnownAt, r.ValidAt, id, id, id, s.ProjectID, s.ProjectID, r.KnownAt, r.ValidAt, r.ValidAt).Scan(&foreign, &a.Conflict)
		if err != nil {
			return err
		}
		if foreign {
			r.HistoryComplete = false
		}
		a.Conflict = a.Conflict || a.Status == "disputed"
		r.Assertions = append(r.Assertions, a)
	}
	return nil
}
