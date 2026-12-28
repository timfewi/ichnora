//go:build linux

package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func (e *testEnv) checkHandoff(dir, file string, args ...string) contract.HandoffCheck {
	e.t.Helper()
	var out contract.HandoffCheck
	e.must(dir, "", append([]string{"handoff", "check", file}, args...)...).into(e.t, &out)
	return out
}

func createTask(t *testing.T, e *testEnv, dir, title string, cp contract.Checkpoint) contract.Task {
	t.Helper()
	var out contract.TaskResult
	e.must(dir, checkpointJSON(t, cp), "task", "create", "--title", title, "--checkpoint-stdin").into(t, &out)
	return *out.Task
}

// Two projects and a linked worktree move, every client and the service
// restart, and a replacement manager outside of both finds each role again.
func TestHandoffRestartsTwoWorkersAfterMoves(t *testing.T) {
	e := packetEnv(t)
	alpha, beta := e.enroll(e.alpha), e.enroll(e.beta)
	control := filepath.Join(e.ws, "control")
	mkRepo(t, control, strings.Repeat("d", 40))
	createTask(t, e, control, "Control work", contract.Checkpoint{NextAction: "Stay private"})
	linked := filepath.Join(e.ws, "alpha-api")
	admin := filepath.Join(e.alpha, ".git/worktrees/api")
	writeFile(t, filepath.Join(admin, "HEAD"), strings.Repeat("a", 40)+"\n")
	writeFile(t, filepath.Join(admin, "commondir"), "../..\n")
	writeFile(t, filepath.Join(linked, "api.go"), "package api\n")
	repairLink(t, e.alpha, linked, "api")

	shared := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Private rule from alpha", Status: "observed",
		Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	var share struct {
		ID string `json:"id"`
	}
	e.must(e.root, "", "share", shared, "--to", beta).into(t, &share)
	api := createTask(t, e, linked, "Secret API title", contract.Checkpoint{NextAction: "Finish the API", Blockers: []string{"Schema"},
		WorkingSet: &contract.WorkingSet{Step: "api", Required: []contract.Requirement{exactRef("api", "api.go", 1, 1)}}})
	web := createTask(t, e, e.beta, "Secret web title", contract.Checkpoint{NextAction: "Finish the page", Decisions: []string{shared},
		WorkingSet: &contract.WorkingSet{Step: "web", Required: []contract.Requirement{exactRef("readme", "README.md", 1, 1)}}})
	apiScope, webScope := checkoutScope(t, e, linked), checkoutScope(t, e, e.beta)
	alphaScope := checkoutScope(t, e, e.alpha)

	// Each worker exports for itself. The manager merges the files offline.
	private := filepath.Join(e.root, "handoffs")
	if err := os.Mkdir(private, 0o700); err != nil {
		t.Fatal(err)
	}
	apiFile, webFile, merged := filepath.Join(private, "api.json"), filepath.Join(private, "web.json"), filepath.Join(private, "team.json")
	e.must(linked, "", "handoff", "export", apiFile, "--task", api.ID, "--role", "api")
	e.must(e.beta, "", "handoff", "export", webFile, "--task", web.ID, "--role", "web", "--depends-on", "api")
	lostWrapper(t, e, linked, "build", "--task", api.ID, "--record")
	e.recover(linked, "--latest") // Observe the loss before the move.
	history := e.historyRows()
	e.must(e.root, "", "cleanup", "pause")
	e.stop()

	missingConfig := filepath.Join(e.root, "no-such-config.json")
	offline := e.must(e.root, "", "handoff", "assemble", merged, webFile, apiFile, "--config", missingConfig, "--socket", filepath.Join(e.root, "no.sock"))
	var team contract.Handoff
	offline.into(t, &team)
	if len(team.Entries) != 2 || team.Entries[0].Role != "api" || team.Verified || team.MissingRoles != nil {
		t.Fatalf("assembly: %s", offline.Raw)
	}
	payload, err := os.ReadFile(merged)
	if err != nil {
		t.Fatal(err)
	}
	info, _ := os.Stat(merged)
	for _, private := range []string{e.root, "alpha", "beta", "Secret", "Finish", "Private rule", "Schema", "clm_", "ckp_", "run_", "api.go", "build"} {
		if strings.Contains(string(payload), private) {
			t.Fatalf("payload discloses %q: %s", private, payload)
		}
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatal("payload is not private", info.Mode())
	}

	alphaMoved, linkedMoved, betaMoved := filepath.Join(e.ws, "one"), filepath.Join(e.ws, "one-api"), filepath.Join(e.ws, "two")
	for from, to := range map[string]string{e.alpha: alphaMoved, linked: linkedMoved, e.beta: betaMoved} {
		if err := os.Rename(from, to); err != nil {
			t.Fatal(err)
		}
	}
	repairLink(t, alphaMoved, linkedMoved, "api")
	e.start()
	for _, dir := range []string{linkedMoved, betaMoved} {
		if r := e.cli(dir, "", "handoff", "check", merged); r.errCode() != contract.CodeOutOfScope {
			t.Fatalf("a handoff bypassed relocation: %s", r.Raw)
		}
	}
	e.relocate(alpha, "", alphaScope.Worktree+"="+alphaMoved, apiScope.Worktree+"="+linkedMoved)
	e.relocate(beta, "", webScope.Worktree+"="+betaMoved)
	if got := e.historyRows(); got != history {
		t.Fatal("moves rewrote history")
	}

	// The replacement manager is outside of both projects and has no scope.
	if r := e.cli(e.root, "", "handoff", "check", merged); r.errCode() != contract.CodeOutOfScope {
		t.Fatalf("parent directory: %s", r.Raw)
	}
	if r := e.cli(e.ws, "", "recover", "--task", api.ID); r.errCode() != contract.CodeOutOfScope {
		t.Fatalf("parent workspace: %s", r.Raw)
	}
	for _, worker := range []struct {
		dir, role string
		scope     contract.ScopeInfo
		task      contract.Task
		next      string
		attention []string
	}{
		{linkedMoved, "api", apiScope, api, "Finish the API", []string{"run_after_checkpoint", "run_outcome_unknown"}},
		// A recipient cannot confirm a file of the project that shared the claim.
		{betaMoved, "web", webScope, web, "Finish the page", []string{"decision_unverified"}},
	} {
		e.alpha = worker.dir // Fresh processes start in this checkout.
		var check contract.HandoffCheck
		freshCLI(t, e, "", "handoff", "check", merged).into(t, &check)
		if len(check.Entries) != 1 || check.Elsewhere != 1 || check.Scope.Worktree != worker.scope.Worktree {
			t.Fatalf("%s routed to %+v", worker.role, check)
		}
		if got := check.Entries[0]; got.Role != worker.role || got.TaskID != worker.task.ID || got.Result != "current" || got.Recovery != "unknown" || !slices.Equal(got.Attention, worker.attention) {
			t.Fatalf("%s: %+v", worker.role, got)
		}
		var state contract.RecoverResult
		recallMCP(t, t.Context(), checkedMCP(t, e, check.Scope), "memory_task", map[string]any{"action": "recover", "task_id": check.Entries[0].TaskID}, &state)
		if state.NextAction != worker.next || state.Task.Revision != 1 || state.WorkingSet.Status != "ready" {
			t.Fatalf("%s recovered %+v", worker.role, state)
		}
	}

	// An unrelated checkout learns nothing. Revocation applies at once.
	for _, args := range [][]string{{"handoff", "check", merged}, {"recover", "--task", api.ID}, {"recover", "--task", web.ID}} {
		if r := e.cli(control, "", args...); r.OK || strings.Contains(r.Raw, "Secret") || strings.Contains(r.Raw, api.ID) {
			t.Fatalf("control project: %s", r.Raw)
		}
	}
	e.must(e.root, "", "revoke", share.ID)
	revoked := e.checkHandoff(betaMoved, merged, "--role", "web").Entries[0]
	if revoked.Recovery != "unknown" || !slices.Contains(revoked.Attention, "decision_unavailable") || !slices.Equal(revoked.DependsOn, []string{"api"}) {
		t.Fatalf("revoked share: %+v", revoked)
	}
	if r := e.must(betaMoved, "", "recover", "--task", web.ID); strings.Contains(r.Raw, "Private rule") || strings.Contains(r.Raw, shared) {
		t.Fatalf("revoked claim disclosed: %s", r.Raw)
	}
	if !e.cleanup("status").Paused || e.count("SELECT count(*) FROM checkpoints") != 3 || e.count("SELECT count(*) FROM run_markers") != 1 {
		t.Fatal("a handoff changed state or started work")
	}
}

