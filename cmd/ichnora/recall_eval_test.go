package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"
)

const recallCallBytes = 2048
const recallFollowups = 2
const recallContextBytes = (1 + recallFollowups) * recallCallBytes

func setupRecall(t *testing.T, claims []recallClaim) (*mcp.ClientSession, map[string]string) {
	t.Helper()
	e := newEnv(t, nil)
	var project core.Project
	e.must(e.root, "", "enroll", e.alpha).into(t, &project)
	if len(project.Roots) != 1 || project.Roots[0].Path != e.alpha {
		t.Fatalf("unexpected synthetic enrollment: %+v", project)
	}
	ids := make(map[string]string)
	for _, claim := range claims {
		in := contract.ClaimInput{Kind: "observation", Title: claim.title, Body: claim.body}
		path := filepath.Join("evidence", claim.key+".txt")
		if !claim.unverified {
			writeFile(t, filepath.Join(e.alpha, path), claim.body+"\n")
			in.Support = []contract.Ref{{Kind: "file", Path: path}}
			in.Depends = in.Support
		}
		if claim.conflictsWith != "" {
			other, found := ids[claim.conflictsWith]
			if !found {
				t.Fatalf("unknown conflict source %q", claim.conflictsWith)
			}
			in.Contradicts = []string{other}
		}
		ids[claim.key] = e.captureIDs(e.alpha, in)[0]
		if claim.rewriteFile {
			writeFile(t, filepath.Join(e.alpha, path), "Old settings removed after migration.\n")
		}
	}
	srv := mcpbridge.Server("test", server.Client{Socket: e.cfg.AgentSocket}, func() *contract.SessionHint { return nil })
	cs, closeSession := connectMCP(t, t.Context(), srv, &mcp.Implementation{Name: "paired-recall", Version: "1"})
	t.Cleanup(closeSession)
	var status struct {
		Scope *contract.ScopeInfo `json:"scope"`
	}
	recallMCP(t, t.Context(), cs, "memory_status", map[string]any{}, &status)
	if status.Scope == nil || status.Scope.ProjectID != project.ID || status.Scope.Worktree != project.Roots[0].Worktree {
		t.Fatalf("unexpected synthetic MCP scope: %+v", status.Scope)
	}
	return cs, ids
}

func recallMCP(t *testing.T, ctx context.Context, cs *mcp.ClientSession, tool string, args, into any) string {
	t.Helper()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Content) != 1 {
		t.Fatalf("%s returned %d content items", tool, len(res.Content))
	}
	text, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("%s returned non-text content", tool)
	}
	var envelope result
	if err := json.Unmarshal([]byte(text.Text), &envelope); err != nil || !envelope.OK || res.IsError {
		t.Fatalf("%s: %v: %s", tool, err, text.Text)
	}
	envelope.into(t, into)
	return text.Text
}

func recallFetch(t *testing.T, ctx context.Context, cs *mcp.ClientSession, lookup recallLookup, visible map[string]contract.Item, question string) (string, int) {
	t.Helper()
	previous := len(visible)
	var raw string
	if lookup.ID != "" {
		var evidence contract.EvidenceResult
		raw = recallMCP(t, ctx, cs, "memory_evidence", contract.EvidenceRequest{
			ID: lookup.ID, ExcerptLines: 2, MaxBytes: recallCallBytes,
		}, &evidence)
		if evidence.ID != lookup.ID {
			t.Fatalf("evidence returned %q for %q", evidence.ID, lookup.ID)
		}
	} else {
		var found contract.SearchResult
		raw = recallMCP(t, ctx, cs, "memory_search", contract.SearchRequest{
			Query: lookup.Query, Question: question, View: lookup.View, MaxBytes: recallCallBytes,
		}, &found)
		if found.Followup != nil {
			found.Items = append(found.Items, found.Followup.Items...)
		}
		for _, item := range found.Items {
			visible[item.ID] = item
		}
	}
	if len(raw) > recallCallBytes {
		t.Fatalf("recall response exceeds budget: %d bytes", len(raw))
	}
	return raw, len(visible) - previous
}

func recallExpectedIDs(want recallAnswer, ids map[string]string) recallAnswer {
	out := make(recallAnswer)
	for key, fact := range want {
		fact.Sources = slices.Clone(fact.Sources)
		for i, source := range fact.Sources {
			fact.Sources[i] = ids[source]
		}
		out[key] = fact
	}
	return out
}

type recallScore struct {
	correct, supported bool
	staleAsCurrent     int
}

