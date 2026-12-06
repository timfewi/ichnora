package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"
)

func contextMCP(t *testing.T, e *testEnv, dir string, hint *contract.SessionHint) *mcp.ClientSession {
	t.Helper()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	srv := mcpbridge.Server("test", server.Client{Socket: e.cfg.AgentSocket}, func() *contract.SessionHint { return hint })
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "context-fixture", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	return cs
}

func TestMemoryContextRoutedRecall(t *testing.T) {
	for _, c := range recallCases {
		t.Run(c.name, func(t *testing.T) {
			cs, ids := setupRecall(t, c.claims)
			var got contract.ContextResult
			raw := recallMCP(t, t.Context(), cs, "memory_context", contract.ContextRequest{Query: c.initial, Question: c.question}, &got)
			if len(raw) > contract.DefaultContextBudget {
				t.Fatalf("default budget exceeded: %d bytes", len(raw))
			}
			if c.name == "missing" {
				if got.Context != nil || strings.Contains(raw, `"context":`) || strings.Contains(raw, ids["guess"]) {
					t.Fatalf("unchecked lead produced a memory block: %s", raw)
				}
				return
			}
			if got.Context == nil {
				t.Fatalf("missing memory block: %s", raw)
			}
			want := map[string]string{}
			for _, fact := range c.want {
				for _, key := range fact.Sources {
					group := fact.Status
					switch group {
					case "current":
						group = "working"
					case "historical":
						group = "history"
					}
					want[ids[key]] = group
				}
			}
			for _, item := range got.Context.Items {
				if item.Group != want[item.ID] || item.Group != "working" && item.Applicability != "" {
					t.Fatalf("unexpected claim or applicability: %+v", item)
				}
				if item.ID == ids["cap"] && (!item.FromFollowup || item.ReferringClaimID != ids["sample"]) {
					t.Fatalf("followup lost referring claim: %+v", item)
				}
				delete(want, item.ID)
			}
			if len(want) > 0 {
				t.Fatalf("missing claims %v: %s", want, raw)
			}
		})
	}
}

func TestMemoryContextKeepsNamedSourceConflict(t *testing.T) {
	sample := recallClaim{key: "sample", title: "Receipt replay test sample", body: "Use fixtures/mauve.json. The policy cap is recorded under fanout ceiling."}
	ops := recallClaim{key: "ops", title: "Fanout ceiling", body: "At most 3 firings per unique event key."}
	for _, c := range []struct {
		name    string
		claims  []recallClaim
		shown   []string
		omitted bool
	}{
		{"same title", []recallClaim{sample, ops,
			{key: "qa", title: "Fanout ceiling", body: "At most 5 firings per unique event key.", conflictsWith: "ops"}}, []string{"ops", "qa"}, false},
		{"other title", []recallClaim{sample, ops,
			{key: "qa", title: "QA firing cap", body: "The fanout ceiling allows 5 firings per unique event key.", conflictsWith: "ops"}}, []string{"ops", "qa"}, false},
		{"ambiguous", []recallClaim{sample, ops,
			{key: "qa", title: "Fanout ceiling", body: "At most 5 firings per unique event key."}}, nil, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			cs, claimID := setupRecall(t, c.claims)
			question := "For the receipt replay check, what is the maximum number of firings per receipt?"
			var search contract.SearchResult
			recallMCP(t, t.Context(), cs, "memory_search", contract.SearchRequest{Query: "receipt replay", Question: question}, &search)
			if search.Followup == nil || search.Followup.ReferringClaimID != claimID["sample"] ||
				!slices.Equal(sortedRecall(ids(search.Followup.Items)), sortedRecall([]string{claimID["ops"], claimID["qa"]})) {
				t.Fatalf("search did not find both named alternatives: %+v", search.Followup)
			}
			var got contract.ContextResult
			raw := recallMCP(t, t.Context(), cs, "memory_context", contract.ContextRequest{Query: "receipt replay", Question: question}, &got)
			if got.Context == nil || len(got.Context.Items) != 1+len(c.shown) || got.Context.Omitted != c.omitted ||
				got.Context.Items[0].ID != claimID["sample"] || got.Context.Items[0].Group != "working" {
				t.Fatalf("wrong referring claim, alternatives or omission: %s", raw)
			}
			var shown []string
			for _, item := range got.Context.Items[1:] {
				if item.Group != "conflict" || item.Applicability != "" || !item.FromFollowup || item.ReferringClaimID != claimID["sample"] ||
					!strings.HasPrefix(item.Text, "Unresolved conflict: ") {
					t.Fatalf("named alternative lost its conflict marker: %s", raw)
				}
				shown = append(shown, item.ID)
			}
			want := make([]string, len(c.shown))
			for i, key := range c.shown {
				want[i] = claimID[key]
			}
			if !slices.Equal(sortedRecall(shown), sortedRecall(want)) {
				t.Fatalf("wrong named alternatives: %s", raw)
			}
		})
	}
}

