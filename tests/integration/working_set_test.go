package integration

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

func freshHome(t *testing.T) {
	t.Helper()
	home := t.TempDir()
	for _, key := range []string{"HOME", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_RUNTIME_DIR"} {
		t.Setenv(key, home)
	}
}

func packetEnv(t *testing.T) *testEnv {
	freshHome(t)
	e := newEnv(t, nil)
	t.Cleanup(func() {
		e.stop()
		for _, path := range []string{e.cfg.AgentSocket, e.cfg.AdminSocket} {
			if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("socket survived shutdown: %s (%v)", path, err)
			}
		}
	})
	e.enroll(e.alpha)
	return e
}

func exactRef(id, path string, start, end int) contract.Requirement {
	return contract.Requirement{ID: id, Fidelity: "exact", Path: path, Start: start, End: end}
}

func writeStep(t *testing.T, e *testEnv, cp contract.Checkpoint, args ...string) contract.Task {
	t.Helper()
	var ack contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, cp), append([]string{"task", "create", "--title", "Synthetic task", "--checkpoint-stdin"}, args...)...).into(t, &ack)
	return *ack.Task
}

func amendStep(t *testing.T, e *testEnv, task contract.Task, cp contract.Checkpoint) contract.Task {
	t.Helper()
	var ack contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, cp), "task", "checkpoint", task.ID, "--expected-revision", fmt.Sprint(task.Revision), "--checkpoint-stdin").into(t, &ack)
	return *ack.Task
}

func packetCLI(t *testing.T, e *testEnv, req contract.ContextRequest) (contract.ContextResult, string) {
	t.Helper()
	input, err := json.Marshal(req.PacketInputs)
	if err != nil {
		t.Fatal(err)
	}
	r := e.must(e.alpha, string(input), "context", "--mode", req.Mode, "--task", req.TaskID, "--max-bytes", strconv.Itoa(req.MaxBytes), "--inputs-stdin")
	var got contract.ContextResult
	r.into(t, &got)
	if req.MaxBytes != 0 && len(r.Raw) > req.MaxBytes || got.WorkingSet != nil && got.WorkingSet.Bytes != len(r.Raw) {
		t.Fatalf("incorrect envelope size: %d bytes: %s", len(r.Raw), r.Raw)
	}
	return got, r.Raw
}

func checkedMCP(t *testing.T, e *testEnv, scope contract.ScopeInfo) *mcp.ClientSession {
	t.Helper()
	freshHome(t)
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "handoff", Version: "1"}, nil).Connect(t.Context(), &mcp.CommandTransport{Command: freshCommand(t, e, "mcp")}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cs.Close() })
	var status core.StatusResult
	recallMCP(t, t.Context(), cs, "memory_status", contract.StatusRequest{}, &status)
	if status.Scope == nil || *status.Scope != scope || !slices.Contains(status.Features, "working_set_v1") {
		t.Fatal("unverified MCP scope or capability")
	}
	return cs
}

func freshCommand(t *testing.T, e *testEnv, args ...string) *exec.Cmd {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), self, args...)
	cmd.Dir = e.alpha
	cmd.Env = []string{"ICHNORA_TEST_MAIN=1", "ICHNORA_SOCKET=" + e.cfg.AgentSocket, "HOME=" + t.TempDir(), "LANG=C"}
	return cmd
}

func freshCLI(t *testing.T, e *testEnv, stdin string, args ...string) result {
	t.Helper()
	cmd := freshCommand(t, e, args...)
	cmd.Stdin = strings.NewReader(stdin)
	data, err := cmd.Output()
	var r result
	if err != nil || json.Unmarshal(data, &r) != nil || !r.OK {
		t.Fatalf("fresh CLI: %v %s", err, data)
	}
	r.Raw = strings.TrimSpace(string(data))
	return r
}

