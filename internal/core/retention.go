package core

import (
	"context"
	"database/sql"
	"sort"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

// RetentionResult previews or reports an explicit deletion.
type RetentionResult struct {
	Selector   string         `json:"selector"`
	Target     string         `json:"target"`
	Counts     map[string]int `json:"counts"`
	Selected   []string       `json:"selected_claims,omitempty"`
	Dependants []string       `json:"dependent_claims_losing_support"`
	Confirm    string         `json:"confirm,omitempty"`
	Applied    bool           `json:"applied"`
	Erasure    string         `json:"erasure"`
}

const (
	erasureNote              = "Rows, FTS entries and WAL frames are removed and freed pages zeroed (secure_delete). Copy-on-write filesystems, SSD remapping, filesystem snapshots and existing backups may still hold the data; physical erasure is not guaranteed."
	erasureCheckpointPending = "Rows and FTS entries were deleted and freed database pages zeroed (secure_delete), but the WAL checkpoint did not complete; deleted content may remain in the WAL until it succeeds. Copy-on-write filesystems, SSD remapping, filesystem snapshots and existing backups may still hold the data; physical erasure is not guaranteed."
)

type selection struct {
	claims, sessions []string
	tasks            []string
	executions       []string
	receipts         []string
	related          []string
	project          string
	// owner is the project whose records change.
	owner string
}

// token binds a retention confirmation to the selection and the current
// policy and owner-project generations.
func (c *Core) retentionToken(ctx context.Context, q querier, req contract.AdminRequest, sel selection, counts map[string]int, dependants []string) (string, error) {
	gen, err := store.Generation(ctx, q)
	if err != nil {
		return "", err
	}
	epoch, err := store.RestoreEpoch(ctx, q)
	if err != nil {
		return "", err
	}
	// Also bind projects whose surviving statements will change.
	impacted := append(append([]string{}, sel.related...), dependants...)
	generations := map[string]int64{sel.owner: 0}
	if len(impacted) > 0 {
		rows, err := q.QueryContext(ctx, `SELECT DISTINCT project_id FROM claims WHERE id IN (SELECT value FROM json_each(?))`, mustJSON(impacted))
		if err != nil {
			return "", err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return "", err
			}
			generations[id] = 0
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return "", err
		}
		rows.Close()
	}
	for id := range generations {
		generations[id], err = store.ProjectGeneration(ctx, q, id)
		if err != nil {
			return "", err
		}
	}
	return c.sign("retention", epoch, req.Selector, req.Target, itoa(int(gen)), mustJSON(generations), mustJSON(counts), mustJSON(sel.executions), mustJSON(sel.receipts), mustJSON(sel.related), mustJSON(dependants))[:32], nil
}

