package contract

import "encoding/json"

// Ref is a support reference or an applicability dependency.
type Ref struct {
	Kind        string `json:"kind"`
	Ref         string `json:"ref,omitempty" jsonschema:"record ID, problem/attempt for a completed SIM attempt, or check/external locator"`
	Path        string `json:"path,omitempty" jsonschema:"project-relative file for file, ast or tabula"`
	SHA256      string `json:"sha256,omitempty" jsonschema:"file digest; defaults to the current one"`
	Digest      string `json:"digest,omitempty"`
	Locator     string `json:"locator,omitempty"`
	Field       string `json:"field,omitempty" jsonschema:"top-level JSON object key for json_field"`
	Value       string `json:"value,omitempty" jsonschema:"commit for revision or JSON scalar literal for json_field"`
	Epoch       string `json:"epoch,omitempty" jsonschema:"environment epoch from status; defaults to the current one"`
	Card        string `json:"card,omitempty"`
	Section     string `json:"section,omitempty"`
	Fingerprint string `json:"fingerprint,omitempty"`
	Symbol      string `json:"symbol,omitempty"`
	Line        int    `json:"line,omitempty"`
	Snapshot    string `json:"snapshot,omitempty"`
}

// ScopeInfo describes the caller's resolved scope without naming other projects.
type ScopeInfo struct {
	Project   string `json:"project"`
	ProjectID string `json:"project_id"`
	Worktree  string `json:"worktree"`
}

// Provenance summarizes where a record came from.
type Provenance struct {
	Origin         string `json:"origin"`
	CreatedAt      string `json:"created_at,omitempty"`
	EventTime      string `json:"event_time,omitempty"`
	ValidatedAt    string `json:"validated_at,omitempty"`
	Support        int    `json:"independent_support"`
	LostSupport    int    `json:"lost_support,omitempty"`
	SharedFrom     string `json:"shared_from,omitempty"`
	Derivation     string `json:"derivation,omitempty"`
	SourceWorktree string `json:"source_worktree,omitempty"`
	SourceDigest   string `json:"source_digest,omitempty"`
}

// Item is one search result.
type Item struct {
	ConflictCount int        `json:"conflict_count,omitempty"`
	ValidFrom     string     `json:"valid_from,omitempty" jsonschema:"inclusive RFC 3339 effective start"`
	ReviewDueAt   string     `json:"review_due_at,omitempty" jsonschema:"advisory RFC 3339 review date"`
	ReviewDue     bool       `json:"review_due,omitempty"`
	WeakMatch     bool       `json:"weak_match,omitempty" jsonschema:"neither the title nor a combination of terms matched, only single words in the text"`
	ExpiresAt     string     `json:"expires_at,omitempty"`
	Revision      int64      `json:"revision,omitempty"`
	ReasonCode    string     `json:"reason_code,omitempty"`
	ID            string     `json:"id"`
	Group         string     `json:"group"`
	Kind          string     `json:"kind"`
	Title         string     `json:"title,omitempty"`
	Preview       string     `json:"preview,omitempty" jsonschema:"body excerpt; omitted when the title is the whole claim"`
	Truncated     bool       `json:"truncated,omitempty"`
	Status        string     `json:"status"`
	Applicability string     `json:"applicability"`
	Reasons       []string   `json:"reasons,omitzero"`
	Provenance    Provenance `json:"provenance,omitzero"`
	TaskID        string     `json:"task_id,omitempty"`
	ReplacedBy    string     `json:"replaced_by,omitempty"`
	ConflictsWith []string   `json:"conflicts_with,omitempty"`
	Neighbors     []string   `json:"neighbors,omitempty"`
}

// Totals preserve the existence of each group even when items are omitted.
// A group without records is left out.
type Totals struct {
	Working   int `json:"working,omitempty"`
	Conflicts int `json:"conflicts,omitempty"`
	Leads     int `json:"leads,omitempty"`
	Unknown   int `json:"unknown,omitempty"`
	Sources   int `json:"sources,omitempty"`
	History   int `json:"history,omitempty"`
}