func TestSidekickHandoff(t *testing.T) {
	e := packetEnv(t)
	scope := checkoutScope(t, e, e.alpha)
	cp := contract.Checkpoint{NextAction: "Check the digest", WorkingSet: &contract.WorkingSet{Step: "inspect", Required: []contract.Requirement{exactRef("impl", "parser/cache.go", 4, 4)}}}
	var accepted contract.TaskResult
	freshCLI(t, e, checkpointJSON(t, cp), "task", "create", "--checkpoint-stdin", "--title", "First task").into(t, &accepted)
	first := accepted.Task
	e.stop()
	e.start()
	req := contract.ContextRequest{Mode: "working_set", TaskID: first.ID, MaxBytes: 8192}
	var packet contract.ContextResult
	cs := checkedMCP(t, e, scope)
	raw := recallMCP(t, t.Context(), cs, "memory_context", req, &packet)
	if packet.Scope != scope || packet.WorkingSet.Revision != first.Revision || packet.WorkingSet.Status != "ready" || !strings.Contains(packet.WorkingSet.Data[0].Text, "func Key") {
		t.Fatal(raw)
	}
	if _, cli := packetCLI(t, e, req); cli != raw {
		t.Fatal("CLI and MCP packets differ")
	}
	t.Log("CLI write -> fresh MCP read: ready")
	cp.WorkingSet.Step = "compare"
	cp.WorkingSet.Required[0].Start = 3
	cp.NextAction = "Compare cache rules"
	var second contract.TaskResult
	recallMCP(t, t.Context(), cs, "memory_task", contract.TaskRequest{Action: "create", Title: "Separate task", Checkpoint: &cp}, &second)
	freshHome(t)
	var status core.StatusResult
	freshCLI(t, e, "", "status").into(t, &status)
	if status.Scope == nil || *status.Scope != scope || !slices.Contains(status.Features, "working_set_v1") {
		t.Fatal("unverified CLI scope or capability")
	}
	req.TaskID = second.Task.ID
	reply := freshCLI(t, e, "", "context", "--mode", "working_set", "--task", req.TaskID, "--max-bytes", "8192")
	var out contract.ContextResult
	reply.into(t, &out)
	if out.WorkingSet.Step != "compare" || out.WorkingSet.Revision != second.Task.Revision || out.WorkingSet.Status != "ready" || !strings.Contains(out.WorkingSet.Data[0].Text, "Cache keys") {
		t.Fatal(reply.Raw)
	}
	t.Log("MCP write -> fresh CLI read: ready")
	cs = checkedMCP(t, e, scope)
	req.TaskID = first.ID
	if again := recallMCP(t, t.Context(), cs, "memory_context", req, &contract.ContextResult{}); again != raw {
		t.Fatal("lost explicit selection with two active tasks")
	}
	var tasks contract.TaskResult
	e.must(e.alpha, "", "task", "list").into(t, &tasks)
	if len(tasks.Tasks) != 2 {
		t.Fatal("missing explicit choices")
	}
	for _, bad := range []contract.ContextRequest{{Mode: "working_set"}, {Mode: "working_set", TaskID: "tsk_missing"}} {
		r := e.cli(e.alpha, "", "context", "--mode", bad.Mode, "--task", bad.TaskID)
		reply, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_context", Arguments: bad})
		if err != nil || r.OK || !reply.IsError || reply.Content[0].(*mcp.TextContent).Text != r.Raw {
			t.Fatalf("missing handle or parity: %s %v", r.Raw, err)
		}
	}
	writeFile(t, filepath.Join(e.alpha, "parser/cache.go"), "replacement\n")
	stale, _ := packetCLI(t, e, req)
	if stale.WorkingSet.Revision != first.Revision || stale.WorkingSet.Status != "stale" || len(stale.WorkingSet.Data) > 0 {
		t.Fatal("source edit missed")
	}
}

