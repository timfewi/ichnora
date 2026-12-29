package core

import (
	"context"
	"database/sql"
	"errors"
	"slices"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

type sequence struct{ number, position int64 }

// A journal belongs to exactly one writer transaction. The first entry in
// each affected project allocates a local sequence and invalidates reads.
type journal struct {
	ctx            context.Context
	tx             *sql.Tx
	at             string
	sequences      map[string]*sequence
	created        map[string]bool
	explicit       map[string]bool
	opponents      []string
	localConflicts []string
	regranted      []string
}

func newJournal(ctx context.Context, tx *sql.Tx, at string) *journal {
	return &journal{ctx: ctx, tx: tx, at: at, sequences: map[string]*sequence{}, created: map[string]bool{}, explicit: map[string]bool{}}
}

func (j *journal) next(project string) (*sequence, error) {
	seq := j.sequences[project]
	if seq == nil {
		seq = &sequence{}
		if err := j.tx.QueryRowContext(j.ctx, `UPDATE projects SET change_seq=change_seq+1 WHERE id=? RETURNING change_seq`, project).Scan(&seq.number); err != nil {
			return nil, err
		}
		if err := store.BumpProject(j.ctx, j.tx, project); err != nil {
			return nil, err
		}
		j.sequences[project] = seq
	}
	seq.position++
	return seq, nil
}

func (j *journal) task(project string, t contract.Task, action string) error {
	seq, err := j.next(project)
	if err != nil {
		return err
	}
	_, err = j.tx.ExecContext(j.ctx, `INSERT INTO task_changes(project_id,task_id,revision,seq,position,recorded_at,action)
  VALUES(?,?,?,?,?,?,?)`, project, t.ID, t.Revision, seq.number, seq.position, j.at, action)
	return err
}

// record runs after the state change, before commit. Capture finalizes the
// initial support assessment in revision one, in the same transaction.
func (j *journal) record(id, action, prior, reason, related string) error {
	var project, status string
	var revision int64
	stmt := `UPDATE claims SET revision=revision+1 WHERE id=? RETURNING project_id,revision,status`
	if action == "created" {
		stmt = `SELECT project_id,revision,status FROM claims WHERE id=?`
		j.created[id] = true
	}
	if err := j.tx.QueryRowContext(j.ctx, stmt, id).Scan(&project, &revision, &status); err != nil {
		return err
	}
	if prior == "" && action != "created" {
		prior = status
	}
	seq, err := j.next(project)
	if err != nil {
		return err
	}
	_, err = j.tx.ExecContext(j.ctx, `INSERT INTO claim_changes
  (project_id,claim_id,revision,seq,position,recorded_at,action,previous_status,status,reason,related_id,incomplete)
  VALUES(?,?,?,?,?,?,?,?,?,?,nullif(?,''),?)`, project, id, revision, seq.number, seq.position, j.at, action, prior, status, reason, related, action == "history_pruned")
	j.explicit[id] = true
	return err
}

func (j *journal) setStatus(id, status, reason, replacement string) error {
	var prior string
	if err := j.tx.QueryRowContext(j.ctx, "SELECT status FROM claims WHERE id=?", id).Scan(&prior); err != nil {
		return err
	}
	if _, err := j.tx.ExecContext(j.ctx, `UPDATE claims SET status=?,status_reason=?,superseded_by=coalesce(nullif(?,''),superseded_by) WHERE id=?`, status, reason, replacement, id); err != nil {
		return err
	}
	if err := j.record(id, status, prior, reason, replacement); err != nil {
		return err
	}
	return j.conflictChange(id, prior, status)
}

// A task may reference only one side of a conflict. Record the change
// against the other decision in the same project so that its change feed
// and derivatives also reflect the resolution. A recipient cannot mutate
// the owner's history by recording or retracting a local contradiction.
func (j *journal) conflictChange(id, from, to string) error {
	eligible := func(status string) bool { return active(status) || status == "disputed" }
	if eligible(from) == eligible(to) {
		return nil
	}
	action := "conflict_resolved"
	if eligible(to) {
		action = "contradicted"
	}
	ids, err := j.ids(`SELECT c.id FROM links l JOIN claims changed ON changed.id=?
      JOIN claims c ON c.id=CASE WHEN l.from_id=changed.id THEN l.to_id ELSE l.from_id END
      WHERE (l.from_id=changed.id OR l.to_id=changed.id) AND l.relation='contradicts'
      AND changed.project_id=c.project_id AND c.status IN ('observed','inferred','disputed') ORDER BY c.id`, id)
	if err != nil {
		return err
	}
	for _, other := range ids {
		if err := j.record(other, action, "", "", id); err != nil {
			return err
		}
	}
	j.opponents = append(j.opponents, ids...)
	j.localConflicts = append(j.localConflicts, id)
	return nil
}

func (j *journal) ids(query string, args ...any) ([]string, error) {
	rows, err := j.tx.QueryContext(j.ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out = append(out, id)
	}
	return out, rows.Err()
}

// Resolve sources before dependants, including converging derivations.
// No fixed number of passes can guarantee this for an arbitrary fan-in.
func (j *journal) dependencyOrder(start []string, edges string) ([]string, error) {
	var order []string
	visiting, done := map[string]bool{}, map[string]bool{}
	var visit func(string) error
	visit = func(id string) error {
		if visiting[id] {
			return contract.InvalidStoredData()
		}
		if done[id] {
			return nil
		}
		visiting[id] = true
		children, err := j.ids(`SELECT r.claim_id FROM refs r JOIN claims source ON source.id=r.ref JOIN claims child ON child.id=r.claim_id
            WHERE r.role='support' AND r.kind='claim' AND r.ref=? AND `+edges+` ORDER BY r.claim_id`, id)
		if err != nil {
			return err
		}
		for _, child := range children {
			if err := visit(child); err != nil {
				return err
			}
		}
		visiting[id] = false
		done[id] = true
		order = append(order, id)
		return nil
	}
	for _, id := range start {
		if err := visit(id); err != nil {
			return nil, err
		}
	}
	slices.Reverse(order)
	return order, nil
}

// recompute propagates changes to recorded support, even when a decision's
// own root keeps its status active or an independent second source remains.
func (j *journal) recompute(start []string, cause string) ([]string, error) {
	start = append(start, j.opponents...)
	informed := map[string]bool{}
	inform := func(ids []string) error {
		visible, err := j.dependencyOrder(ids, visiblePremiseSQL)
		for _, id := range visible {
			informed[id] = true
		}
		return err
	}
	if err := inform(start); err != nil {
		return nil, err
	}
	// A project can also see a claim through another one that lost sight of
	// its premise. Such claims record a change only if their support differs.
	order, err := j.dependencyOrder(append(start, j.regranted...), "TRUE")
	j.opponents, j.regranted = nil, nil
	if err != nil {
		return nil, err
	}
	var changed []string
	for _, id := range order {
		var project, asserted, status, lineage string
		err := j.tx.QueryRowContext(j.ctx, `SELECT project_id,asserted,status,lineage FROM claims WHERE id=?`, id).Scan(&project, &asserted, &status, &lineage)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		roots, err := claimSupportRoots(j.ctx, j.tx, project, id, 0, map[string][]string{})
		if err != nil {
			return nil, err
		}
		next := status
		if !sticky[status] {
			next = asserted
			if len(roots) == 0 {
				next = "unsupported"
			}
		}
		newLineage := lineageOf(id, roots)
		differs := status != next || newLineage != lineage
		if differs {
			reason := ""
			if next == "unsupported" {
				reason = "no remaining independent support"
			}
			if _, err := j.tx.ExecContext(j.ctx, `UPDATE claims SET status=?,lineage=?,status_reason=CASE WHEN ? THEN status_reason ELSE ? END WHERE id=?`, next, newLineage, sticky[next], reason, id); err != nil {
				return nil, err
			}
		}
		if differs && !informed[id] {
			if err := inform([]string{id}); err != nil {
				return nil, err
			}
		}
		switch {
		case j.created[id]:
			// Conflict annotations can already follow creation in this batch.
			// All of them describe the same initial support assessment.
			if _, err := j.tx.ExecContext(j.ctx, `UPDATE claim_changes SET status=?,
				previous_status=CASE WHEN revision=1 THEN '' ELSE ? END WHERE claim_id=?`, next, next, id); err != nil {
				return nil, err
			}
		case !informed[id]:
		case !j.explicit[id] || status != next:
			action := cause
			switch {
			case status != next && next == "unsupported":
				action = "support_lost"
			case status != next && active(next):
				action = "support_restored"
			case action == "":
				action = "premise_changed"
			}
			if err := j.record(id, action, status, "", ""); err != nil {
				return nil, err
			}
			changed = append(changed, id)
			if err := j.conflictChange(id, status, next); err != nil {
				return nil, err
			}
		}
		state, lost := "ok", ""
		if !active(next) {
			state, lost = "lost", "source claim is "+next
		}
		if _, err := j.tx.ExecContext(j.ctx, `UPDATE refs SET state=?,lost_reason=? WHERE kind='claim' AND role='support' AND ref=?`, state, lost, id); err != nil {
			return nil, err
		}
	}
	// Losing or recovering a source can change which opponents are
	// active. Conflict links affect applicability, not recorded support.
	// Notify the other side's derivatives once, without following
	// contradiction cycles as though they were support dependencies.
	dependants, err := j.dependencyOrder(j.opponents, visiblePremiseSQL)
	j.opponents = nil
	if err != nil {
		return nil, err
	}
	if len(j.localConflicts) > 0 {
		// A local contradiction of a shared premise changes applicability
		// only in the recipient. Never traverse back into the owner journal.
		local, err := j.ids(`WITH RECURSIVE affected(id,project) AS (
			SELECT source.id,child.project_id FROM links l
			JOIN claims child ON child.id=l.from_id JOIN claims source ON source.id=l.to_id
			WHERE l.from_id IN (SELECT value FROM json_each(?)) AND l.relation='contradicts'
			AND source.project_id!=child.project_id AND `+visiblePremiseSQL+`
			UNION SELECT c.id,a.project FROM affected a JOIN refs r ON r.ref=a.id
			JOIN claims c ON c.id=r.claim_id AND c.project_id=a.project
			WHERE r.kind='claim' AND r.role='support')
			SELECT a.id FROM affected a JOIN claims c ON c.id=a.id AND c.project_id=a.project
			ORDER BY a.id`, mustJSON(j.localConflicts))
		if err != nil {
			return nil, err
		}
		j.localConflicts = nil
		dependants = append(dependants, local...)
	}
	for _, id := range dependants {
		if j.explicit[id] {
			continue
		}
		if err := j.record(id, "premise_changed", "", "", ""); err != nil {
			return nil, err
		}
		changed = append(changed, id)
	}
	return changed, nil
}

// visibilityChange runs an owner operation that adds or removes grants. Only
// derivatives in recipient projects learn about it. The shared statements
// remain unchanged, and overlapping grants cause no event.
func (j *journal) visibilityChange(change func() error) error {
	before, err := j.grants()
	if err != nil {
		return err
	}
	if err := change(); err != nil {
		return err
	}
	after, err := j.grants()
	if err != nil {
		return err
	}
	lost, err := j.derivatives(before, after)
	if err != nil {
		return err
	}
	removed := len(j.regranted)
	gained, err := j.derivatives(after, before)
	if err != nil {
		return err
	}
	slices.Sort(j.regranted)
	cause := "premise_changed"
	switch {
	case len(j.regranted) == 0:
		return nil
	case removed == len(j.regranted):
		cause = "support_lost"
	case removed == 0:
		cause = "support_restored"
	}
	// One pass, so a claim never records a state between the two.
	_, err = j.recompute(append(lost, gained...), cause)
	return err
}

type grant struct{ claim, project string }

func (j *journal) grants() (map[grant]bool, error) {
	rows, err := j.tx.QueryContext(j.ctx, `SELECT DISTINCT claim_id,project_id FROM grants`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	all := map[grant]bool{}
	for rows.Next() {
		var g grant
		if err := rows.Scan(&g.claim, &g.project); err != nil {
			return nil, err
		}
		all[g] = true
	}
	return all, rows.Err()
}

// derivatives lists the claims that rest directly on a grant found only in the
// first set. It also notes the granted claims for the next recompute.
func (j *journal) derivatives(in, notIn map[grant]bool) ([]string, error) {
	var found []string
	for g := range in {
		if notIn[g] {
			continue
		}
		j.regranted = append(j.regranted, g.claim)
		ids, err := j.ids(`SELECT r.claim_id FROM refs r JOIN claims c ON c.id=r.claim_id
			WHERE r.role='support' AND r.kind='claim' AND r.ref=? AND c.project_id=?`, g.claim, g.project)
		if err != nil {
			return nil, err
		}
		found = append(found, ids...)
	}
	slices.Sort(found)
	return slices.Compact(found), nil
}