// Omitted counts exclusions; zero counts are left out. It never names
// inaccessible projects.
type Omitted struct {
	Budget       int `json:"budget,omitempty"`
	Page         int `json:"page,omitempty"`
	Stale        int `json:"stale,omitempty"`
	Replaced     int `json:"replaced,omitempty"`
	Duplicates   int `json:"duplicates,omitempty"`
	Weak         int `json:"weak,omitempty" jsonschema:"matched too few of the query terms; view all lists them"`
	Unattributed int `json:"unattributed,omitempty"`
}

// BudgetInfo labels the byte limit.
type BudgetInfo struct {
	MaxBytes int    `json:"max_bytes"`
	Unit     string `json:"unit"`
}

// SearchRequest is the `search` operation.
type SearchRequest struct {
	FileFilter  string   `json:"file_filter,omitempty" jsonschema:"require an exact project-local file, AST or JSON-field path"`
	Projection  string   `json:"projection,omitempty" jsonschema:"compact for IDs and verdicts without excerpts"`
	Question    string   `json:"question,omitempty" jsonschema:"optional English question for one bounded local lookup on the first working search page (at most 2048 UTF-8 bytes)"`
	DerivedFrom string   `json:"derived_from,omitempty" jsonschema:"return claims directly derived from this visible claim ID"`
	Query       string   `json:"query" jsonschema:"words to match; empty lists the project's claims"`
	View        string   `json:"view,omitempty" jsonschema:"working (default) includes current claims, leads, conflicts and sources; history returns conflicts and historical claims; review lists claims needing attention"`
	TaskID      string   `json:"task_id,omitempty"`
	SessionID   string   `json:"session_id,omitempty"`
	Kinds       []string `json:"kinds,omitempty"`
	Files       []string `json:"files,omitempty" jsonschema:"project-relative paths that rank related records first"`
	Since       string   `json:"since,omitempty" jsonschema:"RFC 3339"`
	Until       string   `json:"until,omitempty" jsonschema:"RFC 3339"`
	Limit       int      `json:"limit,omitempty" jsonschema:"1 to 50, default 10"`
	Cursor      string   `json:"cursor,omitempty" jsonschema:"next_cursor of the previous page"`
	MaxBytes    int      `json:"max_bytes,omitempty"`
}

// SearchFollowup contains evidence from one optional local lookup.
type SearchFollowup struct {
	Query            string `json:"query"`
	View             string `json:"view"`
	ReferringClaimID string `json:"referring_claim_id,omitempty"`
	Items            []Item `json:"items"`
	Complete         bool   `json:"complete"`
}

// SearchResult is the `search` result.
type SearchResult struct {
	Followup   *SearchFollowup `json:"followup,omitempty"`
	Scope      ScopeInfo       `json:"scope"`
	View       string          `json:"view"`
	Items      []Item          `json:"items"`
	Totals     Totals          `json:"totals"`
	Omitted    Omitted         `json:"omitted"`
	Complete   bool            `json:"complete"`
	NextCursor string          `json:"next_cursor,omitempty"`
	MinBytes   int             `json:"min_bytes,omitempty"`
	Recovery   string          `json:"recovery,omitempty"`
	Notice     string          `json:"notice"`
	Budget     BudgetInfo      `json:"budget"`

	Start  int              `json:"-"`
	Cursor func(int) string `json:"-"`
}

// Trim drops the lowest-priority item; totals keep its existence visible.
func (r *SearchResult) Trim() bool {
	if extra := r.Followup; extra != nil {
		if len(extra.Items) <= 1 {
			r.Followup = nil
		} else {
			extra.Items = extra.Items[:len(extra.Items)-1]
			extra.Complete = false
		}
		return true
	}
	if len(r.Items) == 0 {
		return false
	}
	r.Items = r.Items[:len(r.Items)-1]
	r.Omitted.Budget++
	r.Complete = false
	if len(r.Items) == 0 {
		r.NextCursor = ""
	} else if r.Cursor != nil {
		r.NextCursor = r.Cursor(r.Start + len(r.Items))
	}
	return true
}

