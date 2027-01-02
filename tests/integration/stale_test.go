package integration

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func checkpointJSON(t *testing.T, cp contract.Checkpoint) string {
	t.Helper()
	b, _ := json.Marshal(cp)
	return string(b)
}

func (e *testEnv) taskRevision(dir, id string) int64 {
	e.t.Helper()
	r := e.must(dir, "", "read", id)
	var rd contract.ReadResult
	r.into(e.t, &rd)
	var data struct {
		Task contract.Task `json:"task"`
	}
	if len(rd.Records) != 1 || json.Unmarshal(rd.Records[0].Data, &data) != nil {
		e.t.Fatalf("task not readable: %s", r.Raw)
	}
	return data.Task.Revision
}

func resumeLines(t *testing.T, raw json.RawMessage) (contract.ResumeResult, map[string][]contract.Line) {
	t.Helper()
	var res contract.ResumeResult
	if err := json.Unmarshal(raw, &res); err != nil {
		t.Fatal(err)
	}
	by := map[string][]contract.Line{}
	for _, l := range res.Lines {
		by[l.Section] = append(by[l.Section], l)
	}
	return res, by
}

// Decision A is superseded by B, the task completes and the tested source
// changes. Restart, stored child conclusions and conflicting checkpoints must
// not resurrect A, the TODO or the old check.
func TestStaleContextAcrossExplicitResume(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	cache := filepath.Join(e.alpha, "parser", "cache.go")
	digest := sha(t, cache)

	a := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Use time-based cache expiry",
		Body: "Expire parser cache entries after five minutes."})[0]
	r := e.must(e.alpha, checkpointJSON(t, contract.Checkpoint{Objective: "Stop stale parser cache reuse",
		Remaining: []string{"TODO: implement time-based expiry"}, NextAction: "implement expiry", Decisions: []string{a},
		Verification: []contract.Verification{{Check: "go test ./parser", Outcome: "passed",
			Inputs: contract.VerificationInput{Files: map[string]string{"parser/cache.go": digest}}}}}),
		"task", "create", "--title", "Parser cache staleness", "--checkpoint-stdin")
	var created contract.TaskResult
	r.into(t, &created)
	task := created.Task.ID
	b := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Key the parser cache by source digest",
		Body: "Digest keys replace time-based expiry.", TaskID: task, Supersedes: []string{a}})[0]
	rev := e.taskRevision(e.alpha, task)
	e.must(e.alpha, checkpointJSON(t, contract.Checkpoint{Remaining: []string{}, Completed: []string{"digest-keyed cache"},
		Decisions: []string{b}, NextAction: "none"}), "task", "checkpoint", task, "--expected-revision", itoaT(rev), "--checkpoint-stdin")
	// A conflicting writer still holding the old revision is rejected.
	r = e.cli(e.alpha, checkpointJSON(t, contract.Checkpoint{Remaining: []string{"TODO: implement time-based expiry"}}),
		"task", "checkpoint", task, "--expected-revision", itoaT(rev), "--checkpoint-stdin")
	if r.errCode() != contract.CodeConflict || r.Code != 5 || r.Error.CurrentRevision != rev+1 {
		t.Fatalf("stale checkpoint must conflict with the current revision: %s", r.Raw)
	}
	rev = e.taskRevision(e.alpha, task)
	e.must(e.alpha, "", "task", "transition", task, "--to", "completed", "--expected-revision", itoaT(rev), "--reason", "digest keys shipped")
	// The tested source changes after the check ran.
	writeFile(t, cache, "package parser\n\n// Cache keys include the source digest and version.\nfunc Key() string { return \"v2\" }\n")

	assertStale := func(label string, res contract.ResumeResult, by map[string][]contract.Line) {
		t.Helper()
		if res.Task.State != "completed" || res.NextAction != "" || len(by["remaining"]) != 0 {
			t.Fatalf("%s: completed task resurrected work: %+v", label, res)
		}
		if len(by["check"]) != 0 || res.Totals["checks_not_applicable"] != 1 {
			t.Fatalf("%s: an old check was marked applicable: %+v", label, res.Lines)
		}
		for _, l := range res.Lines {
			if l.Ref == a && l.Section != "history" {
				t.Fatalf("%s: superseded decision A is presented as %s", label, l.Section)
			}
		}
	}

	e.stop()
	e.start()
	if listing := e.must(e.alpha, "", "task", "list"); strings.Contains(listing.Raw, "implement expiry") {
		t.Fatalf("old work appeared in task index after restart: %s", listing.Raw)
	}
	working := e.search(e.alpha, "parser cache")
	if find(working.Items, a) != nil || find(working.Items, b) == nil || working.Omitted.Replaced != 1 {
		t.Fatalf("working view must hold B and omit superseded A: %+v", working)
	}
	history := e.search(e.alpha, "parser cache", "--view", "history")
	ha := find(history.Items, a)
	if ha == nil || ha.Status != "superseded" || ha.ReplacedBy != b {
		t.Fatalf("A must remain labeled history with its replacement: %+v", history.Items)
	}
	r = e.must(e.alpha, "", "resume", task)
	res, by := resumeLines(t, r.Result)
	assertStale("resume", res, by)

	e.execStoredFixture(`INSERT INTO checkpoints (id, task_id, revision, accepted, body, origin, created_at)
		VALUES ('ckp_unaccepted', ?, 1, 0, '{"next_action":"reopen and add expiry"}', '{}', '2026-01-01')`, task)
	r = e.must(e.alpha, "", "resume", task)
	res, by = resumeLines(t, r.Result)
	assertStale("after loading a stored unaccepted conclusion", res, by)
	if len(by["child_conclusion"]) != 1 || by["child_conclusion"][0].State != "unaccepted" {
		t.Fatalf("stored child conclusion must stay unaccepted: %+v", res.Lines)
	}
}

func itoaT(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

// count extracts a numeric "name":N field from raw JSON.
// count reads a numeric field; status leaves zero counters out.
func count(raw, name string) int {
	key := `"` + name + `":`
	i := strings.Index(raw, key)
	if i < 0 {
		return 0
	}
	n := 0
	for _, c := range raw[i+len(key):] {
		if c < '0' || c > '9' {
			break
		}
		n = n*10 + int(c-'0')
	}
	return n
}
