package core

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

// Explicit task transitions; everything else is a conflict.
var transitions = map[string]map[string]bool{
	"active":    {"blocked": true, "completed": true, "cancelled": true},
	"blocked":   {"active": true, "completed": true, "cancelled": true},
	"reopened":  {"active": true, "blocked": true, "completed": true, "cancelled": true},
	"completed": {"reopened": true},
	"cancelled": {"reopened": true},
}

func closed(state string) bool { return state == "completed" || state == "cancelled" }

type progressRef = contract.ProgressRef

const taskColumns = `id, title, state, revision, coalesce(worktree_id, ''), updated_at, progress_ref`

func scanTask(row interface{ Scan(...any) error }) (contract.Task, error) {
	var t contract.Task
	var ref string
	if err := row.Scan(&t.ID, &t.Title, &t.State, &t.Revision, &t.Worktree, &t.UpdatedAt, &ref); err != nil {
		return t, err
	}
	p, err := contract.StoredProgress(ref)
	t.ProgressRef = p.Path
	return t, err
}

func (c *Core) loadTask(ctx context.Context, q querier, s Scope, id string) (contract.Task, bool, error) {
	t, err := scanTask(q.QueryRowContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id = ? AND project_id = ?`, id, s.ProjectID))
	if errors.Is(err, sql.ErrNoRows) {
		return t, false, nil
	}
	if err == nil {
		t.Title, err = visibleText(ctx, q, s, t.Title)
	}
	return t, err == nil, err
}

func latestCheckpoint(ctx context.Context, q querier, task string) (*contract.Checkpoint, error) {
	var body string
	err := q.QueryRowContext(ctx, `SELECT body FROM checkpoints WHERE task_id = ? AND accepted = 1 ORDER BY revision DESC LIMIT 1`, task).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.InvalidStoredData()
	}
	if err != nil {
		return nil, err
	}
	cp, err := contract.StoredCheckpoint(body)
	return &cp, err
}

func validateCheckpoint(cp *contract.Checkpoint) error {
	lists := [][]string{cp.Constraints, cp.Completed, cp.Remaining, cp.Blockers}
	for _, l := range lists {
		if len(l) > 50 {
			return contract.Errf(contract.CodeInvalid, "checkpoint lists hold at most 50 entries")
		}
		for _, e := range l {
			if err := boundedText("checkpoint entry", e, 1024, true); err != nil {
				return err
			}
		}
	}
	if err := boundedText("objective", cp.Objective, 4096, false); err != nil {
		return err
	}
	if err := boundedText("next_action", cp.NextAction, 1024, false); err != nil {
		return err
	}
	if len(cp.Decisions) > 50 || len(cp.Verification) > 20 {
		return contract.Errf(contract.CodeInvalid, "too many decisions or verification entries")
	}
	for _, v := range cp.Verification {
		if err := boundedText("check", v.Check, 200, true); err != nil {
			return err
		}
		switch v.Outcome {
		case "passed", "failed", "skipped":
		default:
			return contract.Errf(contract.CodeInvalid, "verification outcome must be passed, failed or skipped")
		}
		if len(v.Inputs.Files) > 50 {
			return contract.Errf(contract.CodeInvalid, "verification inputs hold at most 50 files")
		}
	}
	return nil
}

// merge applies a partial checkpoint: present lists and non-empty strings replace.
func merge(prev, next *contract.Checkpoint) contract.Checkpoint {
	out := *prev
	if next.Objective != "" {
		out.Objective = next.Objective
	}
	if next.NextAction != "" {
		out.NextAction = next.NextAction
	}
	out.Constraints = replaceList(prev.Constraints, next.Constraints)
	out.Completed = replaceList(prev.Completed, next.Completed)
	out.Remaining = replaceList(prev.Remaining, next.Remaining)
	out.Blockers = replaceList(prev.Blockers, next.Blockers)
	out.Decisions = replaceList(prev.Decisions, next.Decisions)
	out.Verification = replaceList(prev.Verification, next.Verification)
	return out
}

// A patch distinguishes [] from absence. Keep the compact snapshot format.
func replaceList[T any](prev, next []T) []T {
	if next == nil {
		return prev
	}
	if len(next) == 0 {
		return nil
	}
	return next
}

// TaskOperation sends reads through the byte-budget dispatcher. A write
// acknowledgement always travels intact after its transaction commits.
func (c *Core) TaskOperation(ctx context.Context, caller Caller, req contract.TaskRequest) (*contract.TaskResult, int, error) {
	out, err := c.Task(ctx, caller, req)
	if err != nil {
		return nil, 0, err
	}
	if out.Page != nil {
		return &out, out.Budget.MaxBytes, nil
	}
	return &out, 0, nil
}

// Task creates, checkpoints, transitions or lists tasks.
func (c *Core) Task(ctx context.Context, caller Caller, req contract.TaskRequest) (contract.TaskResult, error) {
	var out contract.TaskResult
	if req.Action == "list" {
		if !caller.Has(contract.RoleReader) {
			return out, errForbidden
		}
		if req.RequestID != "" {
			return out, contract.Errf(contract.CodeInvalid, "request_id requires a write")
		}
		db, err := c.beginScopedRead(ctx, caller)
		if err != nil {
			return out, err
		}
		defer db.Rollback()
		s, err := c.scopeAt(ctx, db, caller)
		if err != nil {
			return out, err
		}
		return c.listTasks(ctx, db, s, req)
	}
	if !caller.Has(contract.RoleCapture) {
		return out, errForbidden
	}
	s, err := c.scope(ctx, caller)
	if err != nil {
		return out, err
	}
	switch req.Action {
	case "create", "checkpoint", "transition":
	default:
		return out, contract.Errf(contract.CodeInvalid, "action must be create, checkpoint, transition or list")
	}
	if req.Limit != 0 || req.Cursor != "" || req.MaxBytes != 0 {
		return out, contract.Errf(contract.CodeInvalid, "task writes do not support paging")
	}
	var progress progressRef
	plan := writePlan{op: "task", key: req.RequestID, request: req}
	plan.prepare = func() error {
		if req.Checkpoint != nil {
			if err := validateCheckpoint(req.Checkpoint); err != nil {
				return err
			}
		}
		if req.Action != "create" {
			return nil
		}
		if err := boundedText("title", req.Title, 200, true); err != nil {
			return err
		}
		if req.ProgressRef != "" {
			file, err := c.pol.OpenSource(s.Root, req.ProgressRef)
			if err != nil {
				return err
			}
			d, err := digestFile(file)
			if err != nil {
				return contract.Errf(contract.CodeInvalid, "progress file cannot be digested")
			}
			progress = progressRef{Path: req.ProgressRef, SHA256: d}
		}
		return nil
	}
	plan.replay = func(q querier, a acknowledgement) error {
		t, ok, err := c.loadTask(ctx, q, s, a.ID)
		if err != nil {
			return err
		}
		if !ok {
			return errRef
		}
		dateErr := contract.StoredTime(a.Updated)
		if a.Revision < 1 || a.Revision > t.Revision || transitions[a.State] == nil || dateErr != nil ||
			(req.Action == "transition") != (a.Checkpoint == "") ||
			req.Action == "transition" && a.State != req.To ||
			req.Action == "create" && (a.Revision != 1 || a.State != "active") ||
			req.Action != "create" && (a.ID != req.TaskID || a.Revision != req.ExpectedRevision+1) {
			return contract.InvalidStoredData()
		}
		t.Revision, t.State, t.UpdatedAt = a.Revision, a.State, a.Updated
		out.Task, out.CheckpointID, out.Replayed = &t, a.Checkpoint, true
		if req.Action == "checkpoint" {
			out.Accepted = new(true)
		}
		return nil
	}
	plan.apply = func(tx *sql.Tx, a *acknowledgement) error {
		origin := mustJSON(map[string]string{"role": "capture"})
		checkDecisions := func(cp contract.Checkpoint) error {
			for _, id := range cp.Decisions {
				if _, ok, err := inScopeClaim(ctx, tx, s, id); err != nil {
					return err
				} else if !ok {
					return errRef
				}
			}
			a.include("claim", cp.Decisions...)
			return nil
		}
		switch req.Action {
		case "create":
			id := newID("tsk_")
			if _, err := tx.ExecContext(ctx, `INSERT INTO tasks (id, project_id, worktree_id, title, state, revision, progress_ref, origin,
				created_at, updated_at) VALUES (?, ?, ?, ?, 'active', 1, ?, ?, ?, ?)`, id, s.ProjectID, s.Worktree, req.Title,
				mustJSON(progress), origin, a.at, a.at); err != nil {
				return err
			}
			cp := contract.Checkpoint{}
			if req.Checkpoint != nil {
				cp = merge(&cp, req.Checkpoint)
			}
			if err := checkDecisions(cp); err != nil {
				return err
			}
			out.CheckpointID = newID("ckp_")
			if _, err := tx.ExecContext(ctx, `INSERT INTO checkpoints (id, task_id, revision, accepted, body, origin, created_at)
				VALUES (?, ?, 1, 1, ?, ?, ?)`, out.CheckpointID, id, mustJSON(cp), origin, a.at); err != nil {
				return err
			}
			req.TaskID = id
		case "checkpoint":
			t, ok, err := c.loadTask(ctx, tx, s, req.TaskID)
			if err != nil {
				return err
			}
			if !ok {
				return errRef
			}
			if req.Checkpoint == nil {
				return contract.Errf(contract.CodeInvalid, "checkpoint fields are required")
			}
			if req.ExpectedRevision != t.Revision {
				return &contract.Error{Code: contract.CodeConflict, Message: "task revision changed; reload and merge before writing", CurrentRevision: t.Revision}
			}
			if closed(t.State) {
				return &contract.Error{Code: contract.CodeConflict, Message: "task is closed; reopen it explicitly before checkpointing", CurrentRevision: t.Revision}
			}
			prev, err := latestCheckpoint(ctx, tx, t.ID)
			if err != nil {
				return err
			}
			if req.Checkpoint.Decisions == nil {
				if err := filterDecisions(ctx, tx, s, prev); err != nil {
					return err
				}
				a.include("claim", prev.Decisions...)
			} else if err := checkDecisions(*req.Checkpoint); err != nil {
				return err
			}
			next := merge(prev, req.Checkpoint)
			accepted := true
			out.Accepted = &accepted
			out.CheckpointID = newID("ckp_")
			if _, err := tx.ExecContext(ctx, `INSERT INTO checkpoints (id, task_id, revision, accepted, body, origin, created_at)
				VALUES (?, ?, ?, 1, ?, ?, ?)`, out.CheckpointID, t.ID, t.Revision+1, mustJSON(next), origin, a.at); err != nil {
				return err
			}
			if err := bumpTask(ctx, tx, t.ID, t.Revision, t.State, a.at); err != nil {
				return err
			}
		case "transition":
			t, ok, err := c.loadTask(ctx, tx, s, req.TaskID)
			if err != nil {
				return err
			}
			if !ok {
				return errRef
			}
			if err := boundedText("reason", req.Reason, 500, true); err != nil {
				return err
			}
			if req.ExpectedRevision != t.Revision {
				return &contract.Error{Code: contract.CodeConflict, Message: "task revision changed; reload before transitioning", CurrentRevision: t.Revision}
			}
			if !transitions[t.State][req.To] {
				return &contract.Error{Code: contract.CodeConflict, Message: "transition not allowed from the current state", CurrentRevision: t.Revision}
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO transitions (task_id, revision, from_state, to_state, reason, origin, at)
				VALUES (?, ?, ?, ?, ?, ?, ?)`, t.ID, t.Revision+1, t.State, req.To, req.Reason, origin, a.at); err != nil {
				return err
			}
			if err := bumpTask(ctx, tx, t.ID, t.Revision, req.To, a.at); err != nil {
				return err
			}
		}
		t, ok, err := c.loadTask(ctx, tx, s, req.TaskID)
		if err != nil {
			return err
		}
		if !ok {
			return errRef
		}
		out.Task = &t
		a.ID, a.Revision, a.State, a.Updated, a.Checkpoint = t.ID, t.Revision, t.State, t.UpdatedAt, out.CheckpointID
		a.include("task", t.ID)
		a.include("checkpoint", out.CheckpointID)
		return a.journal.task(s.ProjectID, t, req.Action)
	}
	if err := c.coordinatedWrite(ctx, caller, s, plan); err != nil {
		return contract.TaskResult{}, err
	}
	out.Durable = true
	return out, nil
}

