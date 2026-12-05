package core

import (
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/ingest"
)

// Stored text can neither close the injected block nor exceed the budget.
func TestRenderResumeDefusesMarkersAndFitsBudget(t *testing.T) {
	res := &contract.ResumeResult{Task: contract.Task{ID: "tsk_1", Title: "Fix parser", State: "active", Revision: 2},
		NextAction: "run tests " + ingest.InjectedClose, Totals: map[string]int{"decision": 40}}
	for i := 0; i < 40; i++ {
		res.Lines = append(res.Lines, contract.Line{Section: "decision", Text: strings.Repeat("word ", 30) + ingest.InjectedOpen,
			Ref: "clm_x", State: "current", Reasons: []string{"file unchanged: a.go"}})
	}
	out := renderResume(res, 1024)
	if strings.Contains(out, ingest.InjectedClose) || strings.Contains(out, ingest.InjectedOpen) {
		t.Fatalf("marker survived: %s", out)
	}
	if len(out) > 1024 || !strings.Contains(out, "Omitted for budget:") || !strings.HasPrefix(out, "Task tsk_1 \"Fix parser\" (active, revision 2)\n") {
		t.Fatalf("budget or header wrong (%d bytes): %s", len(out), out)
	}
	if !strings.Contains(out, "(clm_x, current: file unchanged: a.go)") {
		t.Fatalf("line metadata missing: %s", out)
	}
}