func TestSidekickEnvelope(t *testing.T) {
	e := packetEnv(t)
	file := "input.txt"
	body := strings.Repeat("ü<&>", 140) + "\r\njoint\nnext\nlast"
	writeFile(t, filepath.Join(e.alpha, file), body)
	w := &contract.WorkingSet{Step: "fix", Required: []contract.Requirement{exactRef("one", file, 1, 2), exactRef("two", file, 2, 3), exactRef("three", file, 2, 2), exactRef("four", file, 3, 4)}}
	cp := contract.Checkpoint{Objective: "Compare", NextAction: "Fix", Constraints: []string{"one", "two", "three"}, Blockers: []string{"review first"}, WorkingSet: w}
	task := writeStep(t, e, cp, "--request-id", "retry")
	req := contract.ContextRequest{Mode: "working_set", TaskID: task.ID, MaxBytes: 8192}
	out, raw := packetCLI(t, e, req)
	p := out.WorkingSet
	if p.Status != "ready" || len(p.Data) != 1 || p.Data[0].Text != body || len(p.Data[0].Spans) != 4 || len(p.Covered) != 4 || len(p.Constraints) != 3 || len(p.Blockers) != 1 || p.Diagnosis != nil {
		t.Fatal(raw)
	}
	req.MaxBytes = len(raw)
	if _, exact := packetCLI(t, e, req); exact != raw {
		t.Fatal("exact fit changed the packet")
	}
	req.MaxBytes--
	short, _ := packetCLI(t, e, req)
	if s := short.WorkingSet; s.Status != "insufficient_budget" || s.MinBytes != len(raw) || s.Gap != 1 || s.Recommendation != "split" || len(s.Covered) > 0 || len(s.Data) > 0 {
		t.Fatalf("unsafe trimming: %+v", s)
	}
	req.MaxBytes = 8192
	if rec := e.must(e.alpha, "", "read", task.ID); strings.Contains(rec.Raw, "joint") || !strings.Contains(rec.Raw, p.Data[0].Version) {
		t.Fatal("checkpoint must store measured references only")
	}
	writeFile(t, filepath.Join(e.alpha, file), "now changed\n")
	if retry := writeStep(t, e, cp, "--request-id", "retry"); retry.ID != task.ID {
		t.Fatal("lost original acknowledgement")
	}
	task = amendStep(t, e, task, contract.Checkpoint{Completed: []string{"milestone"}})
	changed, _ := packetCLI(t, e, req)
	if changed.WorkingSet.Status != "stale" || len(changed.WorkingSet.Stale) != 4 {
		t.Fatal("inherited digests were refreshed silently")
	}
	task = amendStep(t, e, task, contract.Checkpoint{NextAction: "Different step"})
	empty, _ := packetCLI(t, e, req)
	if empty.WorkingSet.Status != "incomplete" || empty.WorkingSet.Step != "" {
		t.Fatal("silently reused old working set")
	}
	cp.WorkingSet = &contract.WorkingSet{Step: "verify", Required: []contract.Requirement{exactRef("one", file, 1, 1)}}
	task = amendStep(t, e, task, cp)
	task = amendStep(t, e, task, contract.Checkpoint{WorkingSet: &contract.WorkingSet{Clear: true}})
	if cleared, _ := packetCLI(t, e, req); cleared.WorkingSet.Status == "ready" {
		t.Fatal("clear ignored")
	}
	task = amendStep(t, e, task, cp)
	e.must(e.alpha, "", "task", "transition", task.ID, "--expected-revision", fmt.Sprint(task.Revision), "--to", "completed", "--reason", "done")
	if closed, _ := packetCLI(t, e, req); closed.WorkingSet.Status == "ready" || closed.WorkingSet.NextAction != "" {
		t.Fatal("closed task restored")
	}
}