// ReadRequest is the `read` operation.
type ReadRequest struct {
	Chunked  bool     `json:"chunked,omitempty" jsonschema:"return one record as successive UTF-8 fragments"`
	Cursor   string   `json:"cursor,omitempty"`
	IDs      []string `json:"ids"`
	MaxBytes int      `json:"max_bytes,omitempty"`
}

// Record is a detailed record returned by `read`.
type Record struct {
	Revision      int64           `json:"revision,omitempty"`
	ReasonCode    string          `json:"reason_code,omitempty"`
	ID            string          `json:"id"`
	Type          string          `json:"type"`
	Data          json.RawMessage `json:"data"`
	Status        string          `json:"status,omitempty"`
	Applicability string          `json:"applicability,omitempty"`
	Reasons       []string        `json:"reasons,omitempty"`
}

// RecordChunk contains a byte range of one fully projected JSON record.
// Decode the outer string, join fragments, check the digest, then parse.
type RecordChunk struct {
	Offset int    `json:"offset"`
	Total  int    `json:"total_bytes"`
	SHA256 string `json:"sha256"`
	Data   string `json:"data"`
}

// ReadResult is the `read` result.
type ReadResult struct {
	Chunk      *RecordChunk `json:"chunk,omitempty"`
	NextCursor string       `json:"next_cursor,omitempty"`
	MinBytes   int          `json:"min_bytes,omitempty"`
	Recovery   string       `json:"recovery,omitempty"`
	Records    []Record     `json:"records"`
	Missing    []string     `json:"missing"`
	Omitted    int          `json:"omitted_budget"`
	Complete   bool         `json:"complete"`
	Notice     string       `json:"notice"`
	Budget     BudgetInfo   `json:"budget"`
}

func (r *ReadResult) retrySize(size int) {
	if len(r.Records) == 1 {
		r.MinBytes = retryBytes(size, r.Budget.MaxBytes)
		if r.MinBytes > MaxBudget {
			r.Recovery = "read one ID with chunked enabled"
		}
	}
}

func (r *ReadResult) Trim() bool {
	if len(r.Records) == 0 {
		return false
	}
	r.Records = r.Records[:len(r.Records)-1]
	r.Omitted++
	r.Complete = false
	return true
}

// EvidenceRequest is the `evidence` operation.
type EvidenceRequest struct {
	ID           string `json:"id" jsonschema:"claim ID"`
	ExcerptLines int    `json:"excerpt_lines,omitempty" jsonschema:"up to 40"`
	MaxBytes     int    `json:"max_bytes,omitempty"`
}

// Comparison is the result at the caller when a dependency belongs to
// another worktree. The primary check still refers to the source.
type Comparison struct {
	Outcome    string `json:"outcome"`
	ReasonCode string `json:"reason_code"`
}

// SupportCheck is one validated support reference or dependency.
type SupportCheck struct {
	Outcome    string          `json:"outcome"`
	ReasonCode string          `json:"reason_code"`
	Basis      string          `json:"basis"`
	CheckedAt  string          `json:"checked_at"`
	Calling    *Comparison     `json:"calling,omitempty"`
	Role       string          `json:"role"`
	Kind       string          `json:"kind"`
	Ref        string          `json:"ref"`
	Stored     json.RawMessage `json:"stored"`
	State      string          `json:"state"`
	Validation string          `json:"validation"`
	Current    string          `json:"current,omitempty"`
	Adapter    string          `json:"adapter,omitempty"`
	Excerpt    json.RawMessage `json:"excerpt,omitempty"`
}

