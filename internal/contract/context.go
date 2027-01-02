package contract

const DefaultContextBudget = 2048

// ContextRequest asks for a small, read-only view of claims and an explicit task.
type ContextRequest struct {
	PacketInputs
	Mode      string   `json:"mode,omitempty" jsonschema:"omit for preview; working_set restores one step; shortlist lists optional candidates"`
	Query     string   `json:"query,omitempty" jsonschema:"focused words or short question (at most 512 UTF-8 bytes); optional with objective or task_id"`
	Objective string   `json:"objective,omitempty" jsonschema:"preview goal instead of query and question (at most 2048 UTF-8 bytes); derives focused terms locally"`
	Question  string   `json:"question,omitempty" jsonschema:"optional fuller question for one local lookup (at most 2048 UTF-8 bytes)"`
	TaskID    string   `json:"task_id,omitempty" jsonschema:"explicit task ID in this worktree; required for working_set or shortlist"`
	Files     []string `json:"files,omitempty" jsonschema:"up to 20 project-relative paths to prioritize among candidate claims"`
	Brief     bool     `json:"brief,omitempty" jsonschema:"shorten ordinary working claims to titles when useful. Retrieve omitted text by ID"`
	Explain   bool     `json:"explain,omitempty" jsonschema:"show which candidates fit this preview and why others were omitted, without returning their text"`
	MaxBytes  int      `json:"max_bytes,omitempty"`
}

// ContextResult returns a preview or an opt-in explanation of its selection.
type ContextResult struct {
	Scope       ScopeInfo           `json:"scope"`
	WorkingSet  *Packet             `json:"working_set,omitempty"`
	Selection   string              `json:"selection,omitempty"`
	Shortlist   *Shortlist          `json:"shortlist,omitempty"`
	Context     *ContextBlock       `json:"context,omitempty"`
	Stale       int                 `json:"stale,omitempty" jsonschema:"matching claims left out because their inputs changed, expired or cannot be checked. List them with memory_search and view review"`
	Explanation *ContextExplanation `json:"explanation,omitempty"`
}

type ContextExplanation struct {
	Notice        string          `json:"notice"`
	PreviewBytes  int             `json:"preview_bytes"`
	TaskID        string          `json:"task_id,omitempty"`
	Constraints   int             `json:"constraints_kept,omitempty"`
	Blockers      int             `json:"blockers_kept,omitempty"`
	TaskTruncated bool            `json:"task_truncated,omitempty"`
	Choices       []ContextChoice `json:"choices"`
	PartialLookup bool            `json:"partial_lookup,omitempty"`
	Omitted       int             `json:"omitted_budget,omitempty"`
}

type ContextChoice struct {
	Ref      string `json:"ref"`
	Priority string `json:"priority"`
	Reason   string `json:"reason"`
}

type ContextBlock struct {
	Task    *ContextTask  `json:"task,omitempty"`
	Items   []ContextItem `json:"items,omitempty"`
	Notice  string        `json:"notice"`
	Omitted bool          `json:"omitted,omitempty"`
}

type ContextTask struct {
	Constraints               []string `json:"constraints,omitempty"`
	Blockers                  []string `json:"blockers,omitempty"`
	Jobs                      []Line   `json:"jobs,omitempty"`
	ID                        string   `json:"id"`
	State                     string   `json:"state"`
	Objective                 string   `json:"objective"`
	NextAction                string   `json:"next_action,omitempty"`
	ProgressFileAuthoritative bool     `json:"progress_file_authoritative,omitempty"`
	Truncated                 bool     `json:"truncated,omitempty"`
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
	if e := r.Explanation; e != nil {
		if len(e.Choices) == 0 {
			return false
		}
		e.Choices = e.Choices[:len(e.Choices)-1]
		e.Omitted++
		return true
	}
	b := r.Context
	if b == nil {
		return false
	}
	if t := b.Task; t != nil && len(t.Jobs) > 0 {
		last := t.Jobs[len(t.Jobs)-1]
		if len(b.Items) == 0 || last.Outcome == "passed" && last.State == "current" {
			t.Jobs = t.Jobs[:len(t.Jobs)-1]
			b.Omitted = true
			return true
		}
	}
	if len(b.Items) > 0 {
		b.Items = b.Items[:len(b.Items)-1]
		b.Omitted = true
		if len(b.Items) == 0 && b.Task == nil {
			r.Context = nil
		}
		return true
	}
	t := b.Task
	if t == nil {
		return false
	}
	switch {
	case len(t.Blockers) > 0:
		t.Blockers = t.Blockers[:len(t.Blockers)-1]
		b.Omitted = true
	case len(t.Constraints) > 0:
		t.Constraints = t.Constraints[:len(t.Constraints)-1]
		b.Omitted = true
	case len(t.Objective) > 40 || len(t.NextAction) > 40:
		t.Objective, _ = Truncate(t.Objective, 40)
		t.NextAction, _ = Truncate(t.NextAction, 40)
	default:
		return false
	}
	t.Truncated = true
	return true
}
