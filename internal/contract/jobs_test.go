package contract

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/policy"
)

func TestStoredExecutionValidation(t *testing.T) {
	stamp := time.Unix(1, 0).UTC().Format(TimeFormat)
	digest := strings.Repeat("b", 64)
	input := Watch{Name: "source", Path: "src", Kind: "tree", Seq: 1, Reading: policy.Reading{Status: "ok", Fingerprint: "tree/v1:" + digest}}
	zero := 0
	duration := int64(4)
	makeRun := func() ExecutionState {
		j := Job{ID: "run_example", Name: "verify", Started: stamp, Finished: stamp, Exit: &zero, Duration: &duration,
			Inputs: []Watch{input}, Coverage: "declared_only", State: "passed", Seq: 3}
		return ExecutionState{Seq: 3, Watches: []Watch{input}, Runs: []Execution{{Job: j, StartSeq: 2, TokenHash: digest, Lease: 42, Epoch: "fixture"}}}
	}
	read := func(b ExecutionState) error {
		t.Helper()
		raw, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		_, err = StoredExecutions(string(raw))
		return err
	}
	if err := read(makeRun()); err != nil {
		t.Fatal(err)
	}
	for name, damage := range map[string]func(*Job){
		"live_exit":                    func(j *Job) { j.State = "running" },
		"recovered_exit":               func(j *Job) { j.State = "interrupted"; j.Recovery = "wrapper_exited" },
		"failure_without_failure_code": func(j *Job) { j.State = "failed" },
		"cached_verdict":               func(j *Job) { j.Applicability = "current" },
		"absent_input":                 func(j *Job) { j.Inputs = nil },
		"progress":                     func(j *Job) { j.Inputs[0].Kind = "progress"; j.Inputs[0].Fingerprint = "progress/v1:" + digest },
		"newer_input":                  func(j *Job) { j.Inputs[0].Seq = 3 },
		"bad_digest":                   func(j *Job) { j.Inputs[0].Fingerprint = "tree/v1:invalid" },
		"outside":                      func(j *Job) { j.Inputs[0].Path = "../outside" },
		"unknown_invalidator":          func(j *Job) { j.InvalidatedBy = "other"; j.Reason = "changed" },
	} {
		t.Run(name, func(t *testing.T) {
			b := makeRun()
			damage(&b.Runs[0].Job)
			if err := read(b); err == nil {
				t.Fatal("damaged execution accepted")
			}
		})
	}
	b := makeRun()
	duplicate := b.Runs[0]
	duplicate.Job.ID = "run_second"
	b.Runs = append(b.Runs, duplicate)
	if err := read(b); err == nil {
		t.Fatal("ambiguous start order accepted")
	}
}

func TestExecutionBudgetPreservesWarnings(t *testing.T) {
	r := JobsResult{Cursor: "complete", Jobs: []Job{{State: "failed"}, {State: "passed", Applicability: "current"}},
		Watches: []Watch{{Reading: policy.Reading{Status: "missing"}}, {Reading: policy.Reading{Status: "ok"}}}}
	if !r.Trim() || r.Cursor != "" || !r.Trim() || len(r.Watches) != 1 || r.Watches[0].Status != "missing" ||
		len(r.Jobs) != 1 || r.Jobs[0].State != "failed" || r.Omitted != 2 {
		t.Fatal(r)
	}
	if !r.Trim() || r.Trim() || len(r.Jobs) != 1 {
		t.Fatal("the last warning requires a larger budget")
	}
}