func bumpTask(ctx context.Context, tx *sql.Tx, id string, revision int64, state, now string) error {
	res, err := tx.ExecContext(ctx, `UPDATE tasks SET revision = revision + 1, state = ?, updated_at = ? WHERE id = ? AND revision = ?`,
		state, now, id, revision)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n != 1 {
		return &contract.Error{Code: contract.CodeConflict, Message: "task revision changed concurrently"}
	}
	return nil
}

func (c *Core) listTasks(ctx context.Context, db querier, s Scope, req contract.TaskRequest) (contract.TaskResult, error) {
	var out contract.TaskResult
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return out, err
	}
	if req.Limit == 0 {
		req.Limit = 50
	}
	page, limit, err := c.rankedPage(ctx, db, s, "task-list", nil, req.Cursor, req.Limit, budget)
	if err != nil {
		return out, err
	}
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE project_id=?", s.ProjectID).Scan(&page.Total); err != nil {
		return out, err
	}
	if page.Start > page.Total {
		return out, errCursor
	}
	rows, err := db.QueryContext(ctx, `SELECT `+taskColumns+` FROM tasks WHERE project_id = ? ORDER BY
        CASE state WHEN 'active' THEN 0 WHEN 'reopened' THEN 0 WHEN 'blocked' THEN 1 ELSE 2 END,updated_at DESC,id LIMIT ? OFFSET ?`, s.ProjectID, limit, page.Start)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	out = contract.TaskResult{Page: &page, Tasks: []contract.Task{}, Durable: true}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return contract.TaskResult{}, err
		}
		t.Title, err = visibleText(ctx, db, s, t.Title)
		if err != nil {
			return contract.TaskResult{}, err
		}
		out.Tasks = append(out.Tasks, t)
	}
	page.SetLength(len(out.Tasks))
	return out, rows.Err()
}

