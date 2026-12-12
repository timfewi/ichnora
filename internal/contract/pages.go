package contract

// Page describes one ordered slice of a scoped result. Its cursor builder
// can be called again after the encoder removes whole entries.
type Page struct {
	Total         int        `json:"total"`
	Complete      bool       `json:"complete"`
	OmittedBudget int        `json:"omitted_budget"`
	OmittedPage   int        `json:"omitted_page"`
	NextCursor    string     `json:"next_cursor,omitempty"`
	MinBytes      int        `json:"min_bytes,omitempty"`
	Budget        BudgetInfo `json:"budget"`

	Start  int              `json:"-"`
	Cursor func(int) string `json:"-"`
}

func (p *Page) SetLength(n int) {
	p.NextCursor = ""
	p.OmittedPage = p.Total - p.Start - n - p.OmittedBudget
	p.Complete = p.Start+n == p.Total
	if !p.Complete && n > 0 {
		p.NextCursor = p.Cursor(p.Start + n)
	}
}

func dropLast[T any](p *Page, items *[]T) bool {
	n := len(*items)
	if n == 0 {
		return false
	}
	*items = (*items)[:n-1]
	p.OmittedBudget++
	p.SetLength(n - 1)
	return true
}

func (p *Page) retrySize(size int) {
	if p.Total-p.Start-p.OmittedPage-p.OmittedBudget == 1 {
		p.MinBytes = retryBytes(size, p.Budget.MaxBytes)
	}
}

type TimelineRequest struct {
	KnownAt  string `json:"known_at,omitempty" jsonschema:"RFC 3339 inclusive recording cutoff for a decision"`
	ValidAt  string `json:"valid_at,omitempty" jsonschema:"RFC 3339 effective time of a decision"`
	ID       string `json:"id" jsonschema:"decision or task ID"`
	Cursor   string `json:"cursor,omitempty"`
	Limit    int    `json:"limit,omitempty" jsonschema:"1 to 50 entries per page"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// DecisionDetail is included on creation or at the migration baseline.
type DecisionDetail struct {
	ValidFrom      string        `json:"valid_from,omitempty"`
	ReviewDueAt    string        `json:"review_due_at,omitempty"`
	Title          string        `json:"title"`
	Body           string        `json:"body,omitempty"`
	Rationale      string        `json:"rationale,omitempty"`
	Alternatives   []string      `json:"alternatives,omitempty"`
	Consequences   []string      `json:"consequences,omitempty"`
	Predecessors   []string      `json:"predecessors,omitempty"`
	Replacements   []string      `json:"replacements,omitempty"`
	Conflicts      []string      `json:"conflicts,omitempty"`
	Premises       []string      `json:"premises,omitempty"`
	Attempts       []AttemptLink `json:"attempts,omitempty"`
	LinksTruncated bool          `json:"links_truncated,omitempty"`
	EventTime      string        `json:"event_time,omitempty"`
	CreatedAt      string        `json:"created_at,omitempty"`
	ExpiresAt      string        `json:"expires_at,omitempty"`
}

type AttemptLink struct {
	Ref        string `json:"ref"`
	ObservedAt string `json:"observed_at"`
	Evidence   string `json:"evidence"`
	Digest     string `json:"sha256"`
	Worktree   string `json:"worktree"`
	Prediction string `json:"prediction"`
	Outcome    string `json:"outcome"`
	Truncated  bool   `json:"truncated,omitempty"`
}

type TimelineEntry struct {
	ID         string          `json:"id"`
	Revision   int64           `json:"revision,omitempty"`
	Sequence   int64           `json:"sequence,omitempty"`
	Position   int64           `json:"position,omitempty"`
	RecordedAt string          `json:"recorded_at,omitempty"`
	Action     string          `json:"action"`
	Previous   string          `json:"previous_status,omitempty"`
	Status     string          `json:"status,omitempty"`
	Reason     string          `json:"reason,omitempty"`
	RelatedID  string          `json:"related_id,omitempty"`
	Incomplete bool            `json:"incomplete,omitempty"`
	Decision   *DecisionDetail `json:"decision,omitempty"`
}

// An assertion is a statement about applicability at declared times. Its
// presence provides no historical checkout or deployment validation.
type Assertion struct {
	ID       string `json:"id"`
	Title    string `json:"title"`
	Status   string `json:"status"`
	Validity string `json:"validity"`
	Conflict bool   `json:"conflict,omitempty"`
}

type TimelineResult struct {
	KnownAt           string      `json:"known_at,omitempty"`
	ValidAt           string      `json:"valid_at,omitempty"`
	Assertions        []Assertion `json:"assertions,omitempty"`
	AssertionsOmitted int         `json:"assertions_omitted,omitempty"`
	Page
	ID              string          `json:"id"`
	Entries         []TimelineEntry `json:"entries"`
	HistoryComplete bool            `json:"history_complete"`
	Verification    string          `json:"verification"`
	Shared          bool            `json:"shared,omitempty"`
	Notice          string          `json:"notice"`
}

// Keep a usable retry size for one entry *with* its assertions. If a
// smaller budget fits just the entry, make the lost assertions explicit.
func (r *TimelineResult) retrySize(size int) {
	if len(r.Entries) == 1 && r.MinBytes == 0 {
		r.MinBytes = retryBytes(size, r.Budget.MaxBytes)
	}
}

func (r *TimelineResult) Trim() bool {
	if len(r.Entries) <= 1 && len(r.Assertions) > 0 {
		r.Assertions = r.Assertions[:len(r.Assertions)-1]
		r.AssertionsOmitted++
		r.Complete = false
		return true
	}
	return dropLast(&r.Page, &r.Entries)
}