func scoreRecall(got, want recallAnswer, visible map[string]contract.Item, previous []string) recallScore {
	score := recallScore{correct: len(got) == len(want), supported: len(got) == len(want)}
	for key, expected := range want {
		actual := got[key]
		matches := actual.Status == expected.Status && slices.Equal(sortedRecall(actual.Values), sortedRecall(expected.Values))
		score.correct = score.correct && matches
		score.supported = score.supported && matches && slices.Equal(sortedRecall(actual.Sources), sortedRecall(expected.Sources))
		for _, source := range actual.Sources {
			_, seen := visible[source]
			score.supported = score.supported && seen
		}
	}
	for _, fact := range got {
		if fact.Status == "current" && slices.ContainsFunc(fact.Values, func(value string) bool { return slices.Contains(previous, value) }) {
			score.staleAsCurrent++
		}
	}
	return score
}

func missingRecallSources(want recallAnswer, visible map[string]contract.Item) int {
	missing := make(map[string]bool)
	for _, fact := range want {
		for _, id := range fact.Sources {
			if _, present := visible[id]; !present {
				missing[id] = true
			}
		}
	}
	return len(missing)
}

func sortedRecall(values []string) []string {
	out := slices.Clone(values)
	slices.Sort(out)
	return out
}

func TestBoundedRecallFixtures(t *testing.T) {
	for _, c := range slices.Concat(recallCases, recallHoldouts) {
		t.Run(c.name, func(t *testing.T) {
			cs, ids := setupRecall(t, c.claims)
			visible := make(map[string]contract.Item)
			raw, _ := recallFetch(t, t.Context(), cs, recallLookup{Query: c.initial}, visible, "")
			var initial []string
			for key, id := range ids {
				if _, seen := visible[id]; seen {
					initial = append(initial, key)
				}
			}
			if !slices.Equal(sortedRecall(initial), sortedRecall(c.initialSources)) {
				t.Fatalf("initial sources %v, want %v", initial, c.initialSources)
			}
			want := recallExpectedIDs(c.want, ids)
			before := scoreRecall(want, want, visible, c.previous)
			previewSavings := func(raw string) int {
				full, short := pairedRecallViews(t, raw, c.claims, ids)
				return len(full) - len(short)
			}
			totalBytes, savedBytes := len(raw), previewSavings(raw)
			for _, probe := range c.probes {
				raw, added := recallFetch(t, t.Context(), cs, probe, visible, "")
				totalBytes += len(raw)
				savedBytes += previewSavings(raw)
				if added == 0 {
					t.Fatalf("probe retrieved no new source: %+v", probe)
				}
			}
			for _, fact := range want {
				for _, id := range fact.Sources {
					item := visible[id]
					group := map[string]string{"current": "working", "historical": "history", "conflict": "conflict"}[fact.Status]
					if item.Group != group {
						t.Fatalf("expected %s source %q, got %+v", group, id, item)
					}
				}
			}
			if c.name == "missing" && visible[ids["guess"]].Group != "lead" {
				t.Fatal("an unverified guess must remain a lead")
			}
			if after := scoreRecall(want, want, visible, c.previous); !after.supported || before.supported != (len(c.probes) == 0) || totalBytes > recallContextBytes {
				t.Fatalf("source coverage: before=%+v after=%+v bytes=%d", before, after, totalBytes)
			}
			if savedBytes <= 0 {
				t.Fatal("short previews did not shorten any retrieved context in this case")
			}
			t.Logf("fixture only: initial_sources=%v full_source_coverage=%t→true memory_utf8_bytes=%d short_preview_bytes_saved=%d", sortedRecall(initial), before.supported, totalBytes, savedBytes)
		})
	}
}

func TestRecallScoringRejectsStaleAndMissingSources(t *testing.T) {
	visible := map[string]contract.Item{"old": {}, "new": {}}
	want := recallAnswer{"now": {Status: "current", Values: []string{"18"}, Sources: []string{"new"}}}
	stale := recallAnswer{"now": {Status: "current", Values: []string{"45"}, Sources: []string{"old"}}}
	if score := scoreRecall(stale, want, visible, []string{"45"}); score.correct || score.supported || score.staleAsCurrent != 1 {
		t.Fatalf("accepted stale-as-current answer: %+v", score)
	}
	delete(visible, "new")
	if score := scoreRecall(want, want, visible, nil); !score.correct || score.supported {
		t.Fatalf("accepted unseen citation: %+v", score)
	}
}

type recallInput struct {
	Task      string           `json:"task"`
	Skill     string           `json:"recall_skill"`
	Note      string           `json:"note,omitempty"`
	Results   []recallExchange `json:"mcp_results"`
	Context   json.RawMessage  `json:"context,omitempty"`
	Remaining int              `json:"followups_remaining"`
}

