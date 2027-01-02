package integration

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
)

//go:embed testdata/context-selector.schema.json
var contextSelectorSchema []byte

var resolvedContextSelector = resolveEvaluationSchema(contextSelectorSchema)

const selectorDeadline = 30 * time.Second
const selectorBudget = recallCallBytes

type contextSelectionItem struct {
	ID          string `json:"id"`
	Group       string `json:"group"`
	ReferringID string `json:"referring_claim_id"`
	Routed      bool   `json:"from_followup"`
	raw         json.RawMessage
}

type contextSelectionSnapshot struct {
	block map[string]json.RawMessage
	items []contextSelectionItem
}

func parseContextSelection(raw json.RawMessage) (contextSelectionSnapshot, error) {
	var snapshot contextSelectionSnapshot
	if len(raw) == 0 {
		return snapshot, nil
	}
	if err := json.Unmarshal(raw, &snapshot.block); err != nil {
		return snapshot, err
	}
	var items []json.RawMessage
	if rawItems, hasItems := snapshot.block["items"]; hasItems {
		if err := json.Unmarshal(rawItems, &items); err != nil {
			return snapshot, err
		}
	}
	seen := make(map[string]bool)
	for _, rawItem := range items {
		item := contextSelectionItem{raw: rawItem}
		if err := json.Unmarshal(rawItem, &item); err != nil {
			return snapshot, err
		}
		if item.ID == "" || seen[item.ID] || !slices.Contains([]string{"working", "history", "conflict"}, item.Group) {
			return snapshot, fmt.Errorf("invalid item in validated context: id=%q group=%q", item.ID, item.Group)
		}
		snapshot.items = append(snapshot.items, item)
		seen[item.ID] = true
	}
	return snapshot, nil
}

func (s contextSelectionSnapshot) selectItems(raw json.RawMessage) ([]contextSelectionItem, error) {
	var decision struct {
		IDs []string `json:"ids"`
	}
	if err := decodeEvaluationDecision(raw, resolvedContextSelector, &decision); err != nil {
		return nil, err
	}
	byID := make(map[string]contextSelectionItem, len(s.items))
	for _, item := range s.items {
		byID[item.ID] = item
	}
	selected := make([]contextSelectionItem, 0, len(decision.IDs))
	seen := make(map[string]bool, len(decision.IDs))
	for _, id := range decision.IDs {
		item, supplied := byID[id]
		if !supplied || seen[id] {
			return nil, fmt.Errorf("unsupplied or repeated ID %q", id)
		}
		selected = append(selected, item)
		seen[id] = true
	}
	for _, item := range s.items {
		if item.Group == "conflict" && !seen[item.ID] {
			return nil, fmt.Errorf("omitted conflict item %q", item.ID)
		}
		if seen[item.ID] && item.ReferringID != "" && !seen[item.ReferringID] {
			return nil, fmt.Errorf("omitted referring item %q", item.ReferringID)
		}
	}
	return selected, nil
}

func (s contextSelectionSnapshot) render(items []contextSelectionItem) (json.RawMessage, error) {
	block := make(map[string]json.RawMessage, len(s.block))
	for name, raw := range s.block {
		if name != "items" {
			block[name] = raw
		}
	}
	if len(items) != 0 {
		raws := make([]json.RawMessage, 0, len(items))
		for _, item := range items {
			raws = append(raws, item.raw)
		}
		data, err := json.Marshal(raws)
		if err != nil {
			return nil, err
		}
		block["items"] = data
	}
	if len(block) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(block)
	if len(data) > selectorBudget {
		return nil, errors.New("render exceeds context byte budget")
	}
	return data, err
}

func chooseContextSelection(s contextSelectionSnapshot, reply recallOutput, runnerErr error) ([]contextSelectionItem, error) {
	if runnerErr != nil {
		return s.items, runnerErr
	}
	if reply.Calls != 1 {
		return s.items, fmt.Errorf("expected one selector call, got %d", reply.Calls)
	}
	items, err := s.selectItems(reply.Decision)
	if err != nil {
		return s.items, err
	}
	return items, nil
}

func visibleContextSelection(items []contextSelectionItem) map[string]contract.Item {
	visible := make(map[string]contract.Item, len(items))
	for _, item := range items {
		visible[item.ID] = contract.Item{ID: item.ID, Group: item.Group}
	}
	return visible
}