// EvidenceResult is the `evidence` result.
type EvidenceResult struct {
	Author         string         `json:"author,omitempty"`
	ValidFrom      string         `json:"valid_from,omitempty" jsonschema:"inclusive RFC 3339 effective start"`
	ReviewDueAt    string         `json:"review_due_at,omitempty" jsonschema:"advisory RFC 3339 review date"`
	ReviewDue      bool           `json:"review_due,omitempty"`
	ExpiresAt      string         `json:"expires_at,omitempty"`
	Revision       int64          `json:"revision,omitempty"`
	ReasonCode     string         `json:"reason_code"`
	CheckedAt      string         `json:"checked_at"`
	DecisionRecord bool           `json:"decision_record,omitempty"`
	Observations   int            `json:"independent_observations"`
	ConflictsWith  []string       `json:"conflicts_with,omitempty"`
	ConflictCount  int            `json:"conflict_count,omitempty"`
	SourceWorktree string         `json:"source_worktree,omitempty"`
	Reasons        []string       `json:"reasons,omitempty"`
	ID             string         `json:"id"`
	Status         string         `json:"status"`
	Applicability  string         `json:"applicability"`
	Checks         []SupportCheck `json:"checks"`
	Gaps           []string       `json:"gaps"`
	GapsTotal      int            `json:"gaps_total"`
	Omitted        int            `json:"omitted_budget"`
	Complete       bool           `json:"complete"`
	Notice         string         `json:"notice"`
	Budget         BudgetInfo     `json:"budget"`
}

// Trim drops excerpts, then checks, then gap texts; gaps_total keeps their count.
func (r *EvidenceResult) Trim() bool {
	switch {
	case len(r.Checks) > 0:
		last := &r.Checks[len(r.Checks)-1]
		if last.Excerpt != nil {
			last.Excerpt = nil
		} else {
			r.Checks = r.Checks[:len(r.Checks)-1]
		}
	case len(r.ConflictsWith) > 0:
		r.ConflictsWith = nil
	case len(r.Gaps) > 0:
		r.Gaps = r.Gaps[:len(r.Gaps)-1]
	case len(r.Reasons) > 0:
		r.Reasons = r.Reasons[:len(r.Reasons)-1]
	default:
		return false
	}
	r.Omitted++
	r.Complete = false
	return true
}

// ClaimInput is one claim to capture.
type ClaimInput struct {
	ValidFrom    string   `json:"valid_from,omitempty" jsonschema:"inclusive RFC 3339 effective start"`
	ReviewDueAt  string   `json:"review_due_at,omitempty" jsonschema:"advisory RFC 3339 review date"`
	Consequences []string `json:"consequences,omitempty" jsonschema:"known consequences of the decision"`
	Kind         string   `json:"kind"`
	Title        string   `json:"title" jsonschema:"the claim in one line, up to 200 bytes"`
	Body         string   `json:"body,omitempty"`
	Rationale    string   `json:"rationale,omitempty" jsonschema:"why, for a decision"`
	Alternatives []string `json:"alternatives,omitempty" jsonschema:"rejected options"`
	TaskID       string   `json:"task_id,omitempty" jsonschema:"task whose resume should include this claim"`
	Status       string   `json:"status,omitempty"`
	Support      []Ref    `json:"support,omitempty" jsonschema:"evidence the claim rests on"`
	Depends      []Ref    `json:"depends,omitempty" jsonschema:"what must stay unchanged for the claim to apply; a claim without it is an unvalidated lead unless a decision sets expires_at"`
	Supersedes   []string `json:"supersedes,omitempty" jsonschema:"IDs of claims this one replaces"`
	Contradicts  []string `json:"contradicts,omitempty" jsonschema:"IDs of claims this one conflicts with"`
	DerivedFrom  []string `json:"derived_from,omitempty" jsonschema:"source claim IDs of a summary"`
	Transform    string   `json:"transform,omitempty"`
	EventTime    string   `json:"event_time,omitempty" jsonschema:"RFC 3339 time of the observation"`
	ExpiresAt    string   `json:"expires_at,omitempty" jsonschema:"RFC 3339; keeps a decision without depends valid until then"`
}

// CaptureRequest is the `capture` operation.
type CaptureRequest struct {
	ExpectedRevisions map[string]int64 `json:"expected_revisions,omitzero" jsonschema:"all superseded claim IDs and their current revisions"`
	RequestID         string           `json:"request_id,omitempty" jsonschema:"optional key for retries of one write, 1 to 128 ASCII letters, digits, dot, colon, dash or underscore"`
	Claims            []ClaimInput     `json:"claims"`
}