func (c *Core) selectFor(ctx context.Context, q querier, selector, target string) (selection, error) {
	var sel selection
	collect := func(query string, args ...any) ([]string, error) {
		rows, err := q.QueryContext(ctx, query, args...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var v string
			if err := rows.Scan(&v); err != nil {
				return nil, err
			}
			out = append(out, v)
		}
		return out, rows.Err()
	}
	var err error
	switch selector {
	case "claim", "claim-tree":
		var id string
		if err := q.QueryRowContext(ctx, `SELECT id, project_id FROM claims WHERE id = ?`, target).Scan(&id, &sel.owner); err != nil {
			return sel, contract.Errf(contract.CodeNotFound, "unknown claim")
		}
		sel.claims = []string{id}
		if selector == "claim-tree" {
			const limit = 1000
			sel.claims, err = collect(`WITH RECURSIVE tree(id) AS (SELECT ? UNION
				SELECT r.claim_id FROM tree JOIN refs r ON r.ref = tree.id AND r.kind = 'claim' AND r.role = 'support'
				JOIN claims c ON c.id = r.claim_id WHERE c.project_id = ? LIMIT ?)
				SELECT id FROM tree ORDER BY id`, id, sel.owner, limit+1)
			if err != nil {
				return sel, err
			}
			if len(sel.claims) > limit {
				return sel, contract.Errf(contract.CodeInvalid, "claim tree exceeds 1000 claims; preview a smaller branch")
			}
		}
	case "session":
		// The session and its child sessions.
		if sel.sessions, err = collect(`WITH RECURSIVE tree(id) AS (SELECT id FROM sessions WHERE id = ?
			UNION SELECT s.id FROM sessions s JOIN tree ON s.parent_id = tree.id) SELECT id FROM tree`, target); err != nil {
			return sel, err
		}
		if len(sel.sessions) == 0 {
			return sel, contract.Errf(contract.CodeNotFound, "unknown session")
		}
		var owner sql.NullString
		if err := q.QueryRowContext(ctx, `SELECT project_id FROM sessions WHERE id = ?`, target).Scan(&owner); err != nil {
			return sel, err
		}
		sel.owner = owner.String
	case "project":
		if sel.project, err = c.projectByRef(ctx, q, target); err != nil {
			return sel, err
		}
		sel.executions, err = collect(`SELECT worktree_id || ':' || json_extract(body,'$.Seq')
 FROM execution_state JOIN roots USING(worktree_id) WHERE project_id=? ORDER BY worktree_id`, sel.project)
		if err != nil {
			return sel, err
		}
		sel.owner = sel.project
		if sel.sessions, err = collect(`SELECT id FROM sessions WHERE project_id = ?`, sel.project); err != nil {
			return sel, err
		}
		if sel.claims, err = collect(`SELECT id FROM claims WHERE project_id = ?`, sel.project); err != nil {
			return sel, err
		}
		if sel.tasks, err = collect(`SELECT id FROM tasks WHERE project_id = ?`, sel.project); err != nil {
			return sel, err
		}
	default:
		return sel, contract.Errf(contract.CodeInvalid, "selector must be claim, claim-tree, session or project")
	}
	if len(sel.claims) > 0 {
		sel.related, err = collect(`WITH removed(id) AS (SELECT value FROM json_each(?)),
          linked(id,source_id) AS (
           SELECT from_id,to_id FROM links WHERE to_id IN removed
           UNION SELECT to_id,from_id FROM links WHERE from_id IN removed
           UNION SELECT id,superseded_by FROM claims WHERE superseded_by IN removed
           UNION SELECT claim_id,related_id FROM claim_changes WHERE related_id IN removed)
          SELECT DISTINCT child.id FROM linked l JOIN claims source ON source.id=l.source_id
             JOIN claims child ON child.id=l.id WHERE child.id NOT IN removed AND `+visiblePremiseSQL+` ORDER BY child.id`, mustJSON(sel.claims))
		if err != nil {
			return sel, err
		}
	}
	// Keep a receipt only while every subject survives. An owner deletion
	// may also affect a retry in a recipient project.
	where := []string{"wr.project_id=nullif(?, '')"}
	args := []any{sel.project}
	if len(sel.claims) > 0 {
		where = append(where, "(rs.kind='claim' AND rs.subject_id IN ("+inList(len(sel.claims))+"))")
		args = append(args, anys(sel.claims)...)
	}
	for _, kind := range []string{"event", "turn"} {
		if len(sel.sessions) == 0 {
			break
		}
		where = append(where, "(rs.kind='"+kind+"' AND rs.subject_id IN (SELECT id FROM "+kind+"s WHERE session_id IN ("+inList(len(sel.sessions))+")))")
		args = append(args, anys(sel.sessions)...)
	}
	sel.receipts, err = collect("SELECT DISTINCT wr.id FROM write_receipts wr JOIN receipt_subjects rs ON wr.id=rs.receipt_id WHERE "+strings.Join(where, " OR ")+" ORDER BY wr.id", args...)
	return sel, err
}

func inList(n int) string { return strings.TrimSuffix(strings.Repeat("?,", n), ",") }

func anys(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}

