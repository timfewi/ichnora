package core

import (
	"context"
	"database/sql"
	"errors"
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
	cp, _, err := acceptedCheckpoint(ctx, q, task)
	return cp, err
}

func acceptedCheckpoint(ctx context.Context, q querier, task string) (*contract.Checkpoint, int64, error) {
	var body string
	var rev int64
	err := q.QueryRowContext(ctx, `SELECT body,revision FROM checkpoints WHERE task_id = ? AND accepted = 1 ORDER BY revision DESC LIMIT 1`, task).Scan(&body, &rev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, contract.InvalidStoredData()
	}
	if err != nil {
		return nil, 0, err
	}
	cp, err := contract.StoredCheckpoint(body)
	return &cp, rev, err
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
	return cp.WorkingSet.Validate(false)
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
	if next.WorkingSet != nil && !next.WorkingSet.Clear {
		out.WorkingSet = next.WorkingSet
	} else if next.WorkingSet != nil || prev.NextAction != out.NextAction || prev.Objective != out.Objective {
		out.WorkingSet = nil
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
	if req.Checkpoint != nil && req.Checkpoint.WorkingSet != nil && req.Action != "create" && req.Action != "checkpoint" {
		return out, contract.Errf(contract.CodeInvalid, "working_set requires a task checkpoint")
	}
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
			if set := req.Checkpoint.WorkingSet; set != nil && !set.Clear {
				prepared, err := c.prepareSet(s, *set)
				if err != nil {
					return err
				}
				cp := *req.Checkpoint
				cp.WorkingSet = prepared
				req.Checkpoint = &cp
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
			if err := checkSetClaims(ctx, tx, s, cp.WorkingSet, a); err != nil {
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
			if (req.Checkpoint.WorkingSet != nil || prev.WorkingSet != nil) && t.Worktree != s.Worktree {
				return errRef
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
			if err := checkSetClaims(ctx, tx, s, next.WorkingSet, a); err != nil {
				return err
			}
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
	page, tasks, err := c.pageTasks(ctx, db, s, "task-list", req.Cursor, req.Limit, budget, "")
	if err != nil {
		return out, err
	}
	return contract.TaskResult{Page: &page, Tasks: tasks, Durable: true}, nil
}

// pageTasks orders unfinished work first. The filter is a constant condition.
func (c *Core) pageTasks(ctx context.Context, db querier, s Scope, kind, cursor string, limit, budget int, filter string, args ...any) (contract.Page, []contract.Task, error) {
	page, limit, err := c.rankedPage(ctx, db, s, kind, nil, cursor, limit, budget)
	if err != nil {
		return page, nil, err
	}
	from := ` FROM tasks WHERE project_id = ?` + filter
	args = append([]any{s.ProjectID}, args...)
	if err := db.QueryRowContext(ctx, "SELECT count(*)"+from, args...).Scan(&page.Total); err != nil {
		return page, nil, err
	}
	if page.Start > page.Total {
		return page, nil, errCursor
	}
	rows, err := db.QueryContext(ctx, `SELECT `+taskColumns+from+` ORDER BY
        CASE state WHEN 'active' THEN 0 WHEN 'reopened' THEN 0 WHEN 'blocked' THEN 1 ELSE 2 END,updated_at DESC,id LIMIT ? OFFSET ?`, append(args, limit, page.Start)...)
	if err != nil {
		return page, nil, err
	}
	defer rows.Close()
	tasks := []contract.Task{}
	for rows.Next() {
		t, err := scanTask(rows)
		if err != nil {
			return page, nil, err
		}
		if t.Title, err = visibleText(ctx, db, s, t.Title); err != nil {
			return page, nil, err
		}
		tasks = append(tasks, t)
	}
	page.SetLength(len(tasks))
	return page, tasks, rows.Err()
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
	v, err := c.viewTask(ctx, s, req.TaskID)
	if err != nil {
		return nil, 0, err
	}
	defer v.db.Rollback()
	res, err := v.resume(ctx, budget, jobs)
	return res, budget, err
}

var errTaskWorktree = contract.Errf(contract.CodeNotFound, "no such task in this worktree")

// taskView is one task with its accepted checkpoint in one read snapshot.
// The caller ends the transaction.
type taskView struct {
	db         *sql.Tx
	s          Scope
	ev         *evaluator
	task       contract.Task
	checkpoint *contract.Checkpoint

	checkpointID, checkpointAt string
	revision                   int64
}

func (c *Core) viewTask(ctx context.Context, s Scope, id string) (_ *taskView, err error) {
	db, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			db.Rollback()
		}
	}()
	current, ok, err := c.resolvePath(ctx, db, s.Root)
	if err != nil {
		return nil, err
	}
	if !ok || current.ProjectID != s.ProjectID || current.Worktree != s.Worktree {
		return nil, errNoScope
	}
	v := &taskView{db: db, s: s}
	v.task, ok, err = c.loadTask(ctx, db, s, id)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, contract.Errf(contract.CodeNotFound, "no such task in the caller's scope")
	}
	v.checkpoint, v.revision, err = acceptedCheckpoint(ctx, db, id)
	if err != nil {
		return nil, err
	}
	if err := db.QueryRowContext(ctx, "SELECT id, created_at FROM checkpoints WHERE task_id = ? AND accepted = 1 AND revision = ?",
		id, v.revision).Scan(&v.checkpointID, &v.checkpointAt); err != nil {
		return nil, err
	}
	v.ev, err = c.evaluator(ctx, db)
	return v, err
}

func (v *taskView) resume(ctx context.Context, budget int, jobs []contract.Line) (*contract.ResumeResult, error) {
	db, s, ev, t, cp := v.db, v.s, v.ev, v.task, v.checkpoint
	if err := projectCheckpoint(ctx, db, s, cp); err != nil {
		return nil, err
	}
	res := &contract.ResumeResult{Scope: s.info(), Task: t, NextAction: cp.NextAction, Lines: []contract.Line{},
		Totals: map[string]int{}, Complete: true, Notice: Notice, Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}}
	res.Authority = "No project progress file is referenced; this checkpoint is the task record."
	if t.ProgressRef != "" {
		progress, err := ev.progressState(db, t)
		if err != nil {
			return nil, err
		}
		state := "unchanged since the task referenced it"
		switch progress {
		case "unavailable":
			state = "unavailable"
		case "changed":
			state = "changed since the task referenced it; read it before acting"
		}
		res.Authority = "Project progress file " + t.ProgressRef + " is authoritative (" + state + "); Ichnora references it."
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
	claims, err := ev.taskEvidence(db, s, t.ID, cp.Decisions, nil)
	if err != nil {
		return nil, err
	}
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