// CaptureResult lists the new claim IDs in request order.
type CaptureResult struct {
	Revisions []int64  `json:"revisions"`
	Replayed  bool     `json:"replayed,omitempty"`
	IDs       []string `json:"ids"`
	Durable   bool     `json:"durable"`
}

// UpdateRequest is the `update` operation (dispute or invalidate a claim).
type UpdateRequest struct {
	ExpectedRevision *int64 `json:"expected_revision,omitempty" jsonschema:"claim revision precondition"`
	RequestID        string `json:"request_id,omitempty" jsonschema:"optional key for retries of one write, 1 to 128 ASCII letters, digits, dot, colon, dash or underscore"`
	ID               string `json:"id" jsonschema:"claim ID, or an event or turn ID to invalidate a source"`
	Status           string `json:"status"`
	Reason           string `json:"reason" jsonschema:"required, up to 500 bytes"`
}

// UpdateResult reports the new status and recomputed dependants.
type UpdateResult struct {
	Replayed   bool     `json:"replayed,omitempty"`
	Revision   int64    `json:"revision,omitempty"`
	ID         string   `json:"id"`
	Status     string   `json:"status"`
	Recomputed []string `json:"recomputed"`
}

// Verification records a check run with its exact tested inputs.
type Verification struct {
	Check   string            `json:"check" jsonschema:"command or check name"`
	Outcome string            `json:"outcome"`
	Inputs  VerificationInput `json:"inputs"`
	At      string            `json:"at,omitempty"`
}

// VerificationInput identifies what a check ran against.
type VerificationInput struct {
	Revision string            `json:"revision,omitempty" jsonschema:"commit the check ran against"`
	Files    map[string]string `json:"files,omitempty" jsonschema:"project-relative path to the SHA-256 the check ran against"`
	Epoch    string            `json:"epoch,omitempty" jsonschema:"environment epoch the check ran against"`
}

// Checkpoint is a patch on input and a full snapshot after merge. omitzero
// preserves explicit [] across the client hop while omitting nil (no edit).
type Checkpoint struct {
	Objective    string         `json:"objective,omitempty"`
	Constraints  []string       `json:"constraints,omitzero"`
	Completed    []string       `json:"completed,omitzero"`
	Remaining    []string       `json:"remaining,omitzero"`
	Blockers     []string       `json:"blockers,omitzero"`
	NextAction   string         `json:"next_action,omitempty"`
	WorkingSet   *WorkingSet    `json:"working_set,omitempty" jsonschema:"replace the complete step and references; clear with {clear:true}; changing action or objective clears an omitted set"`
	Decisions    []string       `json:"decisions,omitzero" jsonschema:"claim IDs"`
	Verification []Verification `json:"verification,omitzero" jsonschema:"check results with the inputs they ran against"`
}

// TaskRequest is the `task` operation.
type TaskRequest struct {
	Cursor           string      `json:"cursor,omitempty" jsonschema:"list continuation"`
	Limit            int         `json:"limit,omitempty" jsonschema:"list page size from 1 to 50"`
	MaxBytes         int         `json:"max_bytes,omitempty" jsonschema:"response byte budget for list or resume"`
	RequestID        string      `json:"request_id,omitempty" jsonschema:"optional key for retries of one write, 1 to 128 ASCII letters, digits, dot, colon, dash or underscore"`
	Action           string      `json:"action"`
	TaskID           string      `json:"task_id,omitempty" jsonschema:"required except for create, list and recover"`
	Title            string      `json:"title,omitempty" jsonschema:"create"`
	ProgressRef      string      `json:"progress_ref,omitempty" jsonschema:"create: project-relative progress file that stays authoritative"`
	ExpectedRevision int64       `json:"expected_revision,omitempty" jsonschema:"checkpoint and transition: the task's current revision"`
	To               string      `json:"to,omitempty" jsonschema:"transition: the new state"`
	Reason           string      `json:"reason,omitempty" jsonschema:"transition: required"`
	Checkpoint       *Checkpoint `json:"checkpoint,omitempty" jsonschema:"create and checkpoint: omit to preserve, [] clears a list, non-empty strings replace"`
}