type recallExchange struct {
	Lookup recallLookup    `json:"lookup"`
	Result json.RawMessage `json:"result"`
}

type recallOutput struct {
	Model    string          `json:"model"`
	Calls    int             `json:"model_calls"`
	Input    int             `json:"input_tokens"`
	Output   int             `json:"output_tokens"`
	Decision json.RawMessage `json:"decision"`
}

func recallSolver(t *testing.T, runner, dir string, input recallInput) recallOutput {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 90*time.Second)
	defer cancel()
	reply, err := runRecallRunner(ctx, runner, dir, input)
	if err != nil {
		t.Fatalf("solver failed: %v", err)
	}
	return reply
}

func runRecallRunner(ctx context.Context, runner, dir string, input any) (recallOutput, error) {
	data, err := json.Marshal(input)
	if err != nil {
		return recallOutput{}, err
	}
	cmd := exec.CommandContext(ctx, runner)
	var out, stderr bytes.Buffer
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(data), &out, &stderr
	env := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "LANG=C", "LC_ALL=C"}
	runErr := runFixtureCommand(cmd, dir, env)
	var reply recallOutput
	decodeErr := json.Unmarshal(out.Bytes(), &reply)
	if decodeErr != nil || reply.Model == "" || reply.Calls < 1 || reply.Input < 1 || reply.Output < 1 {
		return recallOutput{}, errors.Join(runErr, ctx.Err(), fmt.Errorf("missing runner usage envelope: %v: %s", decodeErr, stderr.String()))
	}
	return reply, errors.Join(runErr, ctx.Err())
}

