package integration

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

func contextMCP(t *testing.T, e *testEnv, dir string) *mcp.ClientSession {
	t.Helper()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	srv := mcpbridge.Server("test", server.Client{Socket: e.cfg.AgentSocket})
	cs, closeSession := connectMCP(t, t.Context(), srv, &mcp.Implementation{Name: "context-fixture", Version: "1"})
	t.Cleanup(closeSession)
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
	cs := contextMCP(t, e, e.alpha)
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

func TestMemoryContextReportsStaleMatches(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	rule := contract.Ref{Kind: "file", Path: "rule.txt"}
	writeFile(t, filepath.Join(e.alpha, rule.Path), "one\n")
	old := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "decision", Title: "Runner renamed to checkrunner", Depends: []contract.Ref{rule}},
		contract.ClaimInput{Kind: "decision", Title: "Checkrunner uses one manifest", Depends: []contract.Ref{rule}},
		contract.ClaimInput{Kind: "decision", Title: "Lighthouse color", Body: "Seen next to the checkrunner hangar.", Depends: []contract.Ref{rule}})
	count := func(query string) contract.ContextResult {
		t.Helper()
		var got contract.ContextResult
		e.must(e.alpha, "", "context", query).into(t, &got)
		return got
	}
	if got := count("checkrunner manifest"); got.Stale != 0 || got.Context == nil {
		t.Fatalf("current claims reported as stale: %+v", got)
	}
	writeFile(t, filepath.Join(e.alpha, rule.Path), "two\n")
	if got := count("renamed checkrunner manifest"); got.Stale != 2 || got.Context != nil {
		t.Fatalf("want two stale matches and no preview, got %+v", got)
	}
	for _, query := range []string{"what is it", "the at"} {
		if got := count(query); got.Stale != 0 {
			t.Fatalf("common words %q report %d stale claims", query, got.Stale)
		}
	}
	// The second word occurs only in the text of one claim.
	for _, query := range []string{"submarine", "hangar"} {
		if got := count(query); got.Stale != 0 {
			t.Fatalf("query %q reports %d stale claims", query, got.Stale)
		}
	}
	// A claim about a requested file is never a weak match.
	var named contract.ContextResult
	if e.must(e.alpha, "", "context", "hangar", "--file", rule.Path).into(t, &named); named.Stale != 1 {
		t.Fatalf("a stale claim about the requested file must count, got %+v", named)
	}
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Runner is now called checkrunner",
		ExpiresAt: "2099-01-01T00:00:00Z", Supersedes: old[:1]})
	if got := count("renamed checkrunner manifest"); got.Stale != 1 || got.Context == nil {
		t.Fatalf("replaced claims must not count, got %+v", got)
	}

	// A selected task lists all its claims, but only matching ones count.
	var task contract.ResumeResult
	e.must(e.alpha, "{}", "task", "create", "--title", "Runner work", "--checkpoint-stdin").into(t, &task)
	writeFile(t, filepath.Join(e.alpha, "gone.txt"), "one\n")
	gone := []contract.Ref{{Kind: "file", Path: "gone.txt"}}
	e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "decision", Title: "Harbor crane limit", TaskID: task.Task.ID, Depends: gone},
		contract.ClaimInput{Kind: "decision", Title: "Harbor crane schedule", TaskID: task.Task.ID, Depends: gone, ValidFrom: "2098-01-01T00:00:00Z"},
		contract.ClaimInput{Kind: "decision", Title: "Harbor crane idea", TaskID: task.Task.ID},
		contract.ClaimInput{Kind: "decision", Title: "Tidal gate", TaskID: task.Task.ID, Depends: gone})
	if err := os.Remove(filepath.Join(e.alpha, "gone.txt")); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"context", "harbor crane"}, {"context", "harbor crane", "--task", task.Task.ID}} {
		var got contract.ContextResult
		if e.must(e.alpha, "", args...).into(t, &got); got.Stale != 1 {
			t.Fatalf("%v: only the claim with the deleted file needs review, got %+v", args, got)
		}
	}
	// The identifier selects claims. The other words of an objective only rank them.
	for objective, want := range map[string]int{"update Qwen4 harbor crane limit": 0, "update harbor crane limit": 1} {
		for _, args := range [][]string{nil, {"--task", task.Task.ID}} {
			var got contract.ContextResult
			if e.must(e.alpha, "", append([]string{"context", "--objective", objective}, args...)...).into(t, &got); got.Stale != want {
				t.Fatalf("%q %v: want %d stale claims, got %+v", objective, args, want, got)
			}
		}
	}
	// All words of an objective decide whether a match is weak, as when ranking.
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Canal lock limit", Body: "Applies to Qwen4.", Depends: []contract.Ref{rule}})
	writeFile(t, filepath.Join(e.alpha, rule.Path), "three\n")
	for objective, want := range map[string]int{"Qwen4 canal lock": 1, "Qwen4 pontoon bridge": 0} {
		var got contract.ContextResult
		if e.must(e.alpha, "", "context", "--objective", objective).into(t, &got); got.Stale != want {
			t.Fatalf("%q: want %d stale claims, got %+v", objective, want, got)
		}
	}
	// A conflict stays in the preview with its failed check, so it is not left out.
	first := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Lantern oil limit", Body: "Ten.", ExpiresAt: "2099-01-01T00:00:00Z"})
	second := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Lantern oil limit", Body: "Twenty.", Depends: []contract.Ref{rule}, Contradicts: first})
	writeFile(t, filepath.Join(e.alpha, rule.Path), "four\n")
	conflict := count("lantern oil")
	if conflict.Stale != 0 || conflict.Context == nil || !slices.ContainsFunc(conflict.Context.Items, func(item contract.ContextItem) bool {
		return item.ID == second[0] && item.Group == "conflict" && item.ReasonCode == "file_digest_changed"
	}) {
		t.Fatalf("a stale conflict must be shown and not counted, got %+v", conflict.Context)
	}
	var followed contract.ContextResult
	if e.must(e.alpha, "", "context", "submarine", "--question", "What is the harbor crane limit?").into(t, &followed); followed.Stale != 0 {
		t.Fatalf("a follow-up lookup must not add to the count, got %+v", followed)
	}

	// Of two claims with one matching word, only the one about the named symbol counts.
	source := filepath.Join(e.alpha, "store.go")
	writeFile(t, source, "package store\n\ntype Sprocket struct{ ID int }\n")
	e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "decision", Title: "First storage rule", Body: "Applies to a Sprocket.", Depends: []contract.Ref{{Kind: "ast", Path: "store.go", Symbol: "Sprocket"}}},
		contract.ClaimInput{Kind: "decision", Title: "Second storage rule", Body: "Applies to a Sprocket.", Depends: []contract.Ref{{Kind: "file", Path: "store.go"}}})
	writeFile(t, source, "package store\n\ntype Sprocket struct{ ID string }\n")
	if got := count("Sprocket"); got.Stale != 1 {
		t.Fatalf("want only the stale claim about the symbol, got %+v", got)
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
	cs := contextMCP(t, e, e.beta)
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

func TestMemoryContextTaskPreviewDoesNotWrite(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta)
	cache := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	good := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Parser keys contain digests", Depends: []contract.Ref{cache}})[0]
	var target contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, contract.Checkpoint{Objective: "Migrate parser cache", NextAction: "Verify the digest key", Decisions: []string{good}}),
		"task", "create", "--title", "Issue #12", "--checkpoint-stdin").into(t, &target)
	before := e.must(e.alpha, "", "task", "list").Raw
	cs := contextMCP(t, e, e.alpha)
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
	if after := e.must(e.alpha, "", "task", "list").Raw; after != before {
		t.Fatalf("preview changed task state: %s vs %s", after, before)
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
	cs := contextMCP(t, e, e.alpha)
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

func TestMemoryContextObjective(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	dep := []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}
	seed := func(title string) string {
		return e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: title, Support: dep, Depends: dep})[0]
	}
	target := seed("Qwen4 storage cleanup")
	for _, name := range []string{"weights", "indexes", "snapshots"} {
		seed("Remove local model completely including " + name)
	}
	cs := contextMCP(t, e, e.alpha)
	var status struct {
		Features []string `json:"features"`
	}
	e.must(e.alpha, "", "status").into(t, &status)
	if !slices.Contains(status.Features, "context_objective") {
		t.Fatal("objective preview missing from status")
	}
	const goal = "Remove local Qwen4 model completely"
	preview := func(req contract.ContextRequest) ([]string, string) {
		t.Helper()
		var got contract.ContextResult
		raw := recallMCP(t, t.Context(), cs, "memory_context", req, &got)
		var ids []string
		if got.Context != nil {
			for _, item := range got.Context.Items {
				ids = append(ids, item.ID)
			}
		}
		return ids, raw
	}
	before := e.must(e.alpha, "", "task", "list").Raw
	base, _ := preview(contract.ContextRequest{Query: goal})
	ids, raw := preview(contract.ContextRequest{Objective: goal})
	if len(base) != 3 || slices.Contains(base, target) || !slices.Equal(ids, []string{target}) {
		t.Fatalf("expected focused top-three retrieval, query %v objective %v target %s", base, ids, target)
	}
	if cli := e.must(e.alpha, "", "context", "--objective", goal); cli.Raw != raw {
		t.Fatalf("CLI %s differs from MCP %s", cli.Raw, raw)
	}
	for _, pair := range [][2]string{
		{goal, "Qwen4"},
		{strings.Repeat("please ", 40) + goal, "Qwen4"},
		{"Please remove the local model", "remove local model"},
		{"Check missing_key storage cleanup", "missing_key"},
	} {
		_, auto := preview(contract.ContextRequest{Objective: pair[0], MaxBytes: 1024, Files: []string{"parser/cache.go"}})
		_, manual := preview(contract.ContextRequest{Query: pair[1], Question: pair[0], MaxBytes: 1024, Files: []string{"parser/cache.go"}})
		if auto != manual || len(auto) > 1024 || !strings.Contains(auto, "\"context\":") {
			t.Fatalf("goal %q: auto %s manual %s", pair[0], auto, manual)
		}
	}
	for _, name := range []string{"network", "tokens", "limits"} {
		seed("Qwen4 configuration " + name)
	}
	focused, _ := preview(contract.ContextRequest{Objective: "Qwen4 storage cleanup"})
	if len(focused) != 3 || focused[0] != target {
		t.Fatalf("goal failed to disambiguate a shared identifier: %v", focused)
	}
	_, explained := preview(contract.ContextRequest{Objective: "Qwen4 storage cleanup", Explain: true})
	if !strings.Contains(explained, target) || strings.Contains(explained, "Qwen4") {
		t.Fatalf("unexpected explanation: %s", explained)
	}
	// An incidental identifier can dominate a goal. Keep direct queries available
	// and report the comparison without requiring a future selector to miss.
	backup := seed("Snapshot retention policy")
	incidental, _ := preview(contract.ContextRequest{Objective: "Check snapshot retention before removing Qwen4"})
	direct, _ := preview(contract.ContextRequest{Query: "snapshot retention"})
	if len(direct) == 0 || direct[0] != backup {
		t.Fatal("direct query lost the retention policy")
	}
	t.Logf("Incidental identifier: policy in top three with objective=%t, focused query=true", slices.Contains(incidental, backup))
	if after := e.must(e.alpha, "", "task", "list").Raw; after != before {
		t.Fatal("objective preview changed tasks")
	}
	for _, req := range []contract.ContextRequest{
		{Objective: "   "}, {Objective: "!!!"}, {Objective: "___"}, {Objective: strings.Repeat("x", 65)}, {Objective: strings.Repeat("é", 1025)},
		{Objective: goal, Query: "model"}, {Objective: goal, Question: "which model"},
		{Objective: goal, Mode: "shortlist", TaskID: "tsk_example"},
		{Objective: goal, Mode: "working_set", TaskID: "tsk_example"},
	} {
		reply, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_context", Arguments: req})
		if err != nil || !reply.IsError {
			t.Fatalf("invalid objective request %v: %v %v", req, reply, err)
		}
	}
	for _, req := range []contract.ContextRequest{{Objective: "who war"}, {Query: "who war"}, {Objective: "who ❤️"}, {Query: "who ❤️"}} {
		if ids, _ := preview(req); len(ids) != 0 {
			t.Fatalf("common words selected %v", ids)
		}
	}
	writeFile(t, filepath.Join(e.alpha, "parser/cache.go"), "package parser // changed")
	if ids, _ := preview(contract.ContextRequest{Objective: goal}); slices.Contains(ids, target) {
		t.Fatal("stale claim in objective preview")
	}
}
