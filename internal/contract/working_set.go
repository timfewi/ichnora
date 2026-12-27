package contract

import (
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type WorkingSet struct {
	Clear    bool          `json:"clear,omitempty"`
	Step     string        `json:"step,omitempty"`
	Required []Requirement `json:"required,omitzero"`
	Optional []Requirement `json:"optional,omitzero"`
}

type Requirement struct {
	ID       string `json:"id"`
	Fidelity string `json:"fidelity" jsonschema:"exact requires a local path and inclusive lines; claim requires claim_id"`
	Path     string `json:"path,omitempty"`
	Start    int    `json:"start,omitempty"`
	End      int    `json:"end,omitempty"`
	SHA256   string `json:"sha256,omitempty" jsonschema:"optional whole-file precondition measured by the service"`
	ClaimID  string `json:"claim_id,omitempty"`
}

var (
	workingKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,47}$`)
	claimKey   = regexp.MustCompile(`clm_[a-f0-9]{24}`)
)

func ValidWorkingKey(s string) bool {
	return workingKey.MatchString(s) && !claimKey.MatchString(s)
}

func (w *WorkingSet) References() []Requirement {
	if w == nil {
		return nil
	}
	return slices.Concat(w.Required, w.Optional)
}

func (w *WorkingSet) Validate(stored bool) error {
	if w == nil {
		return nil
	}
	if w.Clear && !stored && w.Step == "" && w.Required == nil && w.Optional == nil {
		return nil
	}
	if w.Clear || !ValidWorkingKey(w.Step) || len(w.Required) == 0 || len(w.Required)+len(w.Optional) > 16 {
		return Errf(CodeInvalid, "working_set requires a short step, at least one requirement and at most 16 references")
	}
	ids := map[string]bool{}
	sources := map[Requirement]bool{}
	digests := map[string]string{}
	for _, ref := range w.References() {
		if !ValidWorkingKey(ref.ID) || ids[ref.ID] {
			return Errf(CodeInvalid, "working_set IDs must be unique short identifiers")
		}
		ids[ref.ID] = true
		switch ref.Fidelity {
		case "exact":
			if ref.ClaimID != "" || len(ref.Path) > 512 || !filepath.IsLocal(ref.Path) || filepath.Clean(ref.Path) != ref.Path || ref.Path == "." || strings.ContainsRune(ref.Path, 0) || claimKey.MatchString(ref.Path) || ref.Start < 1 || ref.End < ref.Start || ref.End > 1<<20 {
				return Errf(CodeInvalid, "exact requires a clean local path and valid inclusive lines")
			}
			if stored || ref.SHA256 != "" {
				if !isDigest(ref.SHA256) || digests[ref.Path] != "" && digests[ref.Path] != ref.SHA256 {
					return Errf(CodeInvalid, "invalid or inconsistent working_set digest")
				}
				digests[ref.Path] = ref.SHA256
			}
		case "claim":
			if len(ref.ClaimID) != 28 || !claimKey.MatchString(ref.ClaimID) || ref.Path != "" || ref.Start != 0 || ref.End != 0 || ref.SHA256 != "" {
				return Errf(CodeInvalid, "claim requires only a claim_id")
			}
		default:
			return Errf(CodeInvalid, "fidelity must be exact or claim")
		}
		ref.ID, ref.SHA256 = "", ""
		if sources[ref] {
			return Errf(CodeInvalid, "duplicate working_set source")
		}
		sources[ref] = true
	}
	return nil
}

type PacketInputs struct {
	Observations []Observation `json:"observations,omitempty" jsonschema:"up to 12 ordered observations for this task and step"`
	Proposal     *Proposal     `json:"proposal,omitempty" jsonschema:"optional ID ordering from a current shortlist"`
}

type Observation struct {
	TaskID   string            `json:"task_id"`
	Step     string            `json:"step"`
	Visible  []string          `json:"visible"`
	Versions map[string]string `json:"versions,omitempty" jsonschema:"requirement ID to observed evidence version"`
	Progress string            `json:"progress,omitempty" jsonschema:"stable completed subgoal marker, not a read count or revision"`
}

type Diagnosis struct {
	State         string   `json:"state"`
	Missing       []string `json:"missing"`
	StalledRounds int      `json:"stalled_rounds"`
}

type Proposal struct {
	Snapshot string   `json:"snapshot"`
	IDs      []string `json:"ids"`
}

type Candidate struct {
	ID          string `json:"id"`
	Description string `json:"description"`
}

type Shortlist struct {
	TaskID     string      `json:"task_id"`
	Revision   int64       `json:"revision"`
	Step       string      `json:"step"`
	Snapshot   string      `json:"snapshot"`
	Objective  string      `json:"objective"`
	NextAction string      `json:"next_action"`
	Items      []Candidate `json:"items"`
	Notice     string      `json:"notice"`
}

type Packet struct {
	TaskID             string     `json:"task_id"`
	Revision           int64      `json:"revision"`
	CheckpointRevision int64      `json:"checkpoint_revision"`
	Step               string     `json:"step,omitempty"`
	State              string     `json:"state"`
	Status             string     `json:"status"`
	Objective          string     `json:"objective,omitempty"`
	NextAction         string     `json:"next_action,omitempty"`
	ProgressFile       string     `json:"authoritative_progress_file,omitempty"`
	ProgressState      string     `json:"progress_state,omitempty"`
	Constraints        []string   `json:"constraints,omitempty"`
	Blockers           []string   `json:"blockers,omitempty"`
	Conflicts          []Line     `json:"conflicts,omitempty"`
	Required           []string   `json:"required"`
	Covered            []string   `json:"covered"`
	Missing            []string   `json:"missing,omitempty"`
	Stale              []string   `json:"stale,omitempty"`
	Omitted            []string   `json:"omitted,omitempty"`
	Data               []Material `json:"data,omitempty"`
	Diagnosis          *Diagnosis `json:"diagnosis,omitempty"`
	Recommendation     string     `json:"recommendation,omitempty"`
	Bytes              int        `json:"bytes"`
	MinBytes           int        `json:"min_bytes,omitempty"`
	Gap                int        `json:"gap,omitempty"`
	Notice             string     `json:"notice"`
}

type Span struct {
	ID    string `json:"id"`
	Start int    `json:"start"`
	End   int    `json:"end"`
}

type Material struct {
	Path          string   `json:"path,omitempty"`
	Spans         []Span   `json:"spans,omitempty"`
	ID            string   `json:"id,omitempty"`
	ClaimID       string   `json:"claim_id,omitempty"`
	Status        string   `json:"status,omitempty"`
	Applicability string   `json:"applicability,omitempty"`
	Links         []string `json:"links,omitempty"`
	Version       string   `json:"version"`
	Text          string   `json:"text"`
}