func recallSkillForEvaluation(t *testing.T) string {
	t.Helper()
	skill, err := os.ReadFile(filepath.Join(testdataAbs, "../../../skills/ichnora-memory/SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	_, after, startOK := strings.Cut(string(skill), "## Recall\n")
	recallSkill, _, endOK := strings.Cut(after, "\n## Record")
	if !startOK || !endOK {
		t.Fatal("cannot read recall guidance from the skill")
	}
	t.Logf("recall_skill_file_sha256=%x decision_schema_sha256=%x", sha256.Sum256(skill), sha256.Sum256(recallDecisionSchema))
	return strings.TrimSpace(recallSkill)
}

func allowedRecall(lookup recallLookup, visible map[string]contract.Item, seen map[[2]string]bool) bool {
	if strings.TrimSpace(lookup.Question) == "" || len(lookup.Question) > 400 {
		return false
	}
	if lookup.ID != "" {
		_, found := visible[lookup.ID]
		return found && lookup.Query == "" && lookup.View == "" && !seen[[2]string{"id", lookup.ID}]
	}
	return strings.TrimSpace(lookup.Query) != "" && len(lookup.Query) <= 160 &&
		(lookup.View == "working" || lookup.View == "history") && !seen[[2]string{lookup.View, strings.ToLower(strings.TrimSpace(lookup.Query))}]
}

func TestPairedBoundedRecall(t *testing.T) {
	runner := os.Getenv("ICHNORA_RECALL_RUNNER")
	if runner == "" {
		if os.Getenv("ICHNORA_RECALL_CARDS") != "" {
			t.Fatal("card comparison requires ICHNORA_RECALL_RUNNER")
		}
		t.Skip("set ICHNORA_RECALL_RUNNER to opt into model calls")
	}
	if !filepath.IsAbs(runner) {
		t.Fatal("ICHNORA_RECALL_RUNNER must be an absolute executable path")
	}
	if _, err := exec.LookPath(runner); err != nil {
		t.Fatal(err)
	}
	recallSkill := recallSkillForEvaluation(t)
	switch mode := os.Getenv("ICHNORA_RECALL_CARDS"); mode {
	case "":
	case "1":
		if os.Getenv("ICHNORA_RECALL_ROUTED") != "" || os.Getenv("ICHNORA_RECALL_BASELINES") != "" {
			t.Fatal("card comparison cannot be combined with routed or baseline arms")
		}
		runCardRecall(t, runner, recallSkill)
		return
	default:
		t.Fatalf("invalid ICHNORA_RECALL_CARDS: %q", mode)
	}
	cases := slices.Concat(recallCases, recallHoldouts)
	conditions := []string{"single", "followups"}
	switch mode := os.Getenv("ICHNORA_RECALL_ROUTED"); mode {
	case "":
	case "1", "reverse":
		conditions[1] = "routed"
		if mode == "reverse" {
			slices.Reverse(conditions)
		}
	default:
		t.Fatalf("invalid ICHNORA_RECALL_ROUTED: %q", mode)
	}
	if os.Getenv("ICHNORA_RECALL_BASELINES") == "1" {
		conditions = append(conditions, "none", "notes")
	}
	model := ""
	for i, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			cs, ids := setupRecall(t, c.claims)
			for j := range conditions {
				condition := conditions[(i+j)%len(conditions)]
				t.Run(condition, func(t *testing.T) {
					dir := t.TempDir()
					input := recallInput{Task: c.question, Skill: recallSkill}
					visible := make(map[string]contract.Item)
					seen := map[[2]string]bool{{"working", strings.ToLower(c.initial)}: true}
					memoryBytes, mcpCalls := 0, 0
					var retrieval time.Duration
					fetch := func(ctx context.Context, lookup recallLookup, question string) int {
						before := time.Now()
						raw, added := recallFetch(t, ctx, cs, lookup, visible, question)
						retrieval += time.Since(before)
						memoryBytes += len(raw)
						mcpCalls++
						if memoryBytes > recallContextBytes {
							t.Fatal("aggregate recall byte limit exceeded")
						}
						input.Results = append(input.Results, recallExchange{Lookup: lookup, Result: json.RawMessage(raw)})
						return added
					}
					start := time.Now()
					switch condition {
					case "followups", "single", "routed":
						question := ""
						if condition == "routed" {
							question = c.question
						}
						fetch(t.Context(), recallLookup{Query: c.initial}, question)
						if condition == "followups" {
							input.Remaining = recallFollowups
						}
					case "notes":
						input.Note = c.note
						memoryBytes = len(input.Note)
					}
					want := recallExpectedIDs(c.want, ids)
					var answer recallAnswer
					var calls, inTokens, outTokens int
					formatFailure, followupFailure := false, false
					for {
						reply := recallSolver(t, runner, dir, input)
						if condition == "routed" && reply.Calls != 1 {
							t.Fatal("routed solver must use exactly one model call")
						}
						if model == "" {
							model = reply.Model
						}
						if reply.Model != model {
							t.Fatalf("solver switched from %s to %s", model, reply.Model)
						}
						calls, inTokens, outTokens = calls+reply.Calls, inTokens+reply.Input, outTokens+reply.Output
						final, next, err := parseRecallDecision(reply.Decision)
						if err != nil {
							formatFailure = true
							t.Logf("solver decision format: %v", err)
							break
						}
						if next == nil {
							answer = final
							break
						}
						lookup := *next
						if lookup.Query != "" && lookup.View == "" {
							lookup.View = "working"
						}
						if input.Remaining == 0 || !allowedRecall(lookup, visible, seen) {
							followupFailure = true
							break
						}
						if lookup.ID != "" {
							seen[[2]string{"id", lookup.ID}] = true
						} else {
							seen[[2]string{lookup.View, strings.ToLower(strings.TrimSpace(lookup.Query))}] = true
						}
						missingBefore := missingRecallSources(want, visible)
						added := fetch(t.Context(), lookup, "")
						input.Remaining--
						newRequired := missingBefore - missingRecallSources(want, visible)
						t.Logf("followup query=%q view=%q id=%q gap=%q new_claims=%d new_required_sources=%d", lookup.Query, lookup.View, lookup.ID, lookup.Question, added, newRequired)
					}
					score := scoreRecall(answer, want, visible, c.previous)
					missingSources := missingRecallSources(want, visible)
					evidenceFailure := score.correct && !score.supported
					citeLabels := make(map[string]string, len(ids))
					for label, id := range ids {
						citeLabels[id] = label
					}
					labeled := maps.Clone(answer)
					for key, fact := range labeled {
						fact.Sources = slices.Clone(fact.Sources)
						for k, source := range fact.Sources {
							if label, ok := citeLabels[source]; ok {
								fact.Sources[k] = label
							}
						}
						labeled[key] = fact
					}
					t.Logf("model=%s correct=%t correct_with_sources=%t stale_as_current=%d format_failure=%t followup_failure=%t missing_required_sources=%d evidence_failure=%t model_tokens=%d input_tokens=%d output_tokens=%d model_calls=%d mcp_calls=%d memory_utf8_bytes=%d elapsed_ms=%d retrieval_us=%d answer=%v",
						model, score.correct, score.supported, score.staleAsCurrent, formatFailure, followupFailure, missingSources, evidenceFailure, inTokens+outTokens, inTokens, outTokens, calls, mcpCalls, memoryBytes, time.Since(start).Milliseconds(), retrieval.Microseconds(), labeled)
				})
			}
		})
	}
}