var contextSelectorDistractors = recallCase{
	name:     "receipt-retry-distractors",
	question: "Which queue receives receipt retries for discount receipts? Report the queue as `queue`.",
	initial:  "receipt retries",
	claims: []recallClaim{
		{key: "discount", title: "Receipt retries: discount receipts", body: "Discount receipt retries use the queue named fig."},
		{key: "gift", title: "Receipt retries: gift receipts", body: "Gift receipt retries use the queue named lychee."},
		{key: "annual", title: "Receipt retries: annual receipts", body: "Annual receipt retries use the queue named mango."},
	},
	want: recallAnswer{"queue": {Status: "current", Values: []string{"fig"}, Sources: []string{"discount"}}},
}

func fetchContextSelection(t *testing.T, cs *mcp.ClientSession, c recallCase) contextSelectionSnapshot {
	t.Helper()
	var result struct {
		Context json.RawMessage `json:"context"`
	}
	raw := recallMCP(t, t.Context(), cs, "memory_context", map[string]any{
		"query": c.initial, "question": c.question, "max_bytes": selectorBudget,
	}, &result)
	if len(raw) > selectorBudget {
		t.Fatalf("MCP context response exceeds budget: %d bytes", len(raw))
	}
	snapshot, err := parseContextSelection(result.Context)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot
}

type contextSelectionCost struct {
	solver, selector recallOutput
	elapsed          time.Duration
}

func (c contextSelectionCost) tokens() int {
	return c.solver.Input + c.solver.Output + c.selector.Input + c.selector.Output
}

func contextSelectorCandidate(baseline, selected contextSelectionCost, regressions, fullySupported, improvements, failures int) bool {
	if baseline.tokens() == 0 || regressions != 0 || fullySupported == 0 || failures != 0 || selected.elapsed*5 > baseline.elapsed*6 {
		return false
	}
	return selected.tokens()*100 <= baseline.tokens()*85 || improvements > 0 && selected.tokens() <= baseline.tokens()
}

func contextSelectorExecutable(t *testing.T, name string) string {
	t.Helper()
	runner := os.Getenv(name)
	if !filepath.IsAbs(runner) {
		t.Fatalf("%s must be an absolute executable path", name)
	}
	if _, err := exec.LookPath(runner); err != nil {
		t.Fatal(err)
	}
	return runner
}

