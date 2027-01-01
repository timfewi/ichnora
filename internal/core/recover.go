package core

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

const unfinishedInWorktree = " AND worktree_id = ? AND state NOT IN ('completed', 'cancelled')"

// Every attention code belongs to the status it demotes a recovery to. Codes
// without a status are known outcomes, not doubts about the recovered state.
var attentionStatus = map[string]string{
	"evidence_conflict":    "conflict",
	"working_set_stale":    "stale",
	"progress_changed":     "stale",
	"decision_stale":       "stale",
	"check_stale":          "stale",
	"run_inputs_changed":   "stale",
	"run_interrupted":      "interrupted",
	"run_outcome_unknown":  "unknown",
	"run_in_progress":      "unknown",
	"run_record_missing":   "unknown",
	"run_unverified":       "unknown",
	"working_set_missing":  "unknown",
	"progress_unavailable": "unknown",
	"decision_unverified":  "unknown",
	"decision_unavailable": "unknown",
	"runs_unavailable":     "unknown",
	"check_unverified":     "unknown",
	"nothing_verified":     "unknown",
	"run_failed":           "",
	"check_failed":         "",
	"check_skipped":        "",
	"run_after_checkpoint": "",
}

// Recover proposes the last accepted state of one unfinished task. It selects
// a task only if no other one qualifies, and never changes it.
func (c *Core) Recover(ctx context.Context, caller Caller, req contract.RecoverRequest) (*contract.RecoverResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	if req.Latest == (req.TaskID != "") || !req.Latest && (req.Cursor != "" || req.Limit != 0) {
		return nil, 0, contract.Errf(contract.CodeInvalid, "recover needs either latest, with optional paging, or one task_id")
	}
	s, err := c.scope(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	if req.Latest {
		options, err := c.recoverOptions(ctx, caller, s, req, budget)
		if err != nil {
			return nil, 0, err
		}
		if options.Total != 1 || len(options.Tasks) != 1 {
			selection := "ambiguous"
			if options.Total == 0 {
				selection = "none"
			}
			return &contract.RecoverResult{Selection: selection, Scope: s.info(), Candidates: options}, budget, nil
		}
		req.TaskID = options.Tasks[0].ID
	}
	runs, err := c.taskRuns(ctx, caller, s, req.TaskID)
	if err != nil {
		return nil, 0, err
	}
	v, err := c.viewTask(ctx, s, req.TaskID)
	if err != nil {
		return nil, 0, err
	}
	defer v.db.Rollback()
	if v.task.Worktree != s.Worktree {
		return nil, 0, errTaskWorktree
	}
	if req.Latest {
		// The selection came from an earlier snapshot.
		var unfinished int
		if err := v.db.QueryRowContext(ctx, "SELECT count(*) FROM tasks WHERE project_id = ?"+unfinishedInWorktree, s.ProjectID, s.Worktree).Scan(&unfinished); err != nil {
			return nil, 0, err
		}
		if unfinished != 1 || closed(v.task.State) {
			return nil, 0, contract.Errf(contract.CodeConflict, "unfinished tasks changed during recovery; retry")
		}
	}
	res, err := v.recover(ctx, budget, runs)
	return res, budget, err
}

func (c *Core) recoverOptions(ctx context.Context, caller Caller, s Scope, req contract.RecoverRequest, budget int) (*contract.RecoverOptions, error) {
	db, err := c.beginScopedRead(ctx, caller)
	if err != nil {
		return nil, err
	}
	defer db.Rollback()
	if current, err := c.scopeAt(ctx, db, caller); err != nil {
		return nil, err
	} else if current != s {
		return nil, errNoScope
	}
	page, tasks, err := c.pageTasks(ctx, db, s, "recover", req.Cursor, req.Limit, budget, unfinishedInWorktree, s.Worktree)
	return &contract.RecoverOptions{Page: page, Tasks: tasks}, err
}

func (v *taskView) recover(ctx context.Context, budget int, runs taskRuns) (*contract.RecoverResult, error) {
	attention := map[string]bool{}
	resume, set, err := v.checkpointPreview(ctx, budget, jobLines(runs.latest), attention)
	if err != nil {
		return nil, err
	}
	res := &contract.RecoverResult{
		Selection: "selected", Scope: v.s.info(), ResumeResult: resume,
		Checkpoint: &contract.CheckpointRef{ID: v.checkpointID, Revision: v.revision, CreatedAt: contract.Seconds(v.checkpointAt), Decisions: v.checkpoint.Decisions},
	}
	if runs.states == nil {
		attention["runs_unavailable"] = true
	} else if res.Runs, err = v.recordedRuns(ctx, runs, attention); err != nil {
		return nil, err
	}
	if closed(v.task.State) {
		res.Status = "closed"
		return res, nil
	}
	res.WorkingSet, err = v.checkCoverage(set, attention)
	if err != nil {
		return nil, err
	}
	verified := res.WorkingSet != nil && res.WorkingSet.Status == "ready"
	if v.task.ProgressRef != "" {
		progress, err := v.ev.progressState(v.db, v.task)
		if err != nil {
			return nil, err
		}
		attention["progress_changed"] = progress == "changed"
		attention["progress_unavailable"] = progress == "unavailable"
	}
	for _, j := range runs.latest {
		noteJob(attention, j)
	}
	verified = v.noteLines(attention, resume.Lines) || verified
	res.Status, res.Attention = evidenceStatus(attention, verified)
	return res, nil
}

func (v *taskView) checkpointPreview(ctx context.Context, budget int, jobs []contract.Line, attention map[string]bool) (*contract.ResumeResult, *contract.WorkingSet, error) {
	set := v.checkpoint.WorkingSet
	v.checkpoint.WorkingSet = nil // A hidden input is missing, not absent.
	declared := len(v.checkpoint.Decisions)
	resume, err := v.resume(ctx, budget, jobs)
	attention["decision_unavailable"] = len(v.checkpoint.Decisions) < declared
	return resume, set, err
}

func evidenceStatus(attention map[string]bool, verified bool) (string, []string) {
	status := recoveryStatus(attention)
	if status == "verified" && !verified {
		attention["nothing_verified"] = true
		status = "unknown"
	}
	codes := []string{}
	for code, set := range attention {
		if set {
			codes = append(codes, code)
		}
	}
	slices.Sort(codes)
	return status, codes
}

func (v *taskView) checkCoverage(set *contract.WorkingSet, attention map[string]bool) (*contract.Coverage, error) {
	if set == nil {
		return nil, nil
	}
	p := newPacket(v.task, v.revision, set)
	if _, err := v.ev.workingEvidence(v.db, v.s, v.checkpoint, set, p); err != nil {
		return nil, err
	}
	cover := &contract.Coverage{Step: set.Step, Status: "ready", Required: len(set.Required), Covered: len(set.Required) - len(p.Missing), Missing: p.Missing, Stale: p.Stale}
	if len(p.Missing) > 0 {
		cover.Status = "incomplete"
	}
	if len(p.Stale) > 0 {
		cover.Status = "stale"
		attention["working_set_stale"] = true
	}
	if len(p.Missing) > len(p.Stale) {
		attention["working_set_missing"] = true
	}
	if len(p.Conflicts) > 0 {
		attention["evidence_conflict"] = true
	}
	return cover, nil
}

func recoveryStatus(attention map[string]bool) string {
	for _, status := range []string{"conflict", "stale", "interrupted", "unknown"} {
		for code, set := range attention {
			if set && attentionStatus[code] == status {
				return status
			}
		}
	}
	return "verified"
}

func noteJob(attention map[string]bool, j contract.Job) {
	outcome, _ := runOutcome(j)
	noteOutcome(attention, outcome)
	if outcome == "passed" && j.Applicability == ApUnknown {
		attention["run_unverified"] = true
	}
	if j.InvalidatedBy != "" {
		attention["run_inputs_changed"] = true
	}
}

func noteOutcome(attention map[string]bool, outcome string) {
	switch outcome {
	case "running":
		attention["run_in_progress"] = true
	case "interrupted":
		attention["run_interrupted"] = true
	case "unknown":
		attention["run_outcome_unknown"] = true
	case "failed":
		attention["run_failed"] = true
	}
}

// noteLines classifies the resume lines before the budget can drop them and
// reports whether any of them is confirmed by current sources.
func (v *taskView) noteLines(attention map[string]bool, lines []contract.Line) bool {
	verified := false
	for _, line := range lines {
		stale := line.State == ApStale || line.State == ApExpired
		switch {
		case line.Section == "conflict":
			attention["evidence_conflict"] = true
		case line.Section == "check":
			if line.Outcome == "passed" {
				verified = true
			} else {
				attention["check_"+line.Outcome] = true
			}
		case line.Section == "execution":
			verified = verified || line.Outcome == "passed" && line.State == ApCurrent
		case line.Section == "history" && line.Outcome != "":
			attention["check_stale"] = attention["check_stale"] || stale
			attention["check_unverified"] = attention["check_unverified"] || !stale
		case !slices.Contains(v.checkpoint.Decisions, line.Ref):
		case line.Section == "lead":
			attention["decision_unverified"] = true
		case line.Section == "history":
			attention["decision_stale"] = true
		default:
			verified = verified || line.State == ApCurrent
		}
	}
	return verified
}

// A reported signal interrupted the command. After any other loss of the
// wrapper the command can have finished unobserved.
func runOutcome(j contract.Job) (outcome, reason string) {
	switch {
	case j.State != "interrupted":
		return j.State, ""
	case j.Recovery == "signal" || j.Recovery == "launch_failed":
		return "interrupted", j.Recovery
	default:
		return "unknown", j.Recovery
	}
}

// recordedRuns lists the newest marker of each name and every running one.
// Runs without a known end come first, so a small budget drops them last.
func (v *taskView) recordedRuns(ctx context.Context, runs taskRuns, attention map[string]bool) ([]contract.RecordedRun, error) {
	newest := map[string]string{} // Newest retained start per name.
	for _, j := range runs.latest {
		newest[j.Name] = max(newest[j.Name], j.Started)
	}
	listed := map[string]bool{}
	var open, ended []contract.RecordedRun
	for row := range eachRow(ctx, v.db, `SELECT run_id, name, revision, started_at, finished_at, outcome, reason
		FROM run_markers WHERE task_id = ? ORDER BY started_at DESC, run_id`, v.task.ID) {
		var r contract.RecordedRun
		if err := row.Scan(&r.ID, &r.Name, &r.Revision, &r.StartedAt, &r.FinishedAt, &r.Outcome, &r.Reason); err != nil {
			return nil, err
		}
		state, retained := runs.states[r.ID]
		// A run can start after the jobs were read.
		later := r.Outcome == "" && r.StartedAt >= runs.readAt
		r.Retained = retained || later
		superseded := newest[r.Name] > r.StartedAt
		r.StartedAt, r.FinishedAt = contract.Seconds(r.StartedAt), contract.Seconds(r.FinishedAt)
		switch {
		case r.Outcome != "":
		case state == "running" || later:
			r.Outcome = "running"
			attention["run_in_progress"] = true
		default:
			r.Outcome, r.Reason = "unknown", "record_missing"
		}
		if listed[r.Name] && r.Outcome != "running" {
			continue
		}
		listed[r.Name] = true
		if !r.Retained && !superseded {
			attention["run_record_missing"] = true
			noteOutcome(attention, r.Outcome)
		}
		if r.Revision >= v.revision {
			attention["run_after_checkpoint"] = true
		}
		if r.Outcome == "passed" || r.Outcome == "failed" {
			ended = append(ended, r)
		} else {
			open = append(open, r)
		}
	}
	return append(open, ended...), nil
}

// checkRecording refuses a changed or closed task and a repeated event. It
// returns the current revision and the stored key of the event.
func checkRecording(ctx context.Context, q querier, r contract.TrackRequest) (revision int64, key string, err error) {
	var state string
	if err := q.QueryRowContext(ctx, "SELECT state, revision FROM tasks WHERE id = ?", r.TaskID).Scan(&state, &revision); err != nil {
		return 0, "", err
	}
	if r.ExpectedRevision != 0 && r.ExpectedRevision != revision {
		return 0, "", &contract.Error{Code: contract.CodeConflict, Message: "task revision changed; recover or resume before recording a run", CurrentRevision: revision}
	}
	if closed(state) {
		return 0, "", &contract.Error{Code: contract.CodeConflict, Message: "task is closed; reopen it explicitly before recording a run", CurrentRevision: revision}
	}
	if r.Event == "" {
		return revision, "", nil
	}
	key = digestBytes([]byte(r.Event))
	var previous string
	switch err := q.QueryRowContext(ctx, "SELECT run_id FROM run_markers WHERE task_id = ? AND event_key = ?", r.TaskID, key).Scan(&previous); {
	case err == nil:
		return 0, "", contract.Errf(contract.CodeConflict, "event was already recorded as %s; the command was not started again", previous)
	case !errors.Is(err, sql.ErrNoRows):
		return 0, "", err
	}
	return revision, key, nil
}

// recordRun binds a start to the task revision it was launched for. The
// marker shares the transaction of the execution record.
func recordRun(ctx context.Context, tx *sql.Tx, r contract.TrackRequest, j contract.Job) error {
	revision, key, err := checkRecording(ctx, tx, r)
	if err != nil {
		return err
	}
	if key == "" {
		key = digestBytes([]byte(j.ID))
	}
	// Keep the key of every running command, whatever its age. The job limit
	// leaves room for them.
	if _, err := tx.ExecContext(ctx, `DELETE FROM run_markers WHERE run_id IN (SELECT run_id FROM run_markers
		WHERE task_id = ? ORDER BY outcome = '' DESC, started_at DESC, run_id LIMIT -1 OFFSET ?)`, r.TaskID, contract.MaxRunMarkers-1); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO run_markers (run_id, task_id, event_key, name, revision, started_at) VALUES (?, ?, ?, ?, ?, ?)",
		j.ID, r.TaskID, key, j.Name, revision, j.Started)
	return err
}

// closeMarkers stores the first observed end. Runs without a marker match no
// row, and neither the task nor its checkpoints are touched.
func closeMarkers(ctx context.Context, tx *sql.Tx, ended []contract.Job) error {
	for _, j := range ended {
		if j.TaskID == "" {
			continue
		}
		outcome, reason := runOutcome(j)
		if _, err := tx.ExecContext(ctx, "UPDATE run_markers SET outcome = ?, reason = ?, finished_at = ? WHERE run_id = ? AND outcome = ''",
			outcome, reason, j.Finished, j.ID); err != nil {
			return err
		}
	}
	return nil
}

func validRecording(r contract.TrackRequest) bool {
	if !r.Record {
		return r.Event == "" && r.ExpectedRevision == 0
	}
	return r.Action == "start" && r.TaskID != "" && r.ExpectedRevision >= 0 &&
		(r.Event == "" || requestID.MatchString(r.Event)) && !strings.HasPrefix(r.Event, "run_")
}
