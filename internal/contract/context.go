package contract

const DefaultContextBudget = 2048

// ContextRequest asks for a small, read-only view of claims and an explicit task.
type ContextRequest struct {
	Query    string   `json:"query,omitempty" jsonschema:"focused words or short question (at most 512 UTF-8 bytes); may be omitted with a task ID"`
	Question string   `json:"question,omitempty" jsonschema:"optional fuller question for one local lookup (at most 2048 UTF-8 bytes)"`
	TaskID   string   `json:"task_id,omitempty" jsonschema:"explicit task ID in this worktree; preview only, does not resume or bind the task"`
	Files    []string `json:"files,omitempty" jsonschema:"up to 20 project-relative paths to prioritize among candidate claims"`
	MaxBytes int      `json:"max_bytes,omitempty"`
}

// ContextResult always identifies scope; Context is absent when there is no useful preview.
type ContextResult struct {
	Scope   ScopeInfo     `json:"scope"`
	Context *ContextBlock `json:"context,omitempty"`
}

type ContextBlock struct {
	Task    *ContextTask  `json:"task,omitempty"`
	Items   []ContextItem `json:"items,omitempty"`
	Notice  string        `json:"notice"`
	Omitted bool          `json:"omitted,omitempty"`
}

type ContextTask struct {
	ID                        string `json:"id"`
	State                     string `json:"state"`
	Objective                 string `json:"objective"`
	NextAction                string `json:"next_action,omitempty"`
	ProgressFileAuthoritative bool   `json:"progress_file_authoritative,omitempty"`
	Truncated                 bool   `json:"truncated,omitempty"`
}

type ContextItem struct {
	ReasonCode       string `json:"reason_code,omitempty"`
	ID               string `json:"id"`
	Group            string `json:"group"`
	Text             string `json:"text"`
	Applicability    string `json:"applicability,omitempty"`
	FromFollowup     bool   `json:"from_followup,omitempty"`
	ReferringClaimID string `json:"referring_claim_id,omitempty"`
	Truncated        bool   `json:"truncated,omitempty"`
}

func (r *ContextResult) Trim() bool {
	b := r.Context
	if b == nil {
		return false
	}
	if len(b.Items) > 0 {
		b.Items = b.Items[:len(b.Items)-1]
		b.Omitted = true
		if len(b.Items) == 0 && b.Task == nil {
			r.Context = nil
		}
		return true
	}
	if t := b.Task; t != nil && (len(t.Objective) > 40 || len(t.NextAction) > 40) {
		t.Objective, _ = Truncate(t.Objective, 40)
		t.NextAction, _ = Truncate(t.NextAction, 40)
		t.Truncated = true
		return true
	}
	return false
}