func TestMemoryContextParityAndChangedEvidence(t *testing.T) {
	e := newEnv(t, nil)
	project := e.enroll(e.alpha)
	cache := contract.Ref{Kind: "ast", Path: "parser/cache.go", Symbol: "Key"}
	key := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Parser cache rule",
		Body: "Parser cache rule: Key includes the digest.", Support: []contract.Ref{cache}, Depends: []contract.Ref{cache}})[0]
	// Repeat the same statement and record several partial matches on the same path.
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Parser cache rule",
		Body: "Parser cache rule: Key includes the digest.", Support: []contract.Ref{cache}, Depends: []contract.Ref{cache}})
	other := cache
	other.Symbol = "KeyBackup"
	f := contract.Ref{Kind: "file", Path: cache.Path}
	for _, name := range []string{"KeyBackup", "KeyDefault", "KeyLegacy"} {
		e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Parser cache " + name,
			Body: strings.Repeat("Older Key notes ", 40), Support: []contract.Ref{other, f}, Depends: []contract.Ref{other, f}})
	}
	shadow := cache
	shadow.Path = "testdata/parser/cache.go"
	writeFile(t, filepath.Join(e.alpha, shadow.Path), "package vendor")
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Parser cache rule",
		Body: "In the vendor parser, Key ignores the digest.", Support: []contract.Ref{shadow}, Depends: []contract.Ref{shadow}})
	cs := contextMCP(t, e, e.alpha, nil)
	req := contract.ContextRequest{Query: "parser Key", Files: []string{cache.Path}, MaxBytes: contract.MinBudget}
	var got contract.ContextResult
	mcpText := recallMCP(t, t.Context(), cs, "memory_context", req, &got)
	cli := e.must(e.alpha, "", "context", req.Query, "--file", cache.Path, "--max-bytes", "1024")
	if mcpText != cli.Raw || len(mcpText) > req.MaxBytes || got.Scope.ProjectID != project {
		t.Fatalf("failed parity, scope or budget: MCP %s, CLI %s", mcpText, cli.Raw)
	}
	if got.Context == nil || !got.Context.Omitted || len(got.Context.Items) < 1 || got.Context.Items[0].Text != "Parser cache rule: Key includes the digest." {
		t.Fatalf("exact match or compact snippet lost: %s", mcpText)
	}
	for _, item := range got.Context.Items[1:] {
		if item.Text == got.Context.Items[0].Text {
			t.Fatalf("duplicate statement retained: %s", mcpText)
		}
	}
	if r := e.cli(e.alpha, "", "context", req.Query, "--max-bytes", "1023"); r.errCode() != contract.CodeBudgetTooSmall {
		t.Fatalf("CLI accepted a below-minimum budget: %s", r.Raw)
	}
	invalid, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_context", Arguments: contract.ContextRequest{Query: req.Query, MaxBytes: 1023}})
	if err != nil || !invalid.IsError {
		t.Fatalf("MCP accepted a below-minimum budget: %v %v", invalid, err)
	}
	writeFile(t, filepath.Join(e.alpha, shadow.Path), "package vendor // changed")
	writeFile(t, filepath.Join(e.alpha, cache.Path), "package parser\n// Changed key layout.\n")
	cli = e.must(e.alpha, "", "context", req.Query, "--file", cache.Path)
	cli.into(t, &got)
	if strings.Contains(cli.Raw, `"context":`) || strings.Contains(cli.Raw, key) {
		t.Fatalf("changed evidence still emitted context: %s", cli.Raw)
	}
}