func TestSidekickPolicy(t *testing.T) {
	e := packetEnv(t)
	e.enroll(e.beta, "--worktree-of", "alpha")
	cp := contract.Checkpoint{WorkingSet: &contract.WorkingSet{Step: "fix", Required: []contract.Requirement{exactRef("a", "parser/cache.go", 1, 1)}}}
	task := writeStep(t, e, cp)
	if r := e.cli(e.beta, "", "context", "--task", task.ID, "--mode", "working_set"); r.errCode() != contract.CodeNotFound {
		t.Fatal(r.Raw)
	}
	if r := e.cli(e.beta, checkpointJSON(t, cp), "task", "checkpoint", task.ID, "--expected-revision", "1", "--checkpoint-stdin"); r.OK {
		t.Fatal("edited another worktree's step")
	}
	if err := os.Symlink(filepath.Join(e.beta, "README.md"), filepath.Join(e.alpha, "escape")); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []contract.Requirement{
		exactRef("a", "parser/cache.go", 2, 3), exactRef("b", "parser/cache.go", 1, 1), exactRef("b", "../beta/README.md", 1, 1),
		exactRef("b", "escape", 1, 1), exactRef("b", ".git/HEAD", 1, 1), exactRef("b", "parser/cache.go", 5, 6), exactRef("b", "parser/cache.go", 1, 0),
		{ID: "b", Fidelity: "claim", ClaimID: "clm_012345678901234567890123"},
	} {
		cp.WorkingSet.Optional = []contract.Requirement{ref}
		if r := e.cli(e.alpha, checkpointJSON(t, cp), "task", "create", "--title", "bad", "--checkpoint-stdin"); r.OK {
			t.Fatalf("accepted invalid reference %+v", ref)
		}
	}
	if err := os.Remove(filepath.Join(e.alpha, "parser/cache.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(e.beta, "README.md"), filepath.Join(e.alpha, "parser/cache.go")); err != nil {
		t.Fatal(err)
	}
	got, raw := packetCLI(t, e, contract.ContextRequest{Mode: "working_set", TaskID: task.ID})
	if got.WorkingSet.Status != "incomplete" || strings.Contains(raw, "beta project") {
		t.Fatal(raw)
	}
}

func TestSidekickPolicyDeniedExcerpt(t *testing.T) {
	freshHome(t)
	bin := filepath.Join(t.TempDir(), "deny")
	writeScript(t, bin, "#!/bin/sh\nprintf '{\"status\":\"denied\"}'\n")
	e := newEnv(t, func(c *config.Config) { c.Tools.AgentEvidence = bin })
	e.enroll(e.alpha)
	task := writeStep(t, e, contract.Checkpoint{WorkingSet: &contract.WorkingSet{Step: "inspect", Required: []contract.Requirement{exactRef("a", "parser/cache.go", 4, 4)}}})
	got, raw := packetCLI(t, e, contract.ContextRequest{Mode: "working_set", TaskID: task.ID})
	if got.WorkingSet.Status != "incomplete" || strings.Contains(raw, "func Key") {
		t.Fatal("bypassed excerpt denial")
	}
}

func TestSidekickClaimVisibility(t *testing.T) {
	e := packetEnv(t)
	target := checkoutScope(t, e, e.alpha)
	e.enroll(e.beta)
	shared := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Portable statement", ExpiresAt: "2099-01-01T00:00:00Z", Support: []contract.Ref{{Kind: "file", Path: "README.md"}}})[0]
	var grant core.Share
	e.must(e.root, "", "share", shared, "--to", target.ProjectID).into(t, &grant)
	cp := contract.Checkpoint{WorkingSet: &contract.WorkingSet{Step: "verify", Required: []contract.Requirement{{ID: "rule", Fidelity: "claim", ClaimID: shared}}}}
	task := writeStep(t, e, cp, "--request-id", "grant")
	req := contract.ContextRequest{Mode: "working_set", TaskID: task.ID}
	got, raw := packetCLI(t, e, req)
	if got.WorkingSet.Status != "ready" || strings.Contains(raw, "beta project") || !strings.Contains(raw, "Portable statement") {
		t.Fatal(raw)
	}
	e.must(e.root, "", "revoke", grant.ID)
	got, raw = packetCLI(t, e, req)
	if got.WorkingSet.Status == "ready" || strings.Contains(raw, shared) || strings.Contains(e.must(e.alpha, "", "read", task.ID).Raw, shared) {
		t.Fatal("revocation not projected")
	}
	if r := e.cli(e.alpha, checkpointJSON(t, cp), "task", "create", "--title", "Synthetic task", "--checkpoint-stdin", "--request-id", "grant"); r.OK {
		t.Fatal("replayed revoked receipt")
	}
}

func TestSidekickSelections(t *testing.T) {
	e := packetEnv(t)
	file := "parser/cache.go"
	cp := contract.Checkpoint{WorkingSet: &contract.WorkingSet{Step: "fix", Required: []contract.Requirement{exactRef("a", file, 1, 1)}, Optional: []contract.Requirement{exactRef("b", file, 3, 3), exactRef("c", file, 4, 4)}}}
	task := writeStep(t, e, cp)
	cs := checkedMCP(t, e, checkoutScope(t, e, e.alpha))
	req := contract.ContextRequest{Mode: "shortlist", TaskID: task.ID, MaxBytes: 8192}
	for _, bad := range []string{
		`{"proposal":{"ids":[],"snapshot":"x","command":"ignored"}}`,
		`{"proposal":{"ids":[],"ids":["a"],"snapshot":"x"}}`,
		`{"proposal":{"ids":["b"],"snapshot":"x","required":[]}}`,
	} {
		if r := e.cli(e.alpha, bad, "context", "--mode", "working_set", "--task", task.ID, "--inputs-stdin"); r.errCode() != contract.CodeInvalid {
			t.Fatal("accepted ambiguous proposal")
		}
	}
	list, raw := packetCLI(t, e, req)
	if via := recallMCP(t, t.Context(), cs, "memory_context", req, &contract.ContextResult{}); via != raw {
		t.Fatal("shortlist parity")
	}
	req.Mode = "working_set"
	_, base := packetCLI(t, e, req)
	for _, ids := range [][]string{{"a"}, {"b", "b"}, {"invented"}, {"bad id"}, {"c"}, {}} {
		req.Proposal = &contract.Proposal{Snapshot: list.Shortlist.Snapshot, IDs: ids}
		got, raw := packetCLI(t, e, req)
		if via := recallMCP(t, t.Context(), cs, "memory_context", req, &contract.ContextResult{}); via != raw {
			t.Fatal("proposal parity")
		}
		if len(ids) == 0 || ids[0] == "c" {
			if got.Selection != "applied" || len(got.WorkingSet.Data) != 1+len(ids) || !slices.Equal(got.WorkingSet.Covered, []string{"a"}) {
				t.Fatal(raw)
			}
		} else if got.Selection != "invalid" || strings.Replace(raw, `"selection":"invalid"`, `"selection":"default"`, 1) != base {
			t.Fatal("invalid selection displaced content")
		}
	}
	cp.WorkingSet.Step = "verify"
	task = amendStep(t, e, task, cp)
	changed, _ := packetCLI(t, e, req)
	if changed.Selection != "changed" || changed.WorkingSet.Revision != task.Revision || changed.WorkingSet.Step != "verify" || len(changed.WorkingSet.Data) != 3 {
		t.Fatal("late proposal applied to new checkpoint")
	}
	req.Mode, req.Proposal = "shortlist", nil
	list, _ = packetCLI(t, e, req)
	writeFile(t, filepath.Join(e.alpha, file), "edited")
	req.Mode, req.Proposal = "working_set", &contract.Proposal{Snapshot: list.Shortlist.Snapshot, IDs: []string{"b"}}
	got, _ := packetCLI(t, e, req)
	if got.Selection != "changed" || got.WorkingSet.Status != "stale" || len(got.WorkingSet.Data) != 0 {
		t.Fatal("replayed stale packet")
	}
}

func TestSidekickSelectionsChangedOptional(t *testing.T) {
	e := packetEnv(t)
	writeFile(t, filepath.Join(e.alpha, "notes.txt"), "before\n")
	task := writeStep(t, e, contract.Checkpoint{WorkingSet: &contract.WorkingSet{Step: "inspect", Required: []contract.Requirement{exactRef("impl", "parser/cache.go", 4, 4)}, Optional: []contract.Requirement{exactRef("notes", "notes.txt", 1, 1)}}})
	req := contract.ContextRequest{Mode: "shortlist", TaskID: task.ID}
	list, _ := packetCLI(t, e, req)
	writeFile(t, filepath.Join(e.alpha, "notes.txt"), "replacement\n")
	req.Mode = "working_set"
	_, base := packetCLI(t, e, req)
	req.Proposal = &contract.Proposal{Snapshot: list.Shortlist.Snapshot, IDs: []string{"notes"}}
	got, raw := packetCLI(t, e, req)
	if got.Selection != "changed" || got.WorkingSet.Status != "ready" || !slices.Equal(got.WorkingSet.Omitted, []string{"notes"}) || strings.Replace(raw, `"selection":"changed"`, `"selection":"default"`, 1) != base {
		t.Fatal(raw)
	}
}

func TestSidekickClaimConflict(t *testing.T) {
	e := packetEnv(t)
	file := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	a := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Use cache", Depends: []contract.Ref{file}})[0]
	task := writeStep(t, e, contract.Checkpoint{Decisions: []string{a}, WorkingSet: &contract.WorkingSet{Step: "check", Required: []contract.Requirement{exactRef("a", file.Path, 1, 1)}, Optional: []contract.Requirement{{ID: "rule", Fidelity: "claim", ClaimID: a}}}})
	req := contract.ContextRequest{Mode: "shortlist", TaskID: task.ID}
	list, _ := packetCLI(t, e, req)
	b := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Skip cache", Contradicts: []string{a}, Depends: []contract.Ref{file}})[0]
	req.Mode, req.Proposal = "working_set", &contract.Proposal{Snapshot: list.Shortlist.Snapshot, IDs: []string{}}
	got, raw := packetCLI(t, e, req)
	if got.WorkingSet.Status != "conflict" || len(got.WorkingSet.Conflicts) != 1 || !strings.Contains(raw, b) || got.Selection != "changed" {
		t.Fatal(raw)
	}
}
