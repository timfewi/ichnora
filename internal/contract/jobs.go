package contract

import (
	"math"
	"regexp"
	"strings"

	"github.com/timfewi/ichnora/internal/policy"
)

const MaxJobs = 32
const MaxWatches = 16

var JobName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}$`)

type JobsRequest struct {
	Running  bool   `json:"running,omitempty" jsonschema:"only running jobs"`
	Name     string `json:"name,omitempty" jsonschema:"select a job by name"`
	ID       string `json:"id,omitempty" jsonschema:"inspect one execution including inputs and check details"`
	TaskID   string `json:"task_id,omitempty"`
	Cursor   string `json:"cursor,omitempty" jsonschema:"changes after a complete jobs snapshot"`
	Wait     bool   `json:"wait,omitempty" jsonschema:"wait for id or latest named execution to finish"`
	Next     bool   `json:"next,omitempty" jsonschema:"with wait and name, require a start after cursor or now"`
	Timeout  int    `json:"timeout,omitempty" jsonschema:"wait seconds from 0 to 15"`
	MaxBytes int    `json:"max_bytes,omitempty"`
}

// TrackRequest is a capture-only socket operation. No argv or output fields.
type TrackRequest struct {
	Profile     string       `json:"profile,omitempty"`
	Action      string       `json:"action"`
	Name        string       `json:"name,omitempty"`
	Path        string       `json:"path,omitempty"`
	Kind        string       `json:"kind,omitempty"`
	TaskID      string       `json:"task_id,omitempty"`
	On          []string     `json:"on,omitempty"`
	ID          string       `json:"id,omitempty"`
	Token       string       `json:"token,omitempty"`
	Exit        *int         `json:"exit,omitempty"`
	Interrupted bool         `json:"interrupted,omitempty"`
	Duration    int64        `json:"duration_ms,omitempty"`
	Report      *CheckReport `json:"report,omitempty"`
	// Record keeps a recovery marker for a task-bound start. Event names one
	// intended start and is accepted once per task.
	Record           bool   `json:"record,omitempty"`
	Event            string `json:"event,omitempty"`
	ExpectedRevision int64  `json:"expected_revision,omitempty"`
}

type TrackReceipt struct {
	ID    string `json:"id,omitempty"`
	Token string `json:"token,omitempty"`
	Watch *Watch `json:"watch,omitempty"`
}

type CheckReport struct {
	Status string        `json:"status"`
	Checks []CheckResult `json:"checks,omitempty"`
}

type CheckResult struct {
	Name    string   `json:"name"`
	Status  string   `json:"status"`
	Seconds *float64 `json:"duration_seconds,omitempty"`
	Code    *int     `json:"returncode,omitempty"`
}

func (r *CheckReport) Valid() bool {
	if r == nil {
		return true
	}
	valid := func(s string) bool { return s == "passed" || s == "failed" || s == "blocked" }
	if len(r.Checks) > 64 || !valid(r.Status) && !(r.Status == "unavailable" && len(r.Checks) == 0) {
		return false
	}
	for _, v := range r.Checks {
		if !JobName.MatchString(v.Name) || !valid(v.Status) && v.Status != "not applicable" || v.Seconds != nil && *v.Seconds < 0 {
			return false
		}
	}
	return true
}

// SupportsPass rejects a claimed pass with no applicable checks or a
// contradictory item. The runner still owns its full verdict policy.
func (r CheckReport) SupportsPass() bool {
	passed := false
	for _, check := range r.Checks {
		switch check.Status {
		case "passed":
			if check.Code != nil && *check.Code != 0 {
				return false
			}
			passed = true
		case "not applicable":
			continue
		default:
			return false
		}
	}
	return passed
}

type Watch struct {
	Automatic bool   `json:"automatic,omitempty"`
	Name      string `json:"name"`
	Path      string `json:"path"`
	Kind      string `json:"kind"`
	policy.Reading
	Seq int64 `json:"seq"`
}

type Job struct {
	Recovery      string       `json:"interruption,omitempty"`
	Profile       string       `json:"profile,omitempty"`
	ID            string       `json:"id"`
	Name          string       `json:"name"`
	TaskID        string       `json:"task_id,omitempty"`
	Started       string       `json:"started_at"`
	Finished      string       `json:"finished_at,omitempty"`
	Duration      *int64       `json:"duration_ms,omitempty"`
	State         string       `json:"state"`
	Exit          *int         `json:"exit_code,omitempty"`
	Applicability string       `json:"applicability"`
	Coverage      string       `json:"coverage"`
	InvalidatedBy string       `json:"invalidated_by,omitempty"`
	Reason        string       `json:"reason,omitempty"`
	Inputs        []Watch      `json:"inputs,omitempty"`
	Report        *CheckReport `json:"project_check,omitempty"`
	Seq           int64        `json:"seq"`
}

type JobsResult struct {
	Scope    ScopeInfo `json:"scope"`
	Jobs     []Job     `json:"jobs"`
	Watches  []Watch   `json:"watches,omitempty"`
	Cursor   string    `json:"cursor,omitempty"`
	TimedOut bool      `json:"timed_out,omitempty"`
	Omitted  int       `json:"omitted_budget,omitempty"`
	Notice   string    `json:"notice"`
}

// NeedsAttention is shared by ranking and budget trimming.
func (j Job) NeedsAttention() bool {
	return j.State == "failed" || j.State == "interrupted" || j.Applicability == "stale"
}

// The two lists are each in priority order. Protect unhealthy watches
// alongside job warnings. A partial response must not advance a cursor.
func (r *JobsResult) Trim() bool {
	jobs, watches := len(r.Jobs), len(r.Watches)
	if jobs+watches <= 1 {
		return false
	}
	if watches > 0 && (jobs == 0 || r.Watches[watches-1].Status == "ok" || r.Jobs[jobs-1].NeedsAttention()) {
		r.Watches = r.Watches[:watches-1]
	} else {
		r.Jobs = r.Jobs[:jobs-1]
	}
	r.Cursor = ""
	r.Omitted++
	return true
}

// Private fields never enter projections.
type Execution struct {
	InputIssue string `json:",omitempty"`
	Job        Job
	StartSeq   int64
	TokenHash  string
	Lease      int64
	Epoch      string
}

type ExecutionState struct {
	Seq          int64
	Floor        int64
	EvictedStart int64
	Watches      []Watch
	Runs         []Execution
}

func (w Watch) validAt(seq int64) bool {
	if !JobName.MatchString(w.Name) || !policy.ValidWatch(w.Path, w.Kind) || w.Seq <= 0 || w.Seq > seq {
		return false
	}
	switch w.Status {
	case "ok":
		digest, ok := strings.CutPrefix(w.Fingerprint, w.Kind+"/v1:")
		return ok && isDigest(digest) && w.Bytes >= 0
	case "missing", "changing", "too_large", "unavailable", "denied", "unsupported", "scan_limit":
		return w.Fingerprint == "" && w.Bytes == 0
	default:
		return false
	}
}

func (j Job) validLifecycle() bool {
	if StoredTime(j.Started) != nil || !j.Report.Valid() || j.Duration != nil && *j.Duration < 0 ||
		j.Exit != nil && (*j.Exit < 0 || *j.Exit > 255) {
		return false
	}
	if j.State == "running" {
		return j.Finished == "" && j.Exit == nil && j.Duration == nil && j.Recovery == "" && j.Report == nil
	}
	if StoredTime(j.Finished) != nil {
		return false
	}
	switch j.State {
	case "passed", "failed":
		return j.Recovery == "" && j.Duration != nil && j.Exit != nil && (j.State == "passed") == (*j.Exit == 0)
	case "interrupted":
		switch j.Recovery {
		case "restored", "lease_expired", "wrapper_exited":
			return j.Duration == nil && j.Exit == nil && j.Report == nil
		case "signal":
			return j.Duration != nil && j.Exit != nil
		case "launch_failed":
			return j.Duration != nil && j.Exit == nil
		}
	}
	return false
}

func (x Execution) validInputs() bool {
	j := x.Job
	if len(j.Inputs) > MaxWatches || j.Applicability != "" || j.Profile != "" && j.Profile != "fast" && j.Profile != "full" {
		return false
	}
	if j.Coverage != "unknown" && (j.Coverage != "declared_only" || len(j.Inputs) == 0) {
		return false
	}
	if x.InputIssue != "" && (j.Profile == "" || j.Coverage != "unknown" || !JobName.MatchString(x.InputIssue)) {
		return false
	}
	if (j.InvalidatedBy == "") != (j.Reason == "") {
		return false
	}
	found := j.InvalidatedBy == ""
	for _, w := range j.Inputs {
		if !w.validAt(x.StartSeq) || w.Kind == "progress" || w.Status != "ok" {
			return false
		}
		if w.Automatic && w.Path == j.InvalidatedBy || !w.Automatic && w.Name == j.InvalidatedBy {
			found = true
		}
	}
	return found
}

// StoredExecutions validates both live reads and staged backups. Runs must
// remain in start order for next waits, eviction and task handoffs.
func StoredExecutions(raw string) (ExecutionState, error) {
	bad := InvalidStoredData()
	if len(raw) > 2<<20 {
		return ExecutionState{}, bad
	}
	// A scan may update each watch, expire and invalidate every run, and
	// still need two sequence numbers for eviction and a new start.
	const maxAdvance = MaxWatches + 2*MaxJobs + 2
	b, err := DecodeStoredObject[ExecutionState](raw)
	if err != nil || b.Seq < 1 || b.Seq > math.MaxInt64-maxAdvance || b.Floor < 0 || b.Floor > b.Seq ||
		b.EvictedStart < 0 || b.EvictedStart > b.Floor || len(b.Runs) > MaxJobs || len(b.Watches) > MaxWatches {
		return b, bad
	}
	names := map[string]bool{}
	for _, w := range b.Watches {
		if w.Automatic || !w.validAt(b.Seq) || names[w.Name] {
			return b, bad
		}
		names[w.Name] = true
	}
	ids := map[string]bool{}
	var previous int64
	for _, x := range b.Runs {
		j := x.Job
		if !JobName.MatchString(j.Name) || !strings.HasPrefix(j.ID, "run_") || !JobName.MatchString(j.ID) || ids[j.ID] || len(j.TaskID) > 64 {
			return b, bad
		}
		if !isDigest(x.TokenHash) || x.Lease <= 0 || x.StartSeq <= previous || x.StartSeq > j.Seq || j.Seq > b.Seq ||
			!j.validLifecycle() || !x.validInputs() {
			return b, bad
		}
		ids[j.ID] = true
		previous = x.StartSeq
	}
	return b, nil
}