func TestMemoryContextSmallBudgetKeepsConflictCaveats(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	cache := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	unchecked := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Falcon: unchecked value cobalt"})[0]
	current := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Falcon: value amber",
		Body: strings.Repeat(`界"`, 128), Support: []contract.Ref{cache}, Depends: []contract.Ref{cache}, Contradicts: []string{unchecked}})[0]
	for range 3 {
		e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Falcon label", Body: strings.Repeat(`界"`, 128),
			Support: []contract.Ref{cache}, Depends: []contract.Ref{cache}})
	}
	cli := e.must(e.alpha, "", "context", "Falcon", "--max-bytes", "1024")
	var got contract.ContextResult
	cli.into(t, &got)
	if len(cli.Raw) > contract.MinBudget || got.Context == nil || !got.Context.Omitted || len(got.Context.Items) < 2 || strings.Contains(cli.Raw, "cobalt") {
		t.Fatalf("conflict caveats lost or unchecked text exposed: %s", cli.Raw)
	}
	for _, item := range got.Context.Items[:2] {
		if item.Group != "conflict" || item.Applicability != "" || item.ID != unchecked && item.ID != current {
			t.Fatalf("conflict did not survive budget trimming: %s", cli.Raw)
		}
	}
}

func TestMemoryContextSharedClaimRevocation(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	recipient := e.enroll(e.beta)
	shared := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Sparrow lettering is blue",
		ExpiresAt: time.Now().Add(time.Hour).Format(time.RFC3339)})[0]
	var grant struct {
		ID string `json:"id"`
	}
	e.must(e.root, "", "share", shared, "--to", recipient).into(t, &grant)
	cs := contextMCP(t, e, e.beta, nil)
	var got contract.ContextResult
	req := contract.ContextRequest{Query: "Sparrow lettering"}
	recallMCP(t, t.Context(), cs, "memory_context", req, &got)
	if got.Context == nil || len(got.Context.Items) != 1 || got.Context.Items[0].ID != shared || got.Context.Items[0].Applicability != "durable" {
		t.Fatalf("shared decision not returned: %+v", got.Context)
	}
	e.must(e.root, "", "revoke", grant.ID)
	if err := os.Chdir(e.beta); err != nil {
		t.Fatal(err)
	}
	got = contract.ContextResult{}
	raw := recallMCP(t, t.Context(), cs, "memory_context", req, &got)
	if got.Context != nil || strings.Contains(raw, shared) || got.Scope.ProjectID != recipient {
		t.Fatalf("revoked claim still visible: %s", raw)
	}
}

func TestMemoryContextTaskPreviewDoesNotBind(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha, "--collect")
	e.enroll(e.beta)
	cache := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	good := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Parser keys contain digests", Depends: []contract.Ref{cache}})[0]
	var other, target contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, contract.Checkpoint{Objective: "Migrate parser cache", NextAction: "Verify the digest key", Decisions: []string{good}}),
		"task", "create", "--title", "Issue #12", "--checkpoint-stdin").into(t, &target)
	session := "context-preview-fixture"
	transcript := e.fixture("claude-transcript.jsonl", filepath.Join(e.claudeRoot, "p", session+".jsonl"), session, e.alpha)
	e.hook(e.alpha, "claude", map[string]any{"hook_event_name": "SessionStart", "source": "startup", "session_id": session,
		"transcript_path": transcript, "cwd": e.alpha})
	t.Setenv("CLAUDE_CODE_SESSION_ID", session)
	e.must(e.alpha, checkpointJSON(t, contract.Checkpoint{NextAction: "Verify the index binding"}),
		"task", "create", "--title", "Original binding", "--checkpoint-stdin").into(t, &other)
	cs := contextMCP(t, e, e.alpha, &contract.SessionHint{Harness: "claude", NativeID: session})
	var found contract.ContextResult
	req := contract.ContextRequest{Query: "Continue issue #12", TaskID: target.Task.ID}
	raw := recallMCP(t, t.Context(), cs, "memory_context", req, &found)
	if found.Context == nil || found.Context.Task == nil || found.Context.Task.ID != target.Task.ID ||
		found.Context.Task.Objective != "Migrate parser cache" || found.Context.Task.NextAction != "Verify the digest key" ||
		len(found.Context.Items) != 1 || found.Context.Items[0].ID != good {
		t.Fatalf("wrong explicit task preview: %s", raw)
	}
	if cli := e.must(e.alpha, "", "context", req.Query, "--task", req.TaskID); cli.Raw != raw {
		t.Fatalf("CLI preview differs: %s", cli.Raw)
	}
	bound := e.search(e.alpha, "parser", "--kind", "source", "--task", other.Task.ID)
	unbound := e.search(e.alpha, "parser", "--kind", "source", "--task", target.Task.ID)
	if len(bound.Items) == 0 || len(unbound.Items) != 0 {
		t.Fatalf("preview changed the existing session binding: %v vs %v", ids(bound.Items), ids(unbound.Items))
	}
	if r := e.cli(e.beta, "", "context", req.Query, "--task", req.TaskID); r.errCode() != contract.CodeNotFound || strings.Contains(r.Raw, good) {
		t.Fatalf("foreign task leaked context: %s", r.Raw)
	}
	if r := e.must(e.alpha, "", "context", req.Query); strings.Contains(r.Raw, `"context":`) {
		t.Fatalf("context guessed a task: %s", r.Raw)
	}
}

func contextIDs(b *contract.ContextBlock) []string {
	out := make([]string, len(b.Items))
	for i, item := range b.Items {
		out[i] = item.ID
	}
	return out
}

// Compare full tool results including common scope check and follow-up. This
// is a deterministic byte and call comparison, not a model cost estimate.
func TestMemoryContextStartupCost(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	cache := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	evidence := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "decision", Title: "Cache keys contain digests", Depends: []contract.Ref{cache}},
		contract.ClaimInput{Kind: "observation", Title: "Cache test runs on a synthetic fixture", Support: []contract.Ref{cache}, Depends: []contract.Ref{cache}})
	var task contract.TaskResult
	cp := contract.Checkpoint{Objective: "Migrate the cache", NextAction: "Run the cache suite", Decisions: evidence,
		Completed: []string{"Track the old layout", "Measure the old hit rate"}, Remaining: []string{"Check reuse after migration", "Remove the old fixture"}}
	e.must(e.alpha, checkpointJSON(t, cp), "task", "create", "--title", "Issue #12 cache migration", "--checkpoint-stdin").into(t, &task)
	cs := contextMCP(t, e, e.alpha, nil)
	type cost struct{ calls, bytes int }
	call := func(c *cost, tool string, req, response any) {
		t.Helper()
		c.calls++
		c.bytes += len(recallMCP(t, t.Context(), cs, tool, req, response))
	}
	var legacy, preview cost
	var status struct {
		Scope *contract.ScopeInfo `json:"scope"`
	}
	var tasks contract.TaskResult
	var search contract.SearchResult
	var resume contract.ResumeResult
	var context contract.ContextResult
	call(&legacy, "memory_status", contract.StatusRequest{}, &status)
	call(&legacy, "memory_task", contract.TaskRequest{Action: "list"}, &tasks)
	call(&legacy, "memory_search", contract.SearchRequest{Query: "cache"}, &search)
	call(&legacy, "memory_task", mcpbridge.TaskInput{TaskRequest: contract.TaskRequest{Action: "resume", TaskID: task.Task.ID}}, &resume)
	call(&preview, "memory_status", contract.StatusRequest{}, &status)
	call(&preview, "memory_context", contract.ContextRequest{TaskID: task.Task.ID, Query: "Continue issue #12 cache"}, &context)
	if context.Context == nil || context.Context.Task == nil || context.Context.Task.Objective != cp.Objective ||
		context.Context.Task.NextAction != resume.NextAction || !slices.Equal(sortedRecall(contextIDs(context.Context)), sortedRecall(evidence)) ||
		!slices.Equal(sortedRecall(ids(search.Items)), sortedRecall(evidence)) || resume.Task.ID != task.Task.ID {
		t.Fatalf("arms did not surface the same requested task and evidence: %+v, %+v", context.Context, resume)
	}
	t.Logf("preview only, including scope check: startup %d calls/%d bytes, context %d calls/%d bytes", legacy.calls, legacy.bytes, preview.calls, preview.bytes)
	legacyPreview := legacy
	for _, arm := range []*cost{&legacy, &preview} {
		var read contract.ReadResult
		var checked contract.EvidenceResult
		call(arm, "memory_read", contract.ReadRequest{IDs: evidence}, &read)
		call(arm, "memory_evidence", contract.EvidenceRequest{ID: evidence[0]}, &checked)
		if len(read.Records) != 2 || checked.Applicability != "current" {
			t.Fatalf("drill-down failed: %+v %+v", read, checked)
		}
	}
	t.Logf("with the same batch read and evidence check: startup %d calls/%d bytes, context %d calls/%d bytes", legacy.calls, legacy.bytes, preview.calls, preview.bytes)
	t.Logf("if only the context arm needs those follow-ups: startup %d calls/%d bytes, context %d calls/%d bytes", legacyPreview.calls, legacyPreview.bytes, preview.calls, preview.bytes)
	if preview.calls != 4 || legacy.calls != 6 || preview.bytes >= legacy.bytes {
		t.Fatalf("expected a smaller response sum on this fixture: %+v vs %+v", preview, legacy)
	}
}