func TestPairedContextSelector(t *testing.T) {
	mode := os.Getenv("ICHNORA_CONTEXT_SELECTION")
	if mode == "" {
		t.Skip("set ICHNORA_CONTEXT_SELECTION to opt in")
	}
	if mode == "fixture" {
		testContextSelectorMCPFixture(t)
		return
	}
	if mode != "forward" && mode != "reverse" {
		t.Fatalf("invalid ICHNORA_CONTEXT_SELECTION: %q", mode)
	}
	solver := contextSelectorExecutable(t, "ICHNORA_RECALL_RUNNER")
	selector := contextSelectorExecutable(t, "ICHNORA_CONTEXT_SELECTOR_RUNNER")
	skill := recallSkillForEvaluation(t)
	cases := slices.Concat(recallCases, recallHoldouts, []recallCase{contextSelectorDistractors})
	var totals [2]contextSelectionCost
	var models [2]string
	var unsafeAnswers, improvements, regressions, selectorFailures, solverFailures, completed, fullySupported int
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cs, ids := setupRecall(t, c.claims)
			started := time.Now()
			snapshot := fetchContextSelection(t, cs, c)
			retrieval := time.Since(started)
			shortlist, err := snapshot.render(snapshot.items)
			if err != nil {
				t.Fatal(err)
			}
			routed := slices.ContainsFunc(snapshot.items, func(item contextSelectionItem) bool { return item.Routed })
			want := recallExpectedIDs(c.want, ids)
			var scores [2]cardAssessment
			for j := range scores {
				arm := (i + j) % 2
				if mode == "reverse" {
					arm = 1 - arm
				}
				t.Run([]string{"deterministic", "selected"}[arm], func(t *testing.T) {
					selectorDir, solverDir := t.TempDir(), t.TempDir()
					cost := contextSelectionCost{}
					items := snapshot.items
					var selectionErr error
					attempt := arm == 1 && len(items) > 0
					start := time.Now()
					if attempt {
						ctx, cancel := context.WithTimeout(t.Context(), selectorDeadline)
						var runnerErr error
						cost.selector, runnerErr = runRecallRunner(ctx, selector, selectorDir, map[string]any{"task": c.question, "shortlist": shortlist})
						cancel()
						checkSelectionModel(t, &models[1], cost.selector.Model)
						items, selectionErr = chooseContextSelection(snapshot, cost.selector, runnerErr)
					}
					block, err := snapshot.render(items)
					if err != nil {
						t.Fatal(err)
					}
					if selectionErr != nil {
						selectorFailures++
						t.Logf("selector fallback: %v", selectionErr)
					}
					cost.solver = recallSolver(t, solver, solverDir, recallInput{Task: c.question, Skill: skill, Context: block})
					cost.elapsed = retrieval + time.Since(start)
					checkSelectionModel(t, &models[0], cost.solver.Model)
					if cost.solver.Calls != 1 {
						t.Fatal("expected exactly one solver call")
					}
					visible := visibleContextSelection(items)
					score := assessCard(cost.solver.Decision, want, visible, c.previous)
					scores[arm] = score
					totals[arm].solver.Input += cost.solver.Input
					totals[arm].solver.Output += cost.solver.Output
					totals[arm].selector.Input += cost.selector.Input
					totals[arm].selector.Output += cost.selector.Output
					totals[arm].elapsed += cost.elapsed
					if score.formatFailure || score.followupFailure {
						solverFailures++
					}
					if score.staleAsCurrent != 0 || score.unsupportedCurrent != 0 {
						unsafeAnswers++
					}
					t.Logf("correct=%t correct_with_sources=%t stale_as_current=%d unsupported_as_current=%d format_failure=%t followup_failure=%t selector_attempted=%t selector_failed=%t selector_usage_known=%t solver_input=%d solver_output=%d selector_input=%d selector_output=%d total_tokens=%d solver_calls=%d selector_reported_calls=%d mcp_calls=1 solver_followups=0 routed_hit=%t context_utf8_bytes=%d shortlist_utf8_bytes=%d elapsed_ms=%d retrieval_us=%d",
						score.correct, score.supported, score.staleAsCurrent, score.unsupportedCurrent, score.formatFailure, score.followupFailure, attempt, selectionErr != nil, !attempt || cost.selector.Model != "", cost.solver.Input, cost.solver.Output, cost.selector.Input, cost.selector.Output, cost.tokens(), cost.solver.Calls, cost.selector.Calls, routed, len(block), len(shortlist), cost.elapsed.Milliseconds(), retrieval.Microseconds())
				})
			}
			if scores[0].supported {
				fullySupported++
			}
			if scores[1].supported && !scores[0].supported {
				improvements++
			}
			if scores[1].regresses(scores[0]) {
				regressions++
			}
			completed++
		})
	}
	if !t.Failed() && completed == len(cases) {
		candidate := unsafeAnswers == 0 && contextSelectorCandidate(totals[0], totals[1], regressions, fullySupported, improvements, selectorFailures+solverFailures)
		t.Logf("solver=%s selector=%s cases=%d deterministic_tokens=%d selected_known_tokens=%d deterministic_ms=%d selected_ms=%d deterministic_fully_supported=%d improved_cases=%d regressed_cases=%d unsafe_answers=%d selector_failures=%d solver_failures=%d candidate=%t",
			models[0], models[1], completed, totals[0].tokens(), totals[1].tokens(), totals[0].elapsed.Milliseconds(), totals[1].elapsed.Milliseconds(), fullySupported, improvements, regressions, unsafeAnswers, selectorFailures, solverFailures, candidate)
	}
}

func checkSelectionModel(t *testing.T, expected *string, model string) {
	t.Helper()
	if model == "" {
		return
	}
	if *expected == "" {
		*expected = model
	} else if model != *expected {
		t.Fatalf("runner switched from %s to %s", *expected, model)
	}
}

func testContextSelectorMCPFixture(t *testing.T) {
	for _, c := range []recallCase{recallCases[3], recallCases[4], contextSelectorDistractors} {
		t.Run(c.name, func(t *testing.T) {
			cs, ids := setupRecall(t, c.claims)
			s := fetchContextSelection(t, cs, c)
			block, err := s.render(s.items)
			if err != nil {
				t.Fatal(err)
			}
			want := recallExpectedIDs(c.want, ids)
			if score := scoreRecall(want, want, visibleContextSelection(s.items), c.previous); !score.supported {
				t.Fatalf("deterministic result lacks required sources: %s", block)
			}
			if c.name == "missing" && len(block) != 0 {
				t.Fatalf("unchecked lead rendered as model-facing context: %s", block)
			}
			if c.name == "receipt-retry-distractors" && len(s.items) < 2 {
				t.Fatalf("no distractors in the validated shortlist: %s", block)
			}
			t.Logf("fixture only: shortlisted=%d context_utf8_bytes=%d", len(s.items), len(block))
		})
	}
}

