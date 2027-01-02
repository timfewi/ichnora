//go:build linux

package integration

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
	"github.com/timfewi/ichnora/internal/service"
	"github.com/timfewi/ichnora/internal/store"
)

func (e *testEnv) recover(dir string, args ...string) contract.RecoverResult {
	e.t.Helper()
	var out contract.RecoverResult
	e.must(dir, "", append([]string{"recover"}, args...)...).into(e.t, &out)
	return out
}

func (e *testEnv) count(query string, args ...any) int {
	e.t.Helper()
	db := e.openStored()
	defer db.Close()
	var n int
	if err := db.QueryRow(query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// lostWrapper starts a recorded run in a separate process and kills only the
// wrapper once its child is running.
func lostWrapper(t *testing.T, e *testEnv, dir string, args ...string) {
	t.Helper()
	requirePeerHandles(t)
	input, hold, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	defer hold.Close()
	cmd := freshCommand(t, e, append(append([]string{"run"}, args...), "--", "sh", "-c", "echo SECRET-STDOUT; read line", "SECRET-ARGV")...)
	cmd.Dir, cmd.Stdin = dir, input
	cmd.Env = append(cmd.Env, "PATH="+os.Getenv("PATH"))
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if err := stdout.(*os.File).SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "SECRET-STDOUT\n" {
		t.Fatalf("child did not start: %q %v", line, err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err == nil {
		t.Fatal("expected a killed wrapper")
	}
}

func recoverableStep(next string) contract.Checkpoint {
	return contract.Checkpoint{
		Objective: "Keep the cache correct", NextAction: next,
		Completed: []string{"Read the parser"}, Remaining: []string{"Compare the output"}, Blockers: []string{"Fixture review"},
		WorkingSet: &contract.WorkingSet{Step: "inspect", Required: []contract.Requirement{exactRef("impl", "parser/cache.go", 4, 4)}},
	}
}

// The synthetic example is part of the documented contract. Replace only
// generated values, so a changed field or omission fails here.
var generated = []struct{ pattern, with string }{
	{`(prj|wt|tsk|ckp|clm|run)_[a-f0-9]{16,}`, "${1}_example"},
	{`\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(\.\d+)?Z`, "2026-01-02T03:04:05Z"},
	{`"(project_id|worktree|worktree_id|project)":"[^"]*"`, `"$1":"example"`},
}

func TestRecoverAfterRelocationWithFreshClients(t *testing.T) {
	e := packetEnv(t)
	project := e.enroll(e.alpha)
	scope := checkoutScope(t, e, e.alpha)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Key the cache by digest", Status: "observed",
		Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	cp := recoverableStep("Check the cache digest")
	cp.Decisions = []string{claim}
	cp.Verification = []contract.Verification{{Check: "unit", Outcome: "passed", Inputs: contract.VerificationInput{Files: map[string]string{"parser/cache.go": sha(t, filepath.Join(e.alpha, "parser/cache.go"))}}}}
	task := writeStep(t, e, cp)
	lostWrapper(t, e, e.alpha, "verify", "--task", task.ID, "--record", "--event", "session-1", "--expected-revision", "1")

	before := e.recover(e.alpha, "--latest")
	if before.Selection != "selected" || before.Status != "unknown" || !slices.Equal(before.Attention, []string{"run_after_checkpoint", "run_outcome_unknown"}) {
		t.Fatalf("lost wrapper: %+v", before)
	}
	history := e.historyRows()
	moved := filepath.Join(e.ws, "moved")
	e.stop()
	if err := os.Rename(e.alpha, moved); err != nil {
		t.Fatal(err)
	}
	e.start()
	if got := e.cli(moved, "", "recover", "--latest"); got.errCode() != contract.CodeOutOfScope {
		t.Fatalf("moved checkout recovered without confirmation: %s", got.Raw)
	}
	e.relocate(project, "", scope.Worktree+"="+moved)
	if e.historyRows() != history {
		t.Fatal("relocation rewrote history")
	}
	mkRepo(t, e.alpha, strings.Repeat("c", 40)) // An unrelated replacement.
	if got := e.recover(e.alpha, "--latest"); got.Selection != "none" || got.Scope.Worktree == scope.Worktree {
		t.Fatalf("replacement inherited work: %+v", got)
	}

	history = e.historyRows()
	e.alpha = moved
	var fresh contract.RecoverResult
	cli := freshCLI(t, e, "", "recover", "--task", task.ID, "--max-bytes", "8192")
	cli.into(t, &fresh)
	if fresh.Task.ID != task.ID || fresh.Task.Revision != task.Revision || fresh.Scope.Worktree != scope.Worktree ||
		fresh.Checkpoint.ID != before.Checkpoint.ID || fresh.NextAction != "Check the cache digest" ||
		!slices.Equal(fresh.Checkpoint.Decisions, []string{claim}) || fresh.WorkingSet.Status != "ready" || fresh.WorkingSet.Covered != 1 {
		t.Fatalf("accepted state changed: %s", cli.Raw)
	}
	if len(fresh.Runs) != 1 || fresh.Runs[0].Outcome != "unknown" || fresh.Runs[0].Reason != "wrapper_exited" || fresh.Runs[0].Revision != 1 {
		t.Fatalf("recorded run: %+v", fresh.Runs)
	}
	cs := checkedMCP(t, e, fresh.Scope)
	for _, args := range []map[string]any{{"action": "recover"}, {"action": "recover", "task_id": task.ID}} {
		args["max_bytes"] = 8192
		if raw := recallMCP(t, t.Context(), cs, "memory_task", args, &contract.RecoverResult{}); raw != cli.Raw {
			t.Fatalf("CLI and MCP differ\n%s\n%s", cli.Raw, raw)
		}
	}
	if e.historyRows() != history {
		t.Fatal("recovery rewrote history")
	}
	for _, leaked := range []string{"SECRET-STDOUT", "SECRET-ARGV"} {
		for _, file := range []string{service.DatabaseName, service.DatabaseName + "-wal"} {
			if data, _ := os.ReadFile(filepath.Join(e.state, file)); strings.Contains(string(data), leaked) {
				t.Fatalf("%s recorded in %s", leaked, file)
			}
		}
	}

	for _, budget := range []int{1400, 1800} {
		small := e.must(e.alpha, "", "recover", "--task", task.ID, "--max-bytes", strconv.Itoa(budget))
		var got contract.RecoverResult
		small.into(t, &got)
		if len(small.Raw) > budget || got.Omitted == 0 || got.Complete || got.Status != fresh.Status || !slices.Equal(got.Attention, fresh.Attention) || got.NextAction != fresh.NextAction {
			t.Fatalf("budget %d: %s", budget, small.Raw)
		}
	}
	if r := e.cli(e.alpha, "", "recover", "--task", task.ID, "--max-bytes", "1024"); !r.OK && (r.errCode() != contract.CodeInsufficientBudget || r.Error.MinBytes <= 1024) || len(r.Raw) > 1024 {
		t.Fatalf("smallest budget: %s", r.Raw)
	}

	example := cli.Raw
	for _, g := range generated {
		example = regexp.MustCompile(g.pattern).ReplaceAllString(example, g.with)
	}
	want, err := os.ReadFile(filepath.Join(testdataAbs, "recovery.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got, golden any
	if json.Unmarshal([]byte(example), &got) != nil || json.Unmarshal(want, &golden) != nil {
		t.Fatal("invalid example")
	}
	a, _ := json.MarshalIndent(got, "", "  ")
	b, _ := json.MarshalIndent(golden, "", "  ")
	if string(a) != string(b) {
		t.Fatalf("documented example differs:\n%s", a)
	}
}

func TestRecoverSeparatesOutcomes(t *testing.T) {
	source := filepath.Join("parser", "cache.go")
	pass := []string{"--", "true"}
	for _, tt := range []struct {
		name      string
		change    func(*testing.T, *testEnv, contract.Task)
		status    string
		attention string
	}{
		{"untouched", func(*testing.T, *testEnv, contract.Task) {}, "verified", ""},
		{"stale file", func(t *testing.T, e *testEnv, _ contract.Task) {
			writeFile(t, filepath.Join(e.alpha, source), "package parser\n\n// Changed.\nfunc Key() string { return \"v2\" }\n")
		}, "stale", "check_stale working_set_stale"},
		{"partial write", func(t *testing.T, e *testEnv, _ contract.Task) {
			writeFile(t, filepath.Join(e.alpha, source), "package par")
		}, "stale", "check_stale working_set_stale"},
		{"missing file", func(t *testing.T, e *testEnv, _ contract.Task) {
			if err := os.Remove(filepath.Join(e.alpha, source)); err != nil {
				t.Fatal(err)
			}
		}, "unknown", "check_unverified working_set_missing"},
		{"progress changed", func(t *testing.T, e *testEnv, _ contract.Task) {
			writeFile(t, filepath.Join(e.alpha, "PROGRESS.md"), "human edit\n")
		}, "stale", "progress_changed"},
		{"signal", func(t *testing.T, e *testEnv, task contract.Task) {
			e.cli(e.alpha, "", "run", "verify", "--task", task.ID, "--record", "--", "sh", "-c", "kill -TERM $$")
		}, "interrupted", "run_after_checkpoint run_interrupted"},
		{"lost client", func(t *testing.T, e *testEnv, task contract.Task) {
			lostWrapper(t, e, e.alpha, "verify", "--task", task.ID, "--record")
		}, "unknown", "run_after_checkpoint run_outcome_unknown"},
		{"failed run", func(t *testing.T, e *testEnv, task contract.Task) {
			if r := e.cli(e.alpha, "", "run", "verify", "--task", task.ID, "--record", "--", "sh", "-c", "exit 3"); r.Code != 3 {
				t.Fatal("exit status lost", r.Code)
			}
		}, "verified", "run_after_checkpoint run_failed"},
		{"missing job", func(t *testing.T, e *testEnv, task contract.Task) {
			e.cli(e.alpha, "", append([]string{"run", "verify", "--task", task.ID, "--record"}, pass...)...)
			for i := range contract.MaxJobs {
				e.cli(e.alpha, "", append([]string{"run", fmt.Sprintf("other-%d", i)}, pass...)...)
			}
		}, "unknown", "run_after_checkpoint run_record_missing"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e := packetEnv(t)
			writeFile(t, filepath.Join(e.alpha, "PROGRESS.md"), "notes\n")
			cp := recoverableStep("Check the cache digest")
			cp.Verification = []contract.Verification{{Check: "unit", Outcome: "passed", Inputs: contract.VerificationInput{Files: map[string]string{source: sha(t, filepath.Join(e.alpha, source))}}}}
			task := writeStep(t, e, cp, "--progress-ref", "PROGRESS.md")
			tt.change(t, e, task)
			got := e.recover(e.alpha, "--latest")
			if got.Status != tt.status || strings.Join(got.Attention, " ") != tt.attention {
				t.Fatalf("got %s %v", got.Status, got.Attention)
			}
			// An older pass is history unless its exact inputs still match.
			current := slices.ContainsFunc(got.Lines, func(l contract.Line) bool { return l.Section == "check" })
			if current != !strings.Contains(tt.attention, "check_") {
				t.Fatalf("check freshness: %+v", got.Lines)
			}
			if got.Task.Revision != 1 || got.Checkpoint.Revision != 1 || e.count("SELECT count(*) FROM checkpoints") != 1 {
				t.Fatal("recovery changed the task")
			}
			// Stock resume keeps its shape and content.
			var resumed contract.ResumeResult
			e.must(e.alpha, "", "resume", task.ID).into(t, &resumed)
			a, _ := json.Marshal(resumed.Lines)
			b, _ := json.Marshal(got.Lines)
			if string(a) != string(b) || resumed.NextAction != got.NextAction {
				t.Fatalf("resume and recovery differ\n%s\n%s", a, b)
			}
		})
	}
}

func TestRecoverSelection(t *testing.T) {
	e := packetEnv(t)
	if got := e.recover(e.alpha, "--latest"); got.Selection != "none" || got.ResumeResult != nil || got.Candidates.Total != 0 {
		t.Fatalf("empty: %+v", got)
	}
	linked := filepath.Join(e.ws, "linked")
	writeFile(t, filepath.Join(e.alpha, ".git/worktrees/linked/HEAD"), strings.Repeat("a", 40)+"\n")
	writeFile(t, filepath.Join(e.alpha, ".git/worktrees/linked/commondir"), "../..\n")
	if err := os.MkdirAll(linked, 0o755); err != nil {
		t.Fatal(err)
	}
	repairLink(t, e.alpha, linked, "linked")
	var elsewhere contract.TaskResult
	e.must(linked, "", "task", "create", "--title", "Private linked work").into(t, &elsewhere)
	first := writeStep(t, e, contract.Checkpoint{NextAction: "First"})
	if got := e.recover(e.alpha, "--latest"); got.Selection != "selected" || got.Task.ID != first.ID {
		t.Fatalf("other worktree made the selection ambiguous: %+v", got)
	}
	for _, args := range [][]string{{"--task", elsewhere.Task.ID}, {"--task", "tsk_missing"}} {
		if r := e.cli(e.alpha, "", append([]string{"recover"}, args...)...); r.errCode() != contract.CodeNotFound || strings.Contains(r.Raw, "Private") {
			t.Fatalf("cross-worktree recovery: %s", r.Raw)
		}
	}
	ids := []string{first.ID}
	for range 6 {
		ids = append(ids, writeStep(t, e, contract.Checkpoint{NextAction: "Later"}).ID)
	}
	e.stop()
	e.execStoredFixture("UPDATE tasks SET updated_at = (SELECT min(updated_at) FROM tasks)") // Ties.
	e.start()
	cs := checkedMCP(t, e, checkoutScope(t, e, e.alpha))
	var seen []string
	cursor := ""
	for page := 0; ; page++ {
		args := []string{"--latest", "--limit", "3"}
		in := map[string]any{"action": "recover", "limit": 3}
		if cursor != "" {
			args, in["cursor"] = append(args, "--cursor", cursor), cursor
		}
		raw := e.must(e.alpha, "", append([]string{"recover"}, args...)...)
		var got contract.RecoverResult
		raw.into(t, &got)
		if mcp := recallMCP(t, t.Context(), cs, "memory_task", in, &contract.RecoverResult{}); mcp != raw.Raw {
			t.Fatal("page parity")
		}
		if got.Selection != "ambiguous" || got.ResumeResult != nil || got.Candidates.Total != 7 || strings.Contains(raw.Raw, "Private") {
			t.Fatalf("page %d: %s", page, raw.Raw)
		}
		for _, c := range got.Candidates.Tasks {
			seen = append(seen, c.ID)
		}
		if cursor = got.Candidates.NextCursor; cursor == "" {
			break
		}
	}
	slices.Sort(ids)
	if !slices.Equal(seen, ids) {
		t.Fatalf("pages omit or repeat ties: %v", seen)
	}
	small := e.must(e.alpha, "", "recover", "--latest", "--max-bytes", "1024")
	var bounded contract.RecoverResult
	small.into(t, &bounded)
	if len(small.Raw) > 1024 || bounded.Selection != "ambiguous" || bounded.Candidates.Complete || bounded.Candidates.OmittedBudget == 0 {
		t.Fatalf("bounded page: %s", small.Raw)
	}
	for _, id := range ids[1:] {
		e.must(e.alpha, "", "task", "transition", id, "--expected-revision", "1", "--to", "completed", "--reason", "done")
	}
	if got := e.recover(e.alpha, "--latest"); got.Selection != "selected" || got.Task.ID != ids[0] {
		t.Fatalf("closed tasks remain eligible: %+v", got)
	}
	if got := e.recover(e.alpha, "--task", ids[1]); got.Status != "closed" || got.NextAction != "" || got.Task.State != "completed" {
		t.Fatalf("closed task: %+v", got)
	}
	reader := server.Client{Socket: e.cfg.AgentSocket, Role: "reader"}
	for _, req := range []contract.RecoverRequest{{}, {Latest: true, TaskID: first.ID}, {TaskID: first.ID, Limit: 1}} {
		if _, err := reader.Call(t.Context(), "recover", req); err == nil || err.Code != contract.CodeInvalid {
			t.Fatalf("accepted %+v: %v", req, err)
		}
	}
	if r := e.cli(e.root, "", "recover", "--latest"); r.errCode() != contract.CodeOutOfScope {
		t.Fatalf("no scope: %s", r.Raw)
	}
	project := checkoutScope(t, e, e.alpha).ProjectID
	e.must(e.root, "", "withdraw", project)
	for _, args := range [][]string{{"recover", "--latest"}, {"recover", "--task", first.ID}} {
		if r := e.cli(e.alpha, "", args...); r.errCode() != contract.CodeOutOfScope {
			t.Fatalf("withdrawn: %s", r.Raw)
		}
	}
	if reply, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_task", Arguments: map[string]any{"action": "recover"}}); err != nil || !reply.IsError {
		t.Fatal("withdrawn bridge still recovers", err)
	}
}

func TestRecordedRunsAreIdempotentAndBounded(t *testing.T) {
	e := packetEnv(t)
	task := writeStep(t, e, recoverableStep("Check"))
	ran := filepath.Join(e.root, "ran")
	record := func(extra ...string) int {
		args := append([]string{"run", "verify", "--task", task.ID}, extra...)
		return e.cli(e.alpha, "", append(args, "--", "sh", "-c", "echo x >> "+ran)...).Code
	}
	runs := func() int { data, _ := os.ReadFile(ran); return strings.Count(string(data), "x") }

	if record() != 0 || e.count("SELECT count(*) FROM run_markers") != 0 {
		t.Fatal("an ordinary run was recorded")
	}
	if record("--record", "--event", "deploy-1", "--expected-revision", "1") != 0 || record("--record", "--event", "deploy-1") != 5 || runs() != 2 {
		t.Fatal("a repeated event started the command again")
	}
	// Concurrent deliveries of one event have exactly one winner.
	var wg sync.WaitGroup
	var mu sync.Mutex
	started := 0
	for range 8 {
		wg.Go(func() {
			cmd := freshCommand(t, e, "run", "verify", "--task", task.ID, "--record", "--event", "race", "--", "true")
			cmd.Env = append(cmd.Env, "PATH="+os.Getenv("PATH"))
			if cmd.Run() == nil {
				mu.Lock()
				started++
				mu.Unlock()
			}
		})
	}
	wg.Wait()
	if started != 1 {
		t.Fatalf("%d winners", started)
	}
	// Human edits during a run win. Completion never writes the checkpoint.
	cl := server.Client{Socket: e.cfg.AgentSocket}
	raw, problem := cl.Call(t.Context(), "track", contract.TrackRequest{Action: "start", Name: "slow", TaskID: task.ID, Record: true})
	var start struct{ Result contract.TrackReceipt }
	if problem != nil || json.Unmarshal(raw, &start) != nil {
		t.Fatal(problem)
	}
	if got := e.recover(e.alpha, "--latest"); !slices.Contains(got.Attention, "run_in_progress") || got.Runs[0].Outcome != "running" {
		t.Fatalf("running: %+v", got.Runs)
	}
	edited := amendStep(t, e, task, contract.Checkpoint{NextAction: "Human decision"})
	zero := 0
	finish := contract.TrackRequest{Action: "finish", ID: start.Result.ID, Token: start.Result.Token, Exit: &zero}
	for range 2 {
		if _, err := cl.Call(t.Context(), "track", finish); err != nil {
			t.Fatal(err)
		}
	}
	got := e.recover(e.alpha, "--latest")
	if got.NextAction != "Human decision" || got.Task.Revision != edited.Revision || slices.Contains(got.Attention, "run_after_checkpoint") {
		t.Fatalf("completion overwrote an edit: %+v", got)
	}
	if record("--record", "--expected-revision", "1") != 5 || runs() != 2 {
		t.Fatal("stale revision started a command")
	}
	for _, bad := range [][]string{{"--event", "x"}, {"--expected-revision", "2"}, {"--record", "--event", "not a key"}, {"--record", "--event", ""}, {"--record", "--expected-revision", "0"}} {
		if record(bad...) == 0 {
			t.Fatalf("accepted %v", bad)
		}
	}
	raw, problem = cl.Call(t.Context(), "track", contract.TrackRequest{Action: "start", Name: "long", TaskID: task.ID, Record: true, Event: "long"})
	if problem != nil || json.Unmarshal(raw, &start) != nil {
		t.Fatal(problem)
	}
	for i := range contract.MaxRunMarkers + 3 {
		if record("--record", "--event", "many-"+strconv.Itoa(i)) != 0 {
			t.Fatal("record", i)
		}
	}
	// A running command keeps its key while newer runs come and go.
	if record("--record", "--event", "long") != 5 {
		t.Fatal("a running event started twice")
	}
	if _, err := cl.Call(t.Context(), "track", contract.TrackRequest{Action: "finish", ID: start.Result.ID, Token: start.Result.Token, Exit: &zero}); err != nil {
		t.Fatal(err)
	}
	if n := e.count("SELECT count(*) FROM run_markers"); n != contract.MaxRunMarkers {
		t.Fatalf("%d markers", n)
	}
	if e.count("SELECT count(*) FROM checkpoints") != 2 || e.count("SELECT count(*) FROM run_markers WHERE outcome = ''") != 0 {
		t.Fatal("recording duplicated progress")
	}
	e.must(e.alpha, "", "task", "transition", task.ID, "--expected-revision", "2", "--to", "completed", "--reason", "done")
	if record("--record") != 5 {
		t.Fatal("recorded on a closed task")
	}
	preview := struct {
		Confirm string         `json:"confirm"`
		Counts  map[string]int `json:"counts"`
	}{}
	project := checkoutScope(t, e, e.alpha).ProjectID
	e.must(e.root, "", "retention", "preview", "--selector", "project", "--target", project).into(t, &preview)
	if preview.Counts["run_markers"] != contract.MaxRunMarkers {
		t.Fatalf("erasure preview omits markers: %+v", preview.Counts)
	}
	e.must(e.root, "", "retention", "apply", "--selector", "project", "--target", project, "--confirm", preview.Confirm)
	if e.count("SELECT count(*) FROM run_markers") != 0 {
		t.Fatal("explicit erasure kept markers")
	}
}

// Nothing hidden, contradictory or skipped may look verified.
func TestRecoverDoubtsUnconfirmedEvidence(t *testing.T) {
	e := packetEnv(t)
	depends := []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}
	claims := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "decision", Title: "Key by digest", Status: "observed", Depends: depends},
		contract.ClaimInput{Kind: "decision", Title: "Temporary rule", Status: "observed", Depends: depends})
	check := func(outcome string) contract.Checkpoint {
		return contract.Checkpoint{NextAction: "Check " + outcome, Verification: []contract.Verification{{Check: "unit", Outcome: outcome,
			Inputs: contract.VerificationInput{Files: map[string]string{"parser/cache.go": sha(t, filepath.Join(e.alpha, "parser/cache.go"))}}}}}
	}
	task := writeStep(t, e, check("skipped"))
	expect := func(step, status string, codes ...string) {
		t.Helper()
		got := e.recover(e.alpha, "--latest")
		if got.Status != status || !slices.Equal(got.Attention, codes) {
			t.Fatalf("%s: %s %v", step, got.Status, got.Attention)
		}
	}
	expect("skipped", "unknown", "check_skipped", "nothing_verified")
	task = amendStep(t, e, task, check("failed"))
	expect("failed", "unknown", "check_failed", "nothing_verified")

	next := check("passed")
	next.Decisions = claims
	next.WorkingSet = &contract.WorkingSet{Step: "inspect", Required: []contract.Requirement{exactRef("impl", "parser/cache.go", 4, 4)},
		Optional: []contract.Requirement{{ID: "rule", Fidelity: "claim", ClaimID: claims[0]}}}
	task = amendStep(t, e, task, next)
	expect("passed", "verified")
	var preview struct{ Confirm string }
	args := []string{"--selector", "claim", "--target", claims[1]}
	e.must(e.root, "", append([]string{"retention", "preview"}, args...)...).into(t, &preview)
	e.must(e.root, "", append([]string{"retention", "apply", "--confirm", preview.Confirm}, args...)...)
	expect("hidden decision", "unknown", "decision_unavailable")

	// Drop the decision link, so only the optional input shows the conflict.
	amendStep(t, e, task, contract.Checkpoint{Decisions: []string{}})
	expect("no decisions", "verified")
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Key by path", Status: "observed", Contradicts: []string{claims[0]}, Depends: depends})
	expect("conflict", "conflict", "evidence_conflict")
}

func TestRecoverSurvivesServiceLossAndRestore(t *testing.T) {
	e := packetEnv(t)
	e.stop()
	process := startServiceProcess(t, e)
	task := writeStep(t, e, recoverableStep("Check"))
	raw, problem := server.Client{Socket: e.cfg.AgentSocket}.Call(t.Context(), "track", contract.TrackRequest{Action: "start", Name: "verify", TaskID: task.ID, Record: true, Event: "one"})
	if problem != nil {
		t.Fatal(problem, string(raw))
	}
	backup := filepath.Join(e.root, "snapshot.db")
	e.must(e.root, "", "backup", backup)
	process.kill(t)
	e.start()
	if got := e.recover(e.alpha, "--latest"); got.Task.ID != task.ID || got.NextAction != "Check" || len(got.Runs) != 1 {
		t.Fatalf("after a service crash: %+v", got)
	}
	e.stop()
	var stderr strings.Builder
	if code := service.Restore(e.cfgPath, backup, &strings.Builder{}, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	e.start()
	got := e.recover(e.alpha, "--latest")
	if got.Status != "unknown" || got.Runs[0].Outcome != "unknown" || got.Runs[0].Reason != "restored" {
		t.Fatalf("after a restore: %s %+v", got.Status, got.Runs)
	}
	e.stop()
	e.execStoredFixture("UPDATE run_markers SET revision = 99")
	if _, err := store.Verify(t.Context(), filepath.Join(e.state, service.DatabaseName)); err == nil {
		t.Fatal("accepted a marker for an unreached revision")
	}
	e.start()
}