// Task is a task summary.
type Task struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	State       string `json:"state"`
	Revision    int64  `json:"revision"`
	Worktree    string `json:"worktree,omitempty"`
	UpdatedAt   string `json:"updated_at"`
	ProgressRef string `json:"progress_ref,omitempty"`
}

// TaskResult is the `task` result.
type TaskResult struct {
	*Page
	Replayed     bool   `json:"replayed,omitempty"`
	Task         *Task  `json:"task,omitempty"`
	Tasks        []Task `json:"tasks,omitzero"`
	Accepted     *bool  `json:"accepted,omitempty"`
	Durable      bool   `json:"durable"`
	CheckpointID string `json:"checkpoint_id,omitempty"`
}

func (r *TaskResult) Trim() bool {
	return r.Page != nil && dropLast(r.Page, &r.Tasks)
}

// ResumeRequest is the `resume` operation.
type ResumeRequest struct {
	TaskID   string `json:"task_id"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// Line is one entry in the working context.
type Line struct {
	Outcome    string   `json:"outcome,omitempty"`
	Status     string   `json:"status,omitempty"`
	ReasonCode string   `json:"reason_code,omitempty"`
	Section    string   `json:"section"`
	Text       string   `json:"text"`
	Ref        string   `json:"ref,omitempty"`
	State      string   `json:"state,omitempty"`
	Reasons    []string `json:"reasons,omitempty"`
}

// ResumeResult is the freshly built working context of one task.
type ResumeResult struct {
	Truncated  []string       `json:"truncated_headers,omitempty"`
	Scope      ScopeInfo      `json:"scope"`
	Task       Task           `json:"task"`
	NextAction string         `json:"next_action"`
	Authority  string         `json:"authority"`
	Lines      []Line         `json:"lines"`
	Totals     map[string]int `json:"totals"`
	Omitted    int            `json:"omitted_budget"`
	Complete   bool           `json:"complete"`
	Notice     string         `json:"notice"`
	Budget     BudgetInfo     `json:"budget"`
}

// Trim drops the lowest-priority line, then shortens the free-text header
// fields; totals keep every section's existence visible.
func (r *ResumeResult) Trim() bool {
	const keep, ellipsis = 96, "…"
	shorten := func(s *string, field string) bool {
		if len(*s) <= keep+len(ellipsis) {
			return false
		}
		*s, _ = Truncate(*s, keep)
		*s += ellipsis
		r.Truncated = append(r.Truncated, field)
		return true
	}
	switch {
	case len(r.Lines) > 0:
		r.Lines = r.Lines[:len(r.Lines)-1]
	case shorten(&r.NextAction, "next_action"), shorten(&r.Authority, "authority"), shorten(&r.Task.Title, "task.title"):
	default:
		return false
	}
	r.Omitted++
	r.Complete = false
	return true
}

// StatusRequest is the `status` operation.
type StatusRequest struct {
	MaxBytes int  `json:"max_bytes,omitempty"`
	Detail   bool `json:"detail,omitempty" jsonschema:"include zero counters"`
}

// AdminRequest covers the owner-facing operations.
type AdminRequest struct {
	Path       string `json:"path,omitempty"`
	Name       string `json:"name,omitempty"`
	WorktreeOf string `json:"worktree_of,omitempty"`
	Project    string `json:"project,omitempty"`
	ClaimID    string `json:"claim_id,omitempty"`
	ToProject  string `json:"to_project,omitempty"`
	ToSpace    string `json:"to_space,omitempty"`
	ShareID    string `json:"share_id,omitempty"`
	Selector   string `json:"selector,omitempty"`
	Target     string `json:"target,omitempty"`
	Confirm    string `json:"confirm,omitempty"`
	Out        string `json:"out,omitempty"`
	// Map assigns existing worktree IDs to canonical checkout paths.
	Map                  []RootMapping `json:"map,omitempty"`
	AcceptIdentityChange bool          `json:"accept_identity_change,omitempty"`
}

// RootMapping is one proposed location of a registered worktree.
type RootMapping struct {
	Worktree string `json:"worktree"`
	Path     string `json:"path"`
}
