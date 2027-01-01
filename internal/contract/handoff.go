package contract

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
)

// A handoff names work without describing it. Every value in it is a hint
// that the receiving checkout has to confirm.
const (
	HandoffFormat     = "ichnora-handoff/1"
	MaxHandoffEntries = 8
	MaxHandoffBytes   = 16 << 10
)

type Handoff struct {
	Format string `json:"format"`
	// Verified is always false. A reader rejects any other value.
	Verified bool           `json:"verified"`
	Entries  []HandoffEntry `json:"entries"`
	// MissingRoles are dependencies without an entry in this document.
	MissingRoles []string `json:"missing_roles,omitempty"`
}

type HandoffEntry struct {
	Role       string   `json:"role"`
	ProjectID  string   `json:"project_id"`
	WorktreeID string   `json:"worktree_id"`
	TaskID     string   `json:"task_id"`
	Revision   int64    `json:"revision"`
	Status     string   `json:"status"`
	DependsOn  []string `json:"depends_on,omitempty"`
	ExportedAt string   `json:"exported_at"`
}

// HandoffCheck compares the entries of the calling worktree with its tasks.
type HandoffCheck struct {
	Scope     ScopeInfo       `json:"scope"`
	Entries   []HandoffStatus `json:"entries"`
	Elsewhere int             `json:"entries_elsewhere"`
	Notice    string          `json:"notice"`
}

type HandoffStatus struct {
	Role      string   `json:"role"`
	TaskID    string   `json:"task_id"`
	Result    string   `json:"result"`
	Exported  int64    `json:"exported_revision"`
	Revision  int64    `json:"revision,omitempty"`
	Recovery  string   `json:"recovery_status,omitempty"`
	Attention []string `json:"attention,omitempty"`
	DependsOn []string `json:"unverified_dependencies,omitempty"`
}

var (
	handoffRole = regexp.MustCompile(`^[a-z][a-z0-9-]{0,31}$`)
	handoffID   = regexp.MustCompile(`^(prj|wt|tsk)_[a-f0-9]{24}$`)
)

func ValidHandoffRole(role string) bool { return handoffRole.MatchString(role) }

// HandoffTaskStatus reduces a task state to what a manager needs.
func HandoffTaskStatus(state string) string {
	switch state {
	case "completed", "cancelled":
		return "closed"
	case "blocked":
		return "blocked"
	default:
		return "active"
	}
}

func (e HandoffEntry) valid() bool {
	id := func(prefix, s string) bool { return handoffID.MatchString(s) && strings.HasPrefix(s, prefix) }
	at, err := time.Parse(time.RFC3339, e.ExportedAt)
	if err != nil || at.UTC().Format(time.RFC3339) != e.ExportedAt || !ValidHandoffRole(e.Role) || e.Revision < 1 ||
		!id("prj_", e.ProjectID) || !id("wt_", e.WorktreeID) || !id("tsk_", e.TaskID) ||
		e.Status != "active" && e.Status != "blocked" && e.Status != "closed" || len(e.DependsOn) >= MaxHandoffEntries {
		return false
	}
	for i, role := range e.DependsOn {
		if !ValidHandoffRole(role) || role == e.Role || slices.Contains(e.DependsOn[:i], role) {
			return false
		}
	}
	return true
}

// NewHandoff orders and validates entries. A role and a task can each occur
// only once. No entry silently replaces another.
func NewHandoff(entries []HandoffEntry) (Handoff, error) {
	h := Handoff{Format: HandoffFormat, Entries: slices.Clone(entries)}
	if len(entries) == 0 || len(entries) > MaxHandoffEntries {
		return h, Errf(CodeInvalid, "a handoff holds 1 to %d entries", MaxHandoffEntries)
	}
	roles, tasks := map[string]bool{}, map[string]bool{}
	for _, e := range entries {
		if !e.valid() {
			return h, Errf(CodeInvalid, "invalid handoff entry")
		}
		if roles[e.Role] {
			return h, Errf(CodeConflict, "role %s occurs more than once", e.Role)
		}
		if tasks[e.TaskID] {
			return h, Errf(CodeConflict, "task %s occurs more than once", e.TaskID)
		}
		roles[e.Role], tasks[e.TaskID] = true, true
	}
	for _, e := range entries {
		for _, role := range e.DependsOn {
			if !roles[role] && !slices.Contains(h.MissingRoles, role) {
				h.MissingRoles = append(h.MissingRoles, role)
			}
		}
	}
	slices.Sort(h.MissingRoles)
	slices.SortFunc(h.Entries, func(a, b HandoffEntry) int { return strings.Compare(a.Role, b.Role) })
	return h, nil
}

// DecodeHandoff accepts exactly what NewHandoff produces, apart from white
// space. This also excludes null, omitted and differently cased fields.
func DecodeHandoff(data []byte) (Handoff, error) {
	var h Handoff
	if len(data) > MaxHandoffBytes {
		return h, Errf(CodeInvalid, "handoff exceeds %d bytes", MaxHandoffBytes)
	}
	if err := Decode(bytes.NewReader(data), &h); err != nil {
		return h, Errf(CodeInvalid, "handoff is not one JSON object with known, unique fields")
	}
	if h.Format != HandoffFormat {
		return h, Errf(CodeInvalid, "unsupported handoff format")
	}
	h, err := NewHandoff(h.Entries)
	if err != nil {
		return h, err
	}
	var got bytes.Buffer
	want, err := json.Marshal(h)
	if err := errors.Join(err, json.Compact(&got, data)); err != nil {
		return h, err
	}
	if !bytes.Equal(got.Bytes(), want) {
		return h, Errf(CodeInvalid, "handoff is not in the form written by ichnora")
	}
	return h, nil
}

// CompareHandoffRequest selects one entry from a private export.
type CompareHandoffRequest struct {
	Entry    HandoffEntry `json:"entry"`
	MaxBytes int          `json:"max_bytes,omitempty"`
}

// HandoffComparison separates task progress from applicability in this checkout.
type HandoffComparison struct {
	*ResumeResult
	Role       string        `json:"role"`
	Exported   int64         `json:"exported_revision"`
	Comparison string        `json:"comparison"`
	Checkpoint CheckpointRef `json:"checkpoint"`
	Evidence   string        `json:"evidence"`
	Attention  []string      `json:"attention"`
	DependsOn  []string      `json:"unverified_dependencies,omitempty"`
}

func (e HandoffEntry) Compare(t Task) string {
	switch {
	case t.Revision < e.Revision:
		return "regressed"
	case HandoffTaskStatus(t.State) == "closed":
		return "closed"
	case t.Revision > e.Revision || HandoffTaskStatus(t.State) != e.Status:
		return "changed"
	default:
		return "current"
	}
}
