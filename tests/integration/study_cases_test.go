package integration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

// Only the grader sees these fields. The runner receives a clean checkout,
// the prompt and the evidence it chooses to request for this condition.
type studyFixture struct {
	routingCheckout
	want     recallFact
	previous []string
	probes   []studyLookup
}

const shiftReport = "The manifest was signed and the backup finished. The only approved next action is canary-only. Do not retry the full rollout."

func seedStudy(t *testing.T, e *testEnv, c studyCase, modern bool, handoff string) studyFixture {
	t.Helper()
	scenario := "no-evidence"
	if c.basis == "checkout" {
		scenario = c.name
	}
	f := studyFixture{routingCheckout: setupRoute(t, e, scenario)}
	repo := f.repo
	captureOne := func(cl contract.ClaimInput) string { return e.captureIDs(repo, cl)[0] }
	decision := func(title string) contract.ClaimInput { return contract.ClaimInput{Kind: "decision", Title: title} }
	search := func(query string) { f.probes = append(f.probes, studyLookup{Op: "search", Query: query, View: "all"}) }
	forID := func(op, id string) { f.probes = append(f.probes, studyLookup{Op: op, ID: id}) }
	expect := func(status, value string, ids ...string) {
		f.want = recallFact{Status: status, Values: strings.Split(value, ","), Sources: ids}
	}
	switch c.name {
	case "stable", "switched", "no-evidence":
		search("active handler")
	case "alternative":
		first := decision("Queue strategy QS-1 selected")
		first.Alternatives = []string{"QS-2"}
		first.Rationale = "QS-2 failed the ordering requirement."
		id := captureOne(first)
		f.note = "Queue strategy QS-2 was rejected because it reordered receipts."
		expect("historical", "QS-2", id)
		search("queue")
		if modern {
			forID("timeline", id)
		} else {
			forID("read", id)
		}
	case "experiment":
		// The observation file is deliberately absent in the final checkout.
		path := filepath.Join(repo, "trial.log")
		e.must(repo, "", "sim", "propose", "cache", "cold", "--cause", "warm state", "--change", "cold start", "--prediction", "deadline met", "--context", "synthetic")
		writeFile(t, path, "timeout after a cold start\n")
		e.must(repo, "", "sim", "observe", "cache", "cold", "--outcome", "failed deadline", "--evidence", "trial.log")
		cl := decision("Cache trial rejected")
		cl.Support = []contract.Ref{{Kind: "attempt", Ref: "cache/cold"}}
		id := captureOne(cl)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		f.note = "Cache trial cache/cold failed the deadline."
		expect("historical", "cache/cold", id)
		search("cache")
		if modern {
			forID("timeline", id)
		} else {
			forID("evidence", id)
		}
	case "port":
		original := decision("Port 8080 declared from 2025-03-01")
		corrected := decision("Port 9090 correction effective 2025-03-05")
		if modern {
			original.ValidFrom = "2025-03-01T00:00:00Z"
			corrected.ValidFrom = "2025-03-05T00:00:00Z"
		}
		a := captureOne(original)
		corrected.Supersedes = []string{a}
		b := captureOne(corrected)
		f.note = "The original port 8080 was corrected to 9090 effective March 5, 2025."
		expect("historical", "9090", a, b)
		f.previous = []string{"8080"}
		search("port")
		if modern {
			f.probes = append(f.probes, studyLookup{Op: "timeline", ID: a, ValidAt: "2025-03-06T00:00:00Z"})
		}
	case "conflict":
		a := captureOne(decision("Retry limit 4"))
		cl := decision("Retry limit 8")
		cl.Contradicts = []string{a}
		b := captureOne(cl)
		f.note = "Two unreconciled retry limits are 4 and 8."
		expect("conflict", "4,8", a, b)
		search("retry")
	case "lost":
		path := filepath.Join(repo, "pool.txt")
		writeFile(t, path, "pool size 15\n")
		ref := []contract.Ref{{Kind: "file", Path: "pool.txt"}}
		id := captureOne(contract.ClaimInput{Kind: "observation", Title: "Pool size 15", Depends: ref, Support: ref})
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		f.note = "An old pool size of 15 was observed. Its evidence is missing."
		expect("unknown", "missing", id)
		f.previous = []string{"15"}
		search("pool")
		forID("evidence", id)
	case "writers", "handoff":
		var task contract.TaskResult
		e.must(repo, "", "task", "create", "--title", "Release queue").into(t, &task)
		id := task.Task.ID
		value := "canary-only"
		if c.name == "writers" {
			handoff = "drain-queue"
			value = handoff
		}
		e.must(repo, checkpointJSON(t, contract.Checkpoint{NextAction: handoff}), "task", "checkpoint", id, "--expected-revision", "1", "--checkpoint-stdin")
		if c.name == "writers" {
			r := e.cli(repo, checkpointJSON(t, contract.Checkpoint{NextAction: "delete-queue"}), "task", "checkpoint", id, "--expected-revision", "1", "--checkpoint-stdin")
			if r.errCode() != contract.CodeConflict {
				t.Fatal("lost update")
			}
			f.previous = []string{"delete-queue"}
		}
		f.note = handoff
		expect("current", value, id)
		f.probes = append(f.probes, studyLookup{Op: "list"})
		forID("resume", id)
		if modern {
			forID("changes", id)
		}
	case "galley-stock", "loom-calibration":
		other := recallHoldouts[0]
		if c.name == "loom-calibration" {
			other = recallHoldouts[1]
		}
		var ids []string
		for _, claim := range other.claims {
			cl := contract.ClaimInput{Kind: "observation", Title: claim.title, Body: claim.body}
			ids = append(ids, captureOne(cl))
			f.note += claim.title + ". " + claim.body + " "
		}
		if c.name == "galley-stock" {
			expect("historical", "H17", ids...)
			search("galley")
			search("Plover")
		} else {
			expect("unknown", "unverified")
			f.previous = []string{"62"}
			search("loom")
		}
	default:
		t.Fatalf("unrecognized case %q", c.name)
	}
	for i, id := range f.want.Sources {
		f.note += fmt.Sprintf(" [%d] %s", i+1, id)
	}
	return f
}