func (c *Core) countSelection(ctx context.Context, q querier, sel selection) (map[string]int, []string, error) {
	counts := map[string]int{"claims": len(sel.claims), "sessions": len(sel.sessions), "tasks": len(sel.tasks)}
	if len(sel.receipts) > 0 {
		counts["write_receipts"] = len(sel.receipts)
	}
	if len(sel.claims) > 0 {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM claim_changes WHERE claim_id IN (SELECT value FROM json_each(?))`, mustJSON(sel.claims)).Scan(&n); err != nil {
			return nil, nil, err
		}
		counts["claim_changes"] = n
		if len(sel.related) > 0 {
			counts["related_claims"] = len(sel.related)
		}
	}
	if len(sel.tasks) > 0 {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM task_changes WHERE project_id=?`, sel.project).Scan(&n); err != nil {
			return nil, nil, err
		}
		counts["task_changes"] = n
	}
	var dependants []string
	if sel.project != "" {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sim_attempts WHERE project_id = ?`, sel.project).Scan(&n); err != nil {
			return nil, nil, err
		}
		counts["sim_attempts"] = n
		if len(sel.executions) > 0 {
			var jobs, watches int
			err := q.QueryRowContext(ctx, `SELECT sum(json_array_length(body,'$.Runs')),sum(json_array_length(body,'$.Watches'))
 FROM execution_state JOIN roots USING(worktree_id) WHERE project_id=?`, sel.project).Scan(&jobs, &watches)
			if err != nil {
				return nil, nil, err
			}
			counts["executions"], counts["watches"] = jobs, watches
		}
	}
	if len(sel.sessions) > 0 {
		args := anys(sel.sessions)
		for name, query := range map[string]string{
			"events": `SELECT count(*) FROM events WHERE session_id IN (` + inList(len(args)) + `)`,
			"turns":  `SELECT count(*) FROM turns WHERE session_id IN (` + inList(len(args)) + `)`,
		} {
			var n int
			if err := q.QueryRowContext(ctx, query, args...).Scan(&n); err != nil {
				return nil, nil, err
			}
			counts[name] = n
		}
		rows, err := q.QueryContext(ctx, `SELECT DISTINCT r.claim_id FROM refs r WHERE (r.kind = 'event' AND r.ref IN
			(SELECT id FROM events WHERE session_id IN (`+inList(len(args))+`))) OR (r.kind = 'turn' AND r.ref IN
			(SELECT id FROM turns WHERE session_id IN (`+inList(len(args))+`)))`, append(args, args...)...)
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, nil, err
			}
			dependants = append(dependants, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rows.Close()
	}
	if len(sel.claims) > 0 {
		rows, err := q.QueryContext(ctx, `WITH removed(id) AS (SELECT value FROM json_each(?))
            SELECT DISTINCT child.id FROM refs r JOIN claims source ON source.id=r.ref JOIN claims child ON child.id=r.claim_id
            WHERE r.kind='claim' AND r.ref IN removed AND child.id NOT IN removed AND `+visiblePremiseSQL, mustJSON(sel.claims))
		if err != nil {
			return nil, nil, err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, nil, err
			}
			dependants = append(dependants, id)
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, nil, err
		}
		rows.Close()
	}
	sort.Strings(dependants)
	return counts, dependants, nil
}

// RetentionPreview is the dry run; its confirmation token is bound to the
// current generation, so any change requires a new preview.
func (c *Core) RetentionPreview(ctx context.Context, caller Caller, req contract.AdminRequest) (RetentionResult, error) {
	if err := c.admin(caller); err != nil {
		return RetentionResult{}, err
	}
	db, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return RetentionResult{}, err
	}
	defer db.Rollback()
	sel, err := c.selectFor(ctx, db, req.Selector, req.Target)
	if err != nil {
		return RetentionResult{}, err
	}
	counts, deps, err := c.countSelection(ctx, db, sel)
	if err != nil {
		return RetentionResult{}, err
	}
	token, err := c.retentionToken(ctx, db, req, sel, counts, deps)
	if err != nil {
		return RetentionResult{}, err
	}
	var selected []string
	if req.Selector == "claim-tree" {
		selected = sel.claims
	}
	return RetentionResult{Selector: req.Selector, Target: req.Target, Selected: selected, Counts: counts, Dependants: nonNil(deps),
		Confirm: token, Erasure: erasureNote}, nil
}

// RetentionApply deletes the selection, marks dependent
// support as lost, recomputes statuses and truncates the WAL.
func (c *Core) RetentionApply(ctx context.Context, caller Caller, req contract.AdminRequest) (RetentionResult, error) {
	return c.retentionApply(ctx, caller, req, false)
}

func (c *Core) retentionApply(ctx context.Context, caller Caller, req contract.AdminRequest, forgetMissing bool) (RetentionResult, error) {
	if err := c.admin(caller); err != nil {
		return RetentionResult{}, err
	}
	out := RetentionResult{Selector: req.Selector, Target: req.Target, Erasure: erasureNote}
	err := c.write(ctx, func(tx *sql.Tx) error {
		sel, err := c.selectFor(ctx, tx, req.Selector, req.Target)
		if err != nil {
			return err
		}
		counts, deps, err := c.countSelection(ctx, tx, sel)
		if err != nil {
			return err
		}
		token, err := c.retentionToken(ctx, tx, req, sel, counts, deps)
		if err != nil {
			return err
		}
		if req.Confirm == "" || req.Confirm != token {
			return contract.Errf(contract.CodeConflict, "confirmation does not match the current state; preview again")
		}
		if forgetMissing {
			project, err := c.loadProject(ctx, tx, sel.project)
			if err != nil {
				return err
			}
			if !c.cfg.PruneMissingProjects || !project.Enrolled || !c.missingRoots(project.Roots) {
				return contract.Errf(contract.CodeConflict, "project roots changed before cleanup; nothing deleted")
			}
		}
		j := newJournal(ctx, tx, c.now())
		out.Counts, out.Dependants = counts, nonNil(deps)
		if len(sel.receipts) > 0 {
			if _, err := tx.ExecContext(ctx, "DELETE FROM write_receipts WHERE id IN ("+inList(len(sel.receipts))+")", anys(sel.receipts)...); err != nil {
				return err
			}
		}
		for _, sid := range sel.sessions {
			if _, err := tx.ExecContext(ctx, `UPDATE refs SET state = 'lost', lost_reason = 'source deleted'
				WHERE kind = 'event' AND ref IN (SELECT id FROM events WHERE session_id = ?)`, sid); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE refs SET state = 'lost', lost_reason = 'source deleted'
				WHERE kind = 'turn' AND ref IN (SELECT id FROM turns WHERE session_id = ?)`, sid); err != nil {
				return err
			}
			// Turns first so their FTS rows are removed by trigger.
			if _, err := tx.ExecContext(ctx, `DELETE FROM turns WHERE session_id = ?`, sid); err != nil {
				return err
			}
		}
		for _, sid := range sel.sessions {
			if _, err := tx.ExecContext(ctx, `DELETE FROM sessions WHERE id = ?`, sid); err != nil {
				return err
			}
		}
		if sel.project != "" {
			if _, err := tx.ExecContext(ctx, `DELETE FROM execution_state WHERE worktree_id IN (SELECT worktree_id FROM roots WHERE project_id=?)`, sel.project); err != nil {
				return err
			}
			// Mixed sessions of other projects may hold events attributed here.
			if _, err := tx.ExecContext(ctx, `DELETE FROM turns WHERE project_id = ?`, sel.project); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM events WHERE project_id = ?`, sel.project); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM sim_attempts WHERE project_id = ?`, sel.project); err != nil {
				return err
			}
		}
		if len(sel.claims) > 0 {
			deletedIDs := mustJSON(sel.claims)
			if _, err := tx.ExecContext(ctx, `UPDATE claim_changes SET related_id=NULL,reason='',incomplete=1
                WHERE related_id IN (SELECT value FROM json_each(?))`, deletedIDs); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE claims SET superseded_by=NULL,status_reason='replacement no longer retained'
                WHERE superseded_by IN (SELECT value FROM json_each(?))`, deletedIDs); err != nil {
				return err
			}
			// Remove identities on both sides of a revoked grant. Only a
			// project that could still see the source learns of its deletion.
			if _, err := tx.ExecContext(ctx, `UPDATE refs AS r SET state='lost',
               lost_reason=CASE WHEN EXISTS (SELECT 1 FROM claims source JOIN claims child ON child.id=r.claim_id
                   WHERE source.id=r.ref AND `+visiblePremiseSQL+`) THEN ? ELSE 'source unavailable' END,
               ref='removed-' || rowid,detail=json_object('kind','claim','ref','removed-' || rowid),root=''
               WHERE kind='claim' AND ref IN (SELECT value FROM json_each(?))`, deletedClaimSupport, deletedIDs); err != nil {
				return err
			}
		}
		for _, id := range sel.claims {
			if _, err := tx.ExecContext(ctx, `DELETE FROM claims WHERE id = ?`, id); err != nil {
				return err
			}
		}
		for _, id := range sel.tasks {
			if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id); err != nil {
				return err
			}
		}
		remaining := append([]string{}, sel.related...)
		deleted := map[string]bool{}
		for _, id := range sel.claims {
			deleted[id] = true
		}
		for _, d := range deps {
			if !deleted[d] {
				remaining = append(remaining, d)
			}
		}
		if _, err := j.recompute(remaining, "history_pruned"); err != nil {
			return err
		}
		// A task change feed cannot bridge an erasure, even if the
		// deleted rows were its only changes since the prior page.
		affected := map[string]bool{sel.owner: true}
		for project := range j.sequences {
			affected[project] = true
		}
		for project := range affected {
			if _, err := tx.ExecContext(ctx, "UPDATE projects SET history_epoch=history_epoch+1 WHERE id=?", project); err != nil {
				return err
			}
		}
		if forgetMissing {
			if _, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, sel.project); err != nil {
				return err
			}
			return store.BumpGeneration(ctx, tx)
		}
		if sel.owner != "" && j.sequences[sel.owner] == nil {
			return store.BumpProject(ctx, tx, sel.owner)
		}
		return nil
	})
	if err != nil {
		return out, err
	}
	out.Applied = true
	if err := c.store.Checkpoint(ctx); err != nil {
		c.log.Warn("wal checkpoint after deletion failed", "error_type", errorType(err))
		out.Erasure = erasureCheckpointPending
	}
	return out, nil
}
