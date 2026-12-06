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
	erasureNote              = "Rows, FTS entries and WAL frames are removed and freed pages zeroed (secure_delete). Copy-on-write filesystems, SSD remapping, filesystem snapshots and existing backups may still hold the data; physical erasure is not guaranteed. Tombstones stop replays from re-importing deleted sessions."
	erasureCheckpointPending = "Rows and FTS entries were deleted and freed database pages zeroed (secure_delete), but the WAL checkpoint did not complete; deleted content may remain in the WAL until it succeeds. Copy-on-write filesystems, SSD remapping, filesystem snapshots and existing backups may still hold the data; physical erasure is not guaranteed. Tombstones stop replays from re-importing deleted sessions."
)

type selection struct {
	claims, sessions []string
	tombstones       []string
	tasks            []string
	project          string
	// owner is the project whose records change.
	owner string
}

// token binds a retention confirmation to the selection and the current
// policy and owner-project generations.
func (c *Core) retentionToken(ctx context.Context, q querier, req contract.AdminRequest, owner string, dependants []string) (string, error) {
	gen, err := store.Generation(ctx, q)
	if err != nil {
		return "", err
	}
	return c.sign("retention", req.Selector, req.Target, itoa(int(gen)), itoa(int(store.ProjectGeneration(ctx, q, owner))), mustJSON(dependants))[:32], nil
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
		_ = q.QueryRowContext(ctx, `SELECT project_id FROM sessions WHERE id = ?`, target).Scan(&owner)
		sel.owner = owner.String
	case "project":
		if sel.project, err = c.projectByRef(ctx, q, target); err != nil {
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
	for _, id := range sel.sessions {
		var harness, native string
		if err := q.QueryRowContext(ctx, `SELECT harness, native_id FROM sessions WHERE id = ?`, id).Scan(&harness, &native); err != nil {
			return sel, err
		}
		sel.tombstones = append(sel.tombstones, "session:"+harness+":"+native)
	}
	return sel, nil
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
	var dependants []string
	if sel.project != "" {
		var n int
		if err := q.QueryRowContext(ctx, `SELECT count(*) FROM sim_attempts WHERE project_id = ?`, sel.project).Scan(&n); err != nil {
			return nil, nil, err
		}
		counts["sim_attempts"] = n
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
		rows.Close()
	}
	if len(sel.claims) > 0 {
		args := anys(sel.claims)
		rows, err := q.QueryContext(ctx, `SELECT DISTINCT claim_id FROM refs WHERE kind = 'claim' AND ref IN (`+inList(len(args))+`)
			AND claim_id NOT IN (`+inList(len(args))+`)`, append(args, args...)...)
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
	token, err := c.retentionToken(ctx, db, req, sel.owner, deps)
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

// RetentionApply deletes the selection, writes tombstones, marks dependent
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
		token, err := c.retentionToken(ctx, tx, req, sel.owner, deps)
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
			if !c.cfg.PruneMissingProjects || !c.missingRoots(project.Roots) {
				return contract.Errf(contract.CodeConflict, "project roots changed before cleanup; nothing deleted")
			}
		}
		out.Counts, out.Dependants = counts, nonNil(deps)
		for _, key := range sel.tombstones {
			if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO tombstones (key, reason, created_at) VALUES (?, ?, ?)`,
				key, "explicit "+req.Selector+" deletion", c.now()); err != nil {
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
		for _, id := range sel.claims {
			if _, err := loseSupport(ctx, tx, "claim", id, deletedClaimSupport); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE claims SET superseded_by = NULL WHERE superseded_by = ?`, id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `DELETE FROM claims WHERE id = ?`, id); err != nil {
				return err
			}
		}
		for _, id := range sel.tasks {
			if _, err := tx.ExecContext(ctx, `DELETE FROM tasks WHERE id = ?`, id); err != nil {
				return err
			}
		}
		var remaining []string
		deleted := map[string]bool{}
		for _, id := range sel.claims {
			deleted[id] = true
		}
		for _, d := range deps {
			if !deleted[d] {
				remaining = append(remaining, d)
			}
		}
		if _, err := c.recompute(ctx, tx, remaining); err != nil {
			return err
		}
		if forgetMissing {
			if _, err := tx.ExecContext(ctx, `DELETE FROM projects WHERE id = ?`, sel.project); err != nil {
				return err
			}
			return store.BumpGeneration(ctx, tx)
		}
		if sel.owner != "" {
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