// Resume builds the working context of one explicitly selected task afresh
// from its accepted checkpoint and currently applicable evidence. It never
// concatenates earlier summaries and never picks a task on its own.
func (c *Core) Resume(ctx context.Context, caller Caller, req contract.ResumeRequest) (*contract.ResumeResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	s, err := c.scope(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	jobs, err := c.taskJobs(ctx, caller, s, req.TaskID)
	if err != nil {
		return nil, 0, err
	}
	res, err := c.buildResume(ctx, s, req.TaskID, budget, jobs)
	if err != nil {
		return nil, 0, err
	}
	return res, budget, nil
}

func (c *Core) buildResume(ctx context.Context, s Scope, taskID string, budget int, jobs []contract.Line) (*contract.ResumeResult, error) {
	db, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer db.Rollback()
	current, ok, err := c.resolvePath(ctx, db, s.Root)
	if err != nil {
		return nil, err
	}
	if !ok || current.ProjectID != s.ProjectID || current.Worktree != s.Worktree {
		return nil, errNoScope
	}
	t, ok, err := c.loadTask(ctx, db, s, taskID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, contract.Errf(contract.CodeNotFound, "no such task in the caller's scope")
	}
	cp, err := latestCheckpoint(ctx, db, t.ID)
	if err != nil {
		return nil, err
	}
	if err := projectCheckpoint(ctx, db, s, cp); err != nil {
		return nil, err
	}
	ev, err := c.evaluator(ctx, db)
	if err != nil {
		return nil, err
	}
	res := &contract.ResumeResult{Scope: s.info(), Task: t, NextAction: cp.NextAction, Lines: []contract.Line{},
		Totals: map[string]int{}, Complete: true, Notice: Notice, Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}}
	res.Authority = "No project progress file is referenced; this checkpoint is the task record."
	if t.ProgressRef != "" {
		var ref string
		if err := db.QueryRowContext(ctx, `SELECT progress_ref FROM tasks WHERE id = ?`, t.ID).Scan(&ref); err != nil {
			return nil, err
		}
		p, err := contract.StoredProgress(ref)
		if err != nil {
			return nil, err
		}
		f := ev.file(ev.roots[t.Worktree], p.Path)
		state := "unchanged since the task referenced it"
		switch {
		case f.reason != "":
			state = "unavailable"
		case f.digest != p.SHA256:
			state = "changed since the task referenced it; read it before acting"
		}
		res.Authority = "Project progress file " + p.Path + " is authoritative (" + state + "); Ichnora references it."
	}
	if closed(t.State) {
		res.NextAction = ""
		res.Totals["state"]++
		res.Lines = append(res.Lines, contract.Line{Section: "state", Text: "Task is " + t.State + "; it is not active work. Reopen it explicitly to continue."})
	}
	add := func(section, text, ref, state string, reasons []string) {
		res.Lines = append(res.Lines, contract.Line{Section: section, Text: text, Ref: ref, State: state, Reasons: reasons})
		res.Totals[section]++
	}
	// Decisions: claims linked to the task plus those named by the checkpoint.
	ids := map[string]bool{}
	for _, d := range cp.Decisions {
		ids[d] = true
	}
	// Traverse every linked claim in bounded database batches. The same explicit
	// examination limit as search prevents unbounded task contexts.
	linked := map[string]claimRow{}
	if err := walkClaims(ctx, db, s, contract.SearchRequest{TaskID: t.ID}, "", "", "", func(cl claimRow) error {
		ids[cl.ID] = true
		linked[cl.ID] = cl
		return nil
	}); err != nil {
		return nil, err
	}
	type decided struct {
		group string
		line  contract.Line
		at    string
	}
	var claims []decided
	orderedIDs := make([]string, 0, len(ids))
	for id := range ids {
		orderedIDs = append(orderedIDs, id)
	}
	sort.Strings(orderedIDs)
	var evidence map[string]candidateEvidence
	for i, id := range orderedIDs {
		if i%candidateBatch == 0 {
			evidence, err = batchEvidence(ctx, db, s, orderedIDs[i:min(i+candidateBatch, len(orderedIDs))], ev.now)
			if err != nil {
				return nil, err
			}
		}
		cl, ok := linked[id]
		if !ok {
			if _, ok, err := inScopeClaim(ctx, db, s, id); err != nil {
				return nil, err
			} else if !ok {
				continue
			}
			cl, err = scanClaim(db.QueryRowContext(ctx, `SELECT `+claimColumns+` FROM claims c WHERE c.id = ?`, id))
			if err != nil {
				return nil, err
			}
		}
		refs := evidence[id].refs
		v, err := ev.effective(db, s, cl, refs, 0)
		if err != nil {
			return nil, err
		}
		conflicts := evidence[id].conflicts
		if err := projectClaim(ctx, db, s, &cl); err != nil {
			return nil, err
		}
		group := classify(cl.Status, v.state, len(conflicts))
		text := cl.Title
		if cl.Body != "" {
			text += ": " + cl.Body
		}
		section := map[string]string{"conflict": "conflict", "working": "decision", "lead": "lead", "history": "history"}[group]
		if group == "working" && cl.Kind != "decision" {
			section = "fact"
		}
		// state carries applicability; only an unusual status needs a reason.
		var reasons []string
		if cl.Status != "observed" {
			reasons = append(reasons, "status "+cl.Status)
		}
		reasons = append(reasons, firstN(v.reasons, 2)...)
		if cl.SupersededBy != "" {
			reasons = append(reasons, "replaced by "+cl.SupersededBy)
		}
		if len(conflicts) > 0 {
			reasons = append(reasons, "conflicts with "+strings.Join(conflicts, ", "))
		}
		claims = append(claims, decided{group, contract.Line{Section: section, Text: text, Ref: id, Status: cl.Status, ReasonCode: v.code, State: v.state, Reasons: reasons}, cl.Created})
	}
	sort.Slice(claims, func(i, j int) bool {
		if groupOrder[claims[i].group] != groupOrder[claims[j].group] {
			return groupOrder[claims[i].group] < groupOrder[claims[j].group]
		}
		if claims[i].at != claims[j].at {
			return claims[i].at > claims[j].at
		}
		return claims[i].line.Ref < claims[j].line.Ref
	})
	emitClaims := func(group string) {
		for _, d := range claims {
			if d.group == group {
				res.Lines = append(res.Lines, d.line)
				res.Totals[d.line.Section]++
			}
		}
	}
	for _, cons := range cp.Constraints {
		add("constraint", cons, "", "", nil)
	}
	emitClaims("conflict")
	if cp.Objective != "" {
		add("objective", cp.Objective, "", "", nil)
	}
	open := !closed(t.State)
	for _, b := range cp.Blockers {
		if open {
			add("blocker", b, "", "", nil)
		}
	}
	if len(jobs) > 0 {
		res.Totals["execution"] = len(jobs)
		for _, line := range jobs {
			if line.Outcome != "passed" || line.State != ApCurrent {
				res.Lines = append(res.Lines, line)
			}
		}
	}
	for _, r := range cp.Remaining {
		if open {
			add("remaining", r, "", "", nil)
		} else {
			res.Totals["closed_remaining_omitted"]++
		}
	}
	emitClaims("working")
	var previousChecks []contract.Line
	for _, v := range cp.Verification {
		verdict := ev.inputs(s, t.Worktree, v.Inputs)
		line := contract.Line{Section: "check", Text: v.Check + " " + v.Outcome, Outcome: v.Outcome, ReasonCode: verdict.code, State: verdict.state, Reasons: firstN(verdict.reasons, 3)}
		if verdict.state == ApCurrent {
			line.State = "applicable"
			res.Lines = append(res.Lines, line)
			res.Totals["check"]++
		} else {
			line.Section = "history"
			line.Text = "Check " + line.Text
			previousChecks = append(previousChecks, line)
			res.Totals["checks_not_applicable"]++
		}
	}
	for _, line := range jobs {
		if line.Outcome == "passed" && line.State == ApCurrent {
			res.Lines = append(res.Lines, line)
		}
	}
	emitClaims("lead")
	for _, done := range cp.Completed {
		add("completed", done, "", "", nil)
	}
	var children []struct{ id, body, session string }
	crow, err := db.QueryContext(ctx, `SELECT id, body, coalesce(session_id, '') FROM checkpoints WHERE task_id = ? AND accepted = 0
		ORDER BY created_at DESC LIMIT 10`, t.ID)
	if err != nil {
		return nil, err
	}
	for crow.Next() {
		var ch struct{ id, body, session string }
		if err := crow.Scan(&ch.id, &ch.body, &ch.session); err != nil {
			crow.Close()
			return nil, err
		}
		children = append(children, ch)
	}
	if err := crow.Err(); err != nil {
		crow.Close()
		return nil, err
	}
	crow.Close()
	for _, ch := range children {
		body, err := contract.StoredCheckpoint(ch.body)
		if err != nil {
			return nil, err
		}
		if err := projectCheckpoint(ctx, db, s, &body); err != nil {
			return nil, err
		}
		summary := body.NextAction
		if summary == "" && len(body.Completed) > 0 {
			summary = strings.Join(body.Completed, "; ")
		}
		add("child_conclusion", "Unaccepted child conclusion from "+ch.session+": "+summary, ch.id, "unaccepted", nil)
	}
	emitClaims("history")
	for _, line := range previousChecks {
		res.Lines = append(res.Lines, line)
		res.Totals["history"]++
	}
	return res, nil
}