func TestContextSelectorValidation(t *testing.T) {
	const raw = `{
		"caveats":["Current sources conflict."],
		"items":[
			{"id":"link","group":"working","text":"See the register."},
			{"id":"register","group":"working","text":"Station code: bí.","referring_claim_id":"link","from_followup":true},
			{"id":"ops","group":"conflict","text":"Mode: amber."},
			{"id":"qa","group":"conflict","text":"Mode: teal."},
			{"id":"extra","group":"history","text":"Former station code: 80."}
		]}`
	snapshot, err := parseContextSelection(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	base, err := snapshot.render(snapshot.items)
	if err != nil {
		t.Fatal(err)
	}
	valid := recallOutput{Calls: 1, Decision: json.RawMessage(`{"ids":["qa","ops","register","link"]}`)}
	selected, err := chooseContextSelection(snapshot, valid, nil)
	if err != nil {
		t.Fatal(err)
	}
	block, err := snapshot.render(selected)
	if err != nil {
		t.Fatal(err)
	}
	reordered, err := parseContextSelection(block)
	if err != nil || len(block) >= len(base) || string(reordered.block["caveats"]) != string(snapshot.block["caveats"]) {
		t.Fatalf("expected a smaller block with unchanged caveats: base=%s selected=%s error=%v", base, block, err)
	}
	for i, old := range []int{3, 2, 1, 0} {
		if string(reordered.items[i].raw) != string(snapshot.items[old].raw) {
			t.Fatalf("changed item bytes or did not follow allowed reordering: %s", block)
		}
	}
	for name, decision := range map[string]string{
		"missing":         ``,
		"null":            `{"ids":null}`,
		"invented":        `{"ids":["ops","qa","outside-scope"]}`,
		"duplicate":       `{"ids":["ops","qa","qa"]}`,
		"conflict":        `{"ids":["ops"]}`,
		"missing link":    `{"ids":["ops","qa","register"]}`,
		"edited metadata": `{"ids":["ops","qa"],"group":"working"}`,
	} {
		t.Run(name, func(t *testing.T) {
			reply := recallOutput{Calls: 1, Decision: json.RawMessage(decision)}
			assertContextFallback(t, snapshot, base, reply, nil)
		})
	}
	assertContextFallback(t, snapshot, base, valid, context.DeadlineExceeded)
	valid.Calls = 2
	assertContextFallback(t, snapshot, base, valid, nil)
}

func assertContextFallback(t *testing.T, snapshot contextSelectionSnapshot, want json.RawMessage, reply recallOutput, commandErr error) {
	t.Helper()
	items, err := chooseContextSelection(snapshot, reply, commandErr)
	if err == nil {
		t.Fatal("accepted a failed decision")
	}
	got, err := snapshot.render(items)
	if err != nil || string(got) != string(want) {
		t.Fatalf("fallback=%s want=%s error=%v", got, want, err)
	}
}

func TestContextSelectorAllowsEmptyContext(t *testing.T) {
	snapshot, err := parseContextSelection(json.RawMessage(`{"items":[{"id":"optional","group":"working","text":"Not about the task."}]}`))
	if err != nil {
		t.Fatal(err)
	}
	selected, err := snapshot.selectItems(json.RawMessage(`{"ids":[]}`))
	if err != nil {
		t.Fatal(err)
	}
	block, err := snapshot.render(selected)
	if err != nil || block != nil {
		t.Fatalf("expected no model-facing context, got %s (%v)", block, err)
	}
}

func TestContextSelectorThresholds(t *testing.T) {
	deterministic := contextSelectionCost{solver: recallOutput{Input: 90, Output: 10}, elapsed: time.Second}
	selected := contextSelectionCost{solver: recallOutput{Input: 66, Output: 10}, selector: recallOutput{Input: 7, Output: 2}, elapsed: 1200 * time.Millisecond}
	if !contextSelectorCandidate(deterministic, selected, 0, 5, 0, 0) {
		t.Fatal("15% token savings and 20% latency overhead should pass with no degradation")
	}
	selected.selector.Output++
	if contextSelectorCandidate(deterministic, selected, 0, 5, 0, 0) || !contextSelectorCandidate(deterministic, selected, 0, 5, 1, 0) {
		t.Fatal("expected smaller savings to pass only with a quality improvement")
	}
	if contextSelectorCandidate(deterministic, selected, 1, 5, 1, 0) || contextSelectorCandidate(deterministic, selected, 0, 5, 1, 1) {
		t.Fatal("a regression or failure must not pass")
	}
	selected.elapsed++
	if contextSelectorCandidate(deterministic, selected, 0, 5, 1, 0) {
		t.Fatal("latency over 20% must not pass")
	}
}
