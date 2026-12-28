package contract

// MaxRunMarkers bounds the recorded runs, and with them the retry window of
// their event keys, per task.
const MaxRunMarkers = 32

// RecoverRequest is the `recover` operation. Name a task or ask for the only
// unfinished task of the calling worktree.
type RecoverRequest struct {
	Latest   bool   `json:"latest,omitempty"`
	TaskID   string `json:"task_id,omitempty"`
	Cursor   string `json:"cursor,omitempty"`
	Limit    int    `json:"limit,omitempty"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// RecoverResult is either one selected task or a page of candidates. The
// embedded resume context supplies the task, its lines, omissions and budget.
type RecoverResult struct {
	Selection  string          `json:"selection"`
	Scope      ScopeInfo       `json:"scope"`
	Status     string          `json:"status,omitempty"`
	Attention  []string        `json:"attention,omitempty"`
	Checkpoint *CheckpointRef  `json:"checkpoint,omitempty"`
	WorkingSet *Coverage       `json:"working_set,omitempty"`
	Runs       []RecordedRun   `json:"recorded_runs,omitempty"`
	Candidates *RecoverOptions `json:"candidates,omitempty"`
	*ResumeResult
}

type CheckpointRef struct {
	ID        string   `json:"id"`
	Revision  int64    `json:"revision"`
	CreatedAt string   `json:"created_at"`
	Decisions []string `json:"decisions,omitempty"`
}

// Coverage reports a working set without its content.
type Coverage struct {
	Step     string   `json:"step"`
	Status   string   `json:"status"`
	Required int      `json:"required"`
	Covered  int      `json:"covered"`
	Missing  []string `json:"missing,omitempty"`
	Stale    []string `json:"stale,omitempty"`
}

// RecordedRun is an opt-in marker. An outcome is what the service observed
// then, never a current check result.
type RecordedRun struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Revision   int64  `json:"task_revision"`
	StartedAt  string `json:"started_at"`
	FinishedAt string `json:"finished_at,omitempty"`
	Outcome    string `json:"outcome"`
	Reason     string `json:"reason,omitempty"`
	Retained   bool   `json:"job_retained"`
}

type RecoverOptions struct {
	Page
	Tasks []Task `json:"tasks"`
}

func (r *RecoverResult) retrySize(size int) {
	if r.Candidates != nil {
		r.Candidates.retrySize(size)
	}
}

// Trim keeps the status and the header longest. Lines go first, lowest
// priority last, then the detail of the additional sections.
func (r *RecoverResult) Trim() bool {
	if r.Candidates != nil {
		return dropLast(&r.Candidates.Page, &r.Candidates.Tasks)
	}
	if r.ResumeResult == nil {
		return false
	}
	switch {
	case len(r.Lines) > 0:
		return r.ResumeResult.Trim()
	case len(r.Runs) > 0:
		r.Runs = r.Runs[:len(r.Runs)-1]
	case len(r.Checkpoint.Decisions) > 0:
		r.Checkpoint.Decisions = r.Checkpoint.Decisions[:len(r.Checkpoint.Decisions)-1]
	case r.WorkingSet != nil && len(r.WorkingSet.Missing) > 0:
		r.WorkingSet.Missing, r.WorkingSet.Stale = nil, nil
	default:
		return r.ResumeResult.Trim()
	}
	r.Omitted++
	r.Complete = false
	return true
}