func TestHandoffRechecksStaleAndForgedEntries(t *testing.T) {
	e := packetEnv(t)
	task := writeStep(t, e, contract.Checkpoint{NextAction: "Check"})
	foreign := createTask(t, e, e.beta, "Foreign", contract.Checkpoint{NextAction: "Private"})
	file := filepath.Join(e.root, "export.json")
	e.must(e.alpha, "", "handoff", "export", file, "--task", task.ID, "--role", "api")
	original, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	expect := func(step, result string, revision int64) {
		t.Helper()
		got := e.checkHandoff(e.alpha, file)
		if len(got.Entries) != 1 || got.Entries[0].Result != result || got.Entries[0].Revision != revision {
			t.Fatalf("%s: %+v", step, got.Entries)
		}
	}
	expect("fresh", "current", 1)
	if err := os.WriteFile(file, []byte(strings.Replace(string(original), `"active"`, `"closed"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	expect("forged status", "changed", 1)
	task = amendStep(t, e, task, contract.Checkpoint{NextAction: "Changed"})
	expect("stale export", "changed", 2)
	replace := func(old, with string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(strings.Replace(string(original), old, with, 1)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	replace(`"revision": 1`, `"revision": 9`)
	expect("later revision", "regressed", 2)
	replace(task.ID, foreign.ID)
	expect("task of another project", "unavailable", 0)
	linked := filepath.Join(e.ws, "linked")
	writeFile(t, filepath.Join(e.alpha, ".git/worktrees/linked/HEAD"), strings.Repeat("a", 40)+"\n")
	writeFile(t, filepath.Join(e.alpha, ".git/worktrees/linked/commondir"), "../..\n")
	writeFile(t, filepath.Join(linked, "x"), "x")
	repairLink(t, e.alpha, linked, "linked")
	replace(task.ID, createTask(t, e, linked, "Sibling", contract.Checkpoint{NextAction: "Private"}).ID)
	expect("task of another worktree", "unavailable", 0)
	if r := e.cli(e.alpha, "", "handoff", "check", file, "--role", ""); r.Code != 2 {
		t.Fatalf("empty role widened the check: %s", r.Raw)
	}
	if r := e.cli(e.alpha, "", "handoff", "export", file, "--task", task.ID, "--role", "api"); r.errCode() != contract.CodeConflict {
		t.Fatalf("export replaced a file: %s", r.Raw)
	}
	replace(checkoutScope(t, e, e.alpha).ProjectID, checkoutScope(t, e, e.beta).ProjectID)
	if r := e.cli(e.alpha, "", "handoff", "check", file); r.errCode() != contract.CodeOutOfScope {
		t.Fatalf("forged project: %s", r.Raw)
	}
	replace("", "")
	e.must(e.alpha, "", "task", "transition", task.ID, "--expected-revision", "2", "--to", "completed", "--reason", "done")
	expect("closed", "closed", 3)
	if r := e.cli(e.alpha, "", "handoff", "export", filepath.Join(e.root, "foreign.json"), "--task", foreign.ID, "--role", "x"); r.errCode() != contract.CodeNotFound {
		t.Fatalf("exported a foreign task: %s", r.Raw)
	}
	if e.count("SELECT count(*) FROM checkpoints") != 4 {
		t.Fatal("a check changed a task")
	}
	e.must(e.root, "", "withdraw", checkoutScope(t, e, e.alpha).ProjectID)
	if r := e.cli(e.alpha, "", "handoff", "check", file); r.errCode() != contract.CodeOutOfScope {
		t.Fatalf("withdrawn: %s", r.Raw)
	}
}

func TestHandoffRejectsUnsafeInput(t *testing.T) {
	dir := t.TempDir()
	path := func(name string) string { return filepath.Join(dir, name) }
	entry := func(role string, n int) contract.HandoffEntry {
		id := fmt.Sprintf("%024x", n)
		return contract.HandoffEntry{Role: role, ProjectID: "prj_" + id, WorktreeID: "wt_" + id, TaskID: "tsk_" + id, Revision: 1, Status: "active", ExportedAt: "2026-01-02T03:04:05Z"}
	}
	encode := func(change func(*contract.Handoff)) string {
		h, err := contract.NewHandoff([]contract.HandoffEntry{entry("api", 1)})
		if err != nil {
			t.Fatal(err)
		}
		change(&h)
		data, _ := json.Marshal(h)
		return string(data)
	}
	good := encode(func(*contract.Handoff) {})
	write := func(name, content string, mode os.FileMode) string {
		t.Helper()
		if err := os.WriteFile(path(name), []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		return path(name)
	}
	assemble := func(files ...string) (result, string) {
		out := path("out.json")
		var stdout strings.Builder
		code := run(append([]string{"handoff", "assemble", out}, files...), strings.NewReader(""), &stdout, os.Stderr)
		r := result{Raw: stdout.String(), Code: code}
		_ = json.Unmarshal([]byte(r.Raw), &r)
		data, err := os.ReadFile(out)
		if (err == nil) != (code == 0) {
			t.Fatalf("exit %d, output error %v: %s", code, err, r.Raw)
		}
		os.Remove(out)
		return r, string(data)
	}
	if r, _ := assemble(write("good", good, 0o600)); r.Code != 0 {
		t.Fatal(r.Raw)
	}
	if err := os.Symlink(path("good"), path("link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(path("dir"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(path("fifo"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(write("hard", good, 0o600), path("hard-2")); err != nil {
		t.Fatal(err)
	}
	many := []contract.HandoffEntry{}
	for i := range contract.MaxHandoffEntries + 1 {
		many = append(many, entry(fmt.Sprintf("r%d", i), i+1))
	}
	first := func(change func(*contract.HandoffEntry)) string {
		return encode(func(h *contract.Handoff) { change(&h.Entries[0]) })
	}
	for name, file := range map[string]string{
		"link": path("link"), "directory": path("dir"), "fifo": path("fifo"), "missing": path("missing"),
		"readable":         write("readable", good, 0o644),
		"oversized":        write("oversized", good+strings.Repeat(" ", contract.MaxHandoffBytes), 0o600),
		"empty":            write("empty", "", 0o600),
		"trailing":         write("trailing", good+"{}", 0o600),
		"unknown field":    write("unknown", strings.Replace(good, `"role"`, `"path":"/home/x","role"`, 1), 0o600),
		"duplicate key":    write("duplicate", strings.Replace(good, `"role"`, `"role":"web","role"`, 1), 0o600),
		"version":          write("version", encode(func(h *contract.Handoff) { h.Format = "ichnora-handoff/2" }), 0o600),
		"verified":         write("verified", encode(func(h *contract.Handoff) { h.Verified = true }), 0o600),
		"verified null":    write("null", strings.Replace(good, `"verified":false`, `"verified":null`, 1), 0o600),
		"verified omitted": write("omitted", strings.Replace(good, `"verified":false,`, "", 1), 0o600),
		"field case":       write("case", strings.Replace(good, `"verified"`, `"VERIFIED"`, 1), 0o600),
		"empty roles":      write("empty-roles", strings.Replace(good, `]}`, `],"missing_roles":[]}`, 1), 0o600),
		"hard link":        path("hard"),
		"no entries":       write("none", encode(func(h *contract.Handoff) { h.Entries = nil }), 0o600),
		"too many":         write("many", encode(func(h *contract.Handoff) { h.Entries = many }), 0o600),
		"missing roles":    write("roles", encode(func(h *contract.Handoff) { h.MissingRoles = []string{"web"} }), 0o600),
		"role text":        write("role", first(func(e *contract.HandoffEntry) { e.Role = "Fix /srv/app" }), 0o600),
		"dependency":       write("dep", first(func(e *contract.HandoffEntry) { e.DependsOn = []string{"clm_x"} }), 0o600),
		"self":             write("self", first(func(e *contract.HandoffEntry) { e.DependsOn = []string{"api"} }), 0o600),
		"task ID":          write("task", first(func(e *contract.HandoffEntry) { e.TaskID = e.ProjectID }), 0o600),
		"revision":         write("revision", first(func(e *contract.HandoffEntry) { e.Revision = 0 }), 0o600),
		"status":           write("status", first(func(e *contract.HandoffEntry) { e.Status = "waiting for review" }), 0o600),
		"time":             write("time", first(func(e *contract.HandoffEntry) { e.ExportedAt = "yesterday" }), 0o600),
	} {
		if r, _ := assemble(file); r.errCode() != contract.CodeInvalid || strings.Contains(r.Raw, dir) {
			t.Errorf("%s: %s", name, r.Raw)
		}
	}
	other := entry("web", 2)
	same := entry("web", 1)
	role := entry("api", 3)
	for name, e := range map[string]contract.HandoffEntry{"task": same, "role": role} {
		file := write("collision-"+name, encode(func(h *contract.Handoff) { h.Entries[0] = e }), 0o600)
		if r, _ := assemble(path("good"), file); r.errCode() != contract.CodeConflict {
			t.Errorf("%s collision: %s", name, r.Raw)
		}
	}
	if r, _ := assemble(path("good"), path("good")); r.errCode() != contract.CodeConflict {
		t.Errorf("same file twice: %s", r.Raw)
	}
	// A lost worker stays visible instead of being invented.
	other.DependsOn = []string{"api", "db"}
	partial := write("partial", encode(func(h *contract.Handoff) {
		*h, _ = contract.NewHandoff([]contract.HandoffEntry{other})
	}), 0o600)
	if r, data := assemble(partial, path("good")); r.Code != 0 || !strings.Contains(data, `"missing_roles": [`) || !strings.Contains(data, `"db"`) || strings.Count(data, `"api"`) != 2 {
		t.Errorf("partial assembly: %s", data)
	}
	write("out.json", "keep", 0o600)
	var stdout strings.Builder
	if code := run([]string{"handoff", "assemble", path("out.json"), path("good")}, strings.NewReader(""), &stdout, os.Stderr); code != 5 {
		t.Fatal(stdout.String())
	}
	if data, _ := os.ReadFile(path("out.json")); string(data) != "keep" {
		t.Fatal("overwrote an existing file")
	}
}
