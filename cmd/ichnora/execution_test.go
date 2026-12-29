//go:build linux

package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"golang.org/x/sys/unix"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"
)

func jobs(t *testing.T, e *testEnv, args ...string) contract.JobsResult {
	t.Helper()
	var j contract.JobsResult
	e.must(e.alpha, "", append([]string{"jobs"}, args...)...).into(t, &j)
	return j
}

func TestExecutionHandoff(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta, "--worktree-of", "alpha")
	var task contract.TaskResult
	e.must(e.alpha, `{"constraints":["Keep the socket"],"blockers":["Review"],"next_action":"Ship"}`, "task", "create", "--title", "Parser", "--checkpoint-stdin").into(t, &task)
	id := task.Task.ID
	e.must(e.alpha, "", "watch", "src", "parser", "--tree")
	start := jobs(t, e).Cursor
	var out, stderr bytes.Buffer
	code := run([]string{"run", "test", "--task", id, "--", "sh", "-c", "cat; echo private-sentinel >&2; exit 17"}, strings.NewReader("in"), &out, &stderr)
	if code != 17 || out.String() != "in" || stderr.String() != "private-sentinel\n" {
		t.Fatal(code, out.String(), stderr.String())
	}
	j := jobs(t, e, "--cursor", start).Jobs[0]
	if *j.Exit != 17 || j.State != "failed" || j.TaskID != id || j.Duration == nil || j.Applicability != "current" {
		t.Fatal(j)
	}
	if e.cli(e.alpha, "", "run", "test", "--task", id, "--", "true").Code != 0 {
		t.Fatal("launch")
	}
	latest := jobs(t, e).Jobs[1]
	if latest.State != "passed" || latest.ID == j.ID {
		t.Fatal(latest)
	}
	if got := jobs(t, e, "--id", latest.ID).Jobs[0]; len(got.Inputs) != 1 || !strings.HasPrefix(got.Inputs[0].Fingerprint, "tree/v1:") {
		t.Fatal(got)
	}
	writeFile(t, e.alpha+"/parser/new.go", "package parser")
	for _, args := range [][]string{{"resume", id}, {"context", "--task", id, "--max-bytes", "1024"}} {
		raw := e.must(e.alpha, "", args...).Raw
		if !strings.Contains(raw, "Keep the socket") || !strings.Contains(raw, latest.ID) || !strings.Contains(raw, "stale") || strings.Contains(raw, j.ID) || len(raw) > 1024 && args[0] == "context" {
			t.Fatal(raw)
		}
	}
	if err := os.Remove(e.alpha + "/parser/new.go"); err != nil {
		t.Fatal(err)
	}
	e.stop()
	data, err := os.ReadFile(filepath.Join(e.state, dbName))
	if err != nil || bytes.Contains(data, []byte("private-sentinel")) {
		t.Fatal("argv or output stored", err)
	}
	e.start()
	if got := jobs(t, e, "--id", latest.ID).Jobs[0]; got.InvalidatedBy != "src" || got.Applicability != "stale" {
		t.Fatal(got)
	}
	e.must(e.alpha, `{"completed":["ok"]}`, "task", "checkpoint", id, "--expected-revision", "1", "--checkpoint-stdin")
	if e.cli(e.alpha, "{}", "task", "checkpoint", id, "--expected-revision", "1", "--checkpoint-stdin").Code != 5 {
		t.Fatal("lost revision check")
	}
	if e.cli(e.beta, "", "jobs", "--id", j.ID).Code != 4 || e.cli(e.beta, "", "jobs", "--cursor", start).Code != 5 || e.cli(e.beta, "", "run", "bad", "--task", id, "--", "true").Code != 4 {
		t.Fatal("worktree leak")
	}
	e.must(e.alpha, "", "unwatch", "src")
	if e.cli(e.alpha, "", "jobs", "--cursor", start).Code != 5 {
		t.Fatal("expired cursor")
	}
}

func TestExecutionContextExplanation(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta, "--worktree-of", "alpha")
	decision := e.captureIDs(e.alpha, contract.ClaimInput{
		Kind: "decision", Title: "Parser decision", Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}},
	})[0]
	cp := contract.Checkpoint{Objective: "Private objective", Decisions: []string{decision},
		Constraints: []string{strings.Repeat("a", 120), strings.Repeat("b", 120), "Third"}}
	var task contract.TaskResult
	e.must(e.alpha, checkpointJSON(t, cp), "task", "create", "--title", "Parser", "--checkpoint-stdin").into(t, &task)
	id := task.Task.ID
	e.must(e.alpha, "", "watch", "src", "parser", "--tree")
	for i := range 4 {
		if r := e.cli(e.alpha, "", "run", fmt.Sprintf("job%d", i), "--task", id, "--", "true"); r.Code != 0 {
			t.Fatal(r)
		}
	}
	cs := contextMCP(t, e, e.alpha)
	for _, budget := range []int{1024, 4096} {
		args := []string{"context", "--task", id, "--max-bytes", fmt.Sprint(budget)}
		preview := e.must(e.alpha, "", args...).Raw
		details := e.must(e.alpha, "", append(args, "--explain")...).Raw
		var got contract.ContextResult
		req := contract.ContextRequest{TaskID: id, MaxBytes: budget, Explain: true}
		if text := recallMCP(t, t.Context(), cs, "memory_context", req, &got); text != details || len(text) > budget {
			t.Fatal(text, details)
		}
		info := got.Explanation
		if info == nil || got.Context != nil || info.TaskID != id || info.PreviewBytes != len(preview) ||
			!info.TaskTruncated || info.Constraints != 2 || len(info.Choices) != 5 || strings.Contains(details, "Private objective") {
			t.Fatal(preview, details)
		}
		for i, choice := range info.Choices {
			if (choice.Reason == "included") != strings.Contains(preview, choice.Ref) {
				t.Fatal("explanation differs from preview", choice, preview)
			}
			if i == 3 && choice.Reason != "preview_limit" || i == 4 && (choice.Ref != decision || choice.Priority != "working") {
				t.Fatal(details)
			}
		}
		if (budget == 1024) != strings.Contains(details, "byte_budget") {
			t.Fatal("wrong budget explanation", details)
		}
	}
	if r := e.cli(e.beta, "", "context", "--task", id, "--explain"); r.errCode() != contract.CodeNotFound || strings.Contains(r.Raw, decision) {
		t.Fatal("foreign preview exposed", r.Raw)
	}
}

func TestExecutionConcurrentWait(t *testing.T) {
	e := newEnv(t, nil)
	path := e.alpha + "/file"
	writeFile(t, path, "a")
	e.must(e.alpha, "", "watch", "src", "file")
	cl := server.Client{Socket: e.cfg.AgentSocket}
	track := func(req contract.TrackRequest) contract.TrackReceipt {
		t.Helper()
		data, err := cl.Call(t.Context(), "track", req)
		var env struct{ Result contract.TrackReceipt }
		if err != nil || json.Unmarshal(data, &env) != nil {
			t.Fatal(string(data), err)
		}
		return env.Result
	}
	start := func(name string) contract.TrackReceipt {
		return track(contract.TrackRequest{Action: "start", Name: name})
	}
	zero := 0
	finish := func(r contract.TrackReceipt) contract.TrackRequest {
		return contract.TrackRequest{Action: "finish", ID: r.ID, Token: r.Token, Exit: &zero}
	}
	track(finish(start("test")))
	cursor := jobs(t, e).Cursor
	if !strings.Contains(e.must(e.alpha, "", "wait", "test", "--next", "--cursor", cursor, "--timeout", "0").Raw, "timed_out") {
		t.Fatal("matched previous run")
	}
	a := start("test")
	b := start("test")
	track(finish(b))
	writeFile(t, path, "b")
	if !strings.Contains(e.must(e.alpha, "", "wait", "--id", a.ID, "--timeout", "0").Raw, "timed_out") {
		t.Fatal("matched different run")
	}
	writeFile(t, path, "a")
	done := make(chan *contract.Error, 1)
	go func() {
		time.Sleep(50 * time.Millisecond)
		_, err := cl.Call(t.Context(), "track", finish(a))
		done <- err
	}()
	var got contract.JobsResult
	e.must(e.alpha, "", "wait", "test", "--next", "--cursor", cursor, "--timeout", "3").into(t, &got)
	if err := <-done; err != nil || got.TimedOut || got.Jobs[0].ID != a.ID || got.Jobs[0].State != "passed" || got.Jobs[0].Applicability != "stale" {
		t.Fatal(got, err)
	}
	track(finish(a))
	bad := finish(a)
	bad.Interrupted = true
	if _, err := cl.Call(t.Context(), "track", bad); err == nil || err.Code != contract.CodeConflict {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 6 {
		wg.Go(func() {
			if _, err := cl.Call(t.Context(), "track", contract.TrackRequest{Action: "start", Name: "batch"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if len(jobs(t, e, "batch").Jobs) != 6 {
		t.Fatal("lost concurrent writes")
	}
	small := e.must(e.alpha, "", "jobs", "--max-bytes", "1024")
	if len(small.Raw) > 1024 || !strings.Contains(small.Raw, "omitted_budget") || strings.Contains(small.Raw, "cursor") {
		t.Fatal(small.Raw)
	}
	e.stop()
	e.execStoredFixture("UPDATE execution_state SET body=json_set(body,'$.Runs[3].Lease',1)")
	e.start()
	if jobs(t, e, "batch").Jobs[0].State != "interrupted" {
		t.Fatal("abandoned run")
	}
}

func TestExecutionPolicyAndMCP(t *testing.T) {
	e := newEnv(t, nil)
	e.must(e.alpha, "", "watch", "input", "log")
	if e.cli(e.alpha, "", "run", "bad", "--", "true").Code != 2 {
		t.Fatal("missing input")
	}
	writeFile(t, e.alpha+"/log", "secret")
	e.must(e.alpha, "", "watch", "progress", "log", "--progress")
	if e.cli(e.alpha, "", "run", "bad", "--on", "progress", "--", "true").Code != 2 {
		t.Fatal("progress as evidence")
	}
	if e.cli(e.alpha, "", "run", "good", "--", "true").Code != 0 {
		t.Fatal("run")
	}
	if err := os.Truncate(e.alpha+"/log", 17<<20); err != nil {
		t.Fatal(err)
	}
	if jobs(t, e).Jobs[0].Reason != "too_large" {
		t.Fatal("oversize")
	}
	cl := server.Client{Socket: e.cfg.AgentSocket, Role: "reader"}
	if _, err := cl.Call(t.Context(), "track", contract.TrackRequest{Action: "start", Name: "bad"}); err == nil || err.Code != contract.CodeForbidden {
		t.Fatal(err)
	}
	cs, closeSession := connectMCP(t, t.Context(), mcpbridge.Server("test", cl), &mcp.Implementation{Name: "fixture"})
	defer closeSession()
	var res contract.JobsResult
	recallMCP(t, t.Context(), cs, "memory_jobs", contract.JobsRequest{}, &res)
	if len(res.Jobs) != 1 || res.Jobs[0].Reason != "too_large" {
		t.Fatal(res)
	}
	for _, name := range []string{"memory_run", "memory_track", "memory_jobs"} {
		r, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: name, Arguments: map[string]any{"action": "start", "name": "bad"}})
		if err == nil && !r.IsError {
			t.Fatal("MCP accepted mutation", name)
		}
	}
}

func TestExecutionStructured(t *testing.T) {
	e := newEnv(t, nil)
	script := filepath.Join(e.root, "project-check")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, script, "#!"+sh+"\necho '"+`{"version":1,"mode":"summary","status":"failed","checks":[{"name":"unit","status":"failed","duration_seconds":0.2,"returncode":1,"diagnostics":"secret"}]}`+"'\nexit 1\n")
	if err := os.Chmod(script, 0755); err != nil {
		t.Fatal(err)
	}
	if got := e.cli(e.alpha, "", "run", "verify", "--", script, "fast", "--summary"); got.Code != 1 || !strings.Contains(got.Raw, "secret") {
		t.Fatal(got)
	}
	j := jobs(t, e).Jobs[0]
	raw := e.must(e.alpha, "", "jobs", "--id", j.ID).Raw
	if !strings.Contains(raw, "duration_seconds") || strings.Contains(raw, "secret") || j.Applicability != "unknown" {
		t.Fatal(raw)
	}
}

func TestExecutionManifest(t *testing.T) {
	e := newEnv(t, nil)
	bin := filepath.Join(e.root, "project-check")
	exe, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, bin, "#!"+exe+"\nexit 0\n")
	if err = os.Chmod(bin, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(e.alpha, ".project-checks.json")
	writeFile(t, path, `{"version":3,"checks":[{"profiles":["fast"],"input_paths":["parser/"]},{"profiles":["full"]}]}`)
	for _, profile := range []string{"fast", "full"} {
		if r := e.cli(e.alpha, "", "run", profile, "--", bin, profile); r.Code != 0 {
			t.Fatal(r)
		}
	}
	if got := jobs(t, e, "fast").Jobs[0]; got.Applicability != "current" || got.Coverage != "declared_only" {
		t.Fatal(got)
	}
	if got := jobs(t, e, "full").Jobs[0]; got.Applicability != "unknown" || got.Reason != "manifest_incomplete" {
		t.Fatal(got)
	}
	writeFile(t, e.alpha+"/parser/file", "change")
	if got := jobs(t, e, "fast").Jobs[0]; got.InvalidatedBy != "parser" {
		t.Fatal(got)
	}
	writeFile(t, path, `{"version":3,"checks":[{"profiles":["fast"],"input_paths":["../outside"]}]}`)
	if r := e.cli(e.alpha, "", "run", "unsafe", "--", bin, "fast"); r.Code != 0 {
		t.Fatal(r)
	}
	j := jobs(t, e, "unsafe").Jobs[0]
	if j.Applicability != "unknown" || j.Reason != "input_denied" || strings.Contains(e.must(e.alpha, "", "jobs", "--id", j.ID).Raw, "outside") {
		t.Fatal(j)
	}
	writeFile(t, path, `{"version":3,"checks":[{"profiles":["fast"],"input_paths":["missing"],"input_paths":["parser/"]}]}`)
	if r := e.cli(e.alpha, "", "run", "ambiguous", "--", bin, "fast"); r.Code != 0 {
		t.Fatal(r)
	}
	if got := jobs(t, e, "ambiguous").Jobs[0]; got.Applicability != "unknown" || got.Reason != "manifest_invalid" {
		t.Fatal(got)
	}
	verify := func(name string, paths []string) contract.Job {
		t.Helper()
		raw, err := json.Marshal(paths)
		if err != nil {
			t.Fatal(err)
		}
		writeFile(t, path, `{"version":3,"checks":[{"profiles":["fast"],"input_paths":`+string(raw)+`}]}`)
		if r := e.cli(e.alpha, "", "run", name, "--", bin, "fast"); r.Code != 0 {
			t.Fatal(r)
		}
		return jobs(t, e, name).Jobs[0]
	}
	if got := verify("missing", []string{"absent"}); got.Applicability != "unknown" || got.Reason != "input_missing" {
		t.Fatal(got)
	}
	writeFile(t, e.alpha+"/large", "")
	if err := os.Truncate(e.alpha+"/large", 17<<20); err != nil {
		t.Fatal(err)
	}
	if got := verify("large", []string{"large"}); got.Applicability != "unknown" || got.Reason != "input_too_large" {
		t.Fatal(got)
	}
	var paths []string
	for i := range contract.MaxWatches {
		name := fmt.Sprintf("part%d", i)
		writeFile(t, filepath.Join(e.alpha, name), "fixture")
		paths = append(paths, name)
	}
	if got := verify("overflow", paths); got.Applicability != "unknown" || got.Reason != "input_limit" {
		t.Fatal(got)
	}
	// Changing the manifest invalidates the old group and frees its scan
	// budget before collecting the new group, including on the first run.
	if got := verify("switch", []string{"parser/"}); got.Applicability != "current" {
		t.Fatal(got)
	}
	if got := jobs(t, e, "overflow").Jobs[0]; got.InvalidatedBy != ".project-checks.json" {
		t.Fatal(got)
	}

}

func TestCheckflowConfigPriority(t *testing.T) {
	e := newEnv(t, nil)
	bin := filepath.Join(e.root, "checkflow")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, bin, "#!"+sh+"\nexit 0\n")
	if err := os.Chmod(bin, 0755); err != nil {
		t.Fatal(err)
	}
	const manifest = `{"version":3,"checks":[{"profiles":["fast"],"input_paths":["parser/"]}]}`
	previous, priorPath := "", ""
	for _, tc := range []struct{ name, path string }{
		{"legacy", ".project-checks.json"},
		{"standalone", ".checkflow/config.json"},
		{"hooks", ".husky/checks/config.json"},
	} {
		writeFile(t, filepath.Join(e.alpha, tc.path), manifest)
		if previous != "" {
			if got := jobs(t, e, previous).Jobs[0]; got.InvalidatedBy != priorPath {
				t.Fatal(got)
			}
		}
		if r := e.cli(e.alpha, "", "run", tc.name, "--", bin, "fast"); r.Code != 0 {
			t.Fatal(r)
		}
		if got := jobs(t, e, tc.name).Jobs[0]; got.Applicability != "current" {
			t.Fatal(got)
		}
		previous, priorPath = tc.name, tc.path
	}
	writeFile(t, filepath.Join(e.alpha, ".husky/checks/config.json"), "invalid")
	if r := e.cli(e.alpha, "", "run", "broken", "--", bin, "fast"); r.Code != 0 {
		t.Fatal(r)
	}
	if got := jobs(t, e, "broken").Jobs[0]; got.Reason != "manifest_invalid" {
		t.Fatal(got)
	}
}

func TestExecutionRetention(t *testing.T) {
	e := newEnv(t, nil)
	e.must(e.alpha, "", "status")
	cl := server.Client{Socket: e.cfg.AgentSocket}
	for range contract.MaxJobs {
		if r := e.cli(e.alpha, "", "run", "check", "--", "true"); r.Code != 0 {
			t.Fatal(r)
		}
	}
	cursor := jobs(t, e, "--max-bytes", "65536").Cursor
	if cursor == "" {
		t.Fatal("missing cursor")
	}
	if r := e.cli(e.alpha, "", "run", "check", "--", "true"); r.Code != 0 {
		t.Fatal(r)
	}
	if e.cli(e.alpha, "", "jobs", "--cursor", cursor).Code != 5 {
		t.Fatal("eviction must invalidate delta")
	}
	if r := e.must(e.alpha, "", "wait", "check", "--next", "--cursor", cursor, "--timeout", "0"); !strings.Contains(r.Raw, "passed") {
		t.Fatal(r.Raw)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
	defer cancel()
	if _, err := cl.Call(ctx, "jobs", contract.JobsRequest{Wait: true, Next: true, Name: "absent", Timeout: 10}); err == nil || ctx.Err() == nil {
		t.Fatal("wait cancellation")
	}
	if r := e.cli(e.alpha, "", "run", "signal", "--", "sh", "-c", "kill -TERM $$"); r.Code != 143 {
		t.Fatal(r)
	}
	if jobs(t, e, "signal").Jobs[0].State != "interrupted" {
		t.Fatal("signaled command")
	}
}

func TestExecutionProgressAndErasure(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	e.enroll(e.beta)
	writeFile(t, e.alpha+"/out", "log")
	e.must(e.alpha, "", "watch", "output", "out", "--progress")
	cursor := jobs(t, e).Cursor
	writeFile(t, e.alpha+"/out", "longer")
	var delta contract.JobsResult
	e.must(e.alpha, "", "wait", "--cursor", cursor, "--timeout", "0").into(t, &delta)
	if delta.TimedOut || len(delta.Watches) != 1 || delta.Watches[0].Bytes != 6 || delta.Cursor == cursor {
		t.Fatal(delta)
	}
	if e.cli(e.beta, "", "jobs", "--cursor", cursor).Code != 5 {
		t.Fatal("cross-project delta")
	}
	if r := e.cli(e.alpha, "", "run", "done", "--", "true"); r.Code != 0 {
		t.Fatal(r)
	}
	if jobs(t, e).Jobs[0].Applicability != "unknown" {
		t.Fatal("progress cannot verify")
	}
	var preview core.RetentionResult
	read := func() {
		e.must(e.root, "", "retention", "preview", "--selector", "project", "--target", alpha).into(t, &preview)
	}
	read()
	if preview.Counts["watches"] != 1 || preview.Counts["executions"] != 1 {
		t.Fatal(preview)
	}
	e.must(e.alpha, "", "unwatch", "output")
	args := []string{"retention", "apply", "--selector", "project", "--target", alpha, "--confirm"}
	if e.cli(e.root, "", append(args, preview.Confirm)...).Code != 5 {
		t.Fatal("stale confirmation")
	}
	read()
	e.must(e.root, "", append(args, preview.Confirm)...)
	if len(jobs(t, e).Jobs) != 0 {
		t.Fatal("execution survived erasure")
	}
}

func TestExecutionFocusedHandoff(t *testing.T) {
	e := newEnv(t, nil)
	task := func(name string) string {
		t.Helper()
		var result contract.TaskResult
		e.must(e.alpha, "", "task", "create", "--title", name).into(t, &result)
		return result.Task.ID
	}
	one, two := task("One"), task("Two")
	for _, name := range []string{"active", "superseded", "other"} {
		writeFile(t, filepath.Join(e.alpha, name), "before")
		e.must(e.alpha, "", "watch", name, name)
	}
	e.must(e.alpha, "", "watch", "alias", "active")
	run := func(task, name, input string) {
		t.Helper()
		if r := e.cli(e.alpha, "", "run", name, "--task", task, "--on", input, "--", "true"); r.Code != 0 {
			t.Fatal(r)
		}
	}
	run(one, "test", "superseded")
	run(one, "test", "active")
	run(two, "build", "other")
	run(two, "shared", "alias")
	for _, name := range []string{"active", "superseded", "other"} {
		writeFile(t, filepath.Join(e.alpha, name), "after")
	}
	raw := e.must(e.alpha, "", "resume", one).Raw
	if !strings.Contains(raw, "active: changed") || strings.Contains(raw, "superseded") || strings.Contains(raw, "alias") {
		t.Fatal(raw)
	}
	// The handoff observed only active. Its aliases must retain the change
	// across a revert, but no unrelated input should have been sampled.
	for _, name := range []string{"active", "superseded", "other"} {
		writeFile(t, filepath.Join(e.alpha, name), "before")
	}
	fresh := 0
	invalid := map[string]string{}
	for _, j := range jobs(t, e).Jobs {
		switch j.Applicability {
		case "current":
			fresh++
		case "stale":
			invalid[j.Name] = j.InvalidatedBy
		default:
			t.Fatal(j)
		}
	}
	if fresh != 2 || len(invalid) != 2 || invalid["test"] != "active" || invalid["shared"] != "alias" {
		t.Fatal(fresh, invalid)
	}
}

// requirePeerHandles detects kernel support in the test process. Older kernels
// use lease recovery, covered by the expiry fixture.
func requirePeerHandles(t *testing.T) {
	t.Helper()
	pair, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(pair[0])
	defer unix.Close(pair[1])
	fd, err := unix.GetsockoptInt(pair[0], unix.SOL_SOCKET, unix.SO_PEERPIDFD)
	if errors.Is(err, unix.ENOPROTOOPT) || errors.Is(err, unix.EPERM) {
		t.Skip("kernel does not expose peer process handles")
	}
	if err != nil {
		t.Fatal(err)
	}
	unix.Close(fd)
}

func TestExecutionWrapperLifetime(t *testing.T) {
	for _, loss := range []bool{false, true} {
		name := "restart"
		if loss {
			name = "killed"
		}
		t.Run(name, func(t *testing.T) {
			if loss {
				requirePeerHandles(t)
			}
			e := newEnv(t, nil)
			e.must(e.alpha, "", "status")
			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			// Keep the child's input open independently of the wrapper.
			input, send, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			defer input.Close()
			defer send.Close()
			cmd := exec.Command(self, "run", "worker", "--", "sh", "-c", "echo ready; read line")
			cmd.Dir = e.alpha
			cmd.Env = append(os.Environ(), "ICHNORA_TEST_MAIN=1")
			cmd.Stdin = input
			ready, err := cmd.StdoutPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := cmd.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if cmd.ProcessState == nil {
					cmd.Process.Kill()
					cmd.Wait()
				}
			}()
			if err := ready.(*os.File).SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
				t.Fatal(err)
			}
			if line, err := bufio.NewReader(ready).ReadString('\n'); err != nil || line != "ready\n" {
				t.Fatalf("child did not start: %q, %v", line, err)
			}
			j := jobs(t, e, "--running").Jobs[0]
			if loss {
				if err := cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				if err := cmd.Wait(); err == nil {
					t.Fatal("expected SIGKILL")
				}
				got := jobs(t, e, "--id", j.ID).Jobs[0]
				if got.State != "interrupted" || got.Recovery != "wrapper_exited" || got.Exit != nil || got.Duration != nil {
					t.Fatal(got)
				}
				return
			}
			e.stop()
			e.start()
			if got := jobs(t, e, "--id", j.ID).Jobs[0]; got.State != "running" {
				t.Fatal(got)
			}
			if _, err := send.WriteString("continue\n"); err != nil {
				t.Fatal(err)
			}
			if err := cmd.Wait(); err != nil {
				t.Fatal(err)
			}
			if got := jobs(t, e, "--id", j.ID).Jobs[0]; got.State != "passed" {
				t.Fatal(got)
			}
		})
	}
}

func TestExecutionReportEvidence(t *testing.T) {
	e := newEnv(t, nil)
	script := filepath.Join(e.root, "checkflow")
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, script, "#!"+sh+"\ncat report\n")
	if err := os.Chmod(script, 0755); err != nil {
		t.Fatal(err)
	}
	manifest := filepath.Join(e.alpha, ".husky/checks/config.json")
	writeFile(t, manifest, `{"version":3,"checks":[{"profiles":["fast"],"input_paths":["parser/"]}]}`)
	e.must(e.alpha, "", "watch", "config", ".husky/checks/config.json")
	for _, tc := range []struct{ name, report, state, reason string }{
		{"pass", `{"version":1,"profile":"fast","status":"passed","checks":[{"name":"unit","status":"passed","returncode":0,"diagnostics":"sensitive"}]}`, "current", "inputs_match"},
		{"conflict", `{"version":1,"profile":"fast","status":"failed","checks":[{"name":"unit","status":"failed","returncode":1}]}`, "unknown", "report_conflict"},
		{"empty", `{"version":1,"profile":"fast","status":"passed","checks":[]}`, "unknown", "report_conflict"},
		{"nonzero", `{"version":1,"profile":"fast","status":"passed","checks":[{"name":"unit","status":"passed","returncode":1}]}`, "unknown", "report_conflict"},
		{"mixed", `{"version":1,"profile":"fast","status":"passed","checks":[{"name":"unit","status":"failed"}]}`, "unknown", "report_conflict"},
		{"ambiguous", `{"version":1,"profile":"fast","status":"passed","checks":[{"name":"unit","status":"failed","status":"passed"}]}`, "unknown", "report_unavailable"},
		{"partial", `{"version":1`, "unknown", "report_unavailable"},
		{"foreign", `{"version":1,"profile":"full","status":"passed","checks":[]}`, "unknown", "report_unavailable"},
	} {
		writeFile(t, filepath.Join(e.alpha, "report"), tc.report)
		var stdout, stderr bytes.Buffer
		code := run([]string{"run", tc.name, "--", script, "--json", "fast"}, strings.NewReader(""), &stdout, &stderr)
		if code != 0 || stdout.String() != tc.report || stderr.Len() != 0 {
			t.Fatal(code, stdout.String(), stderr.String())
		}
		j := jobs(t, e, tc.name).Jobs[0]
		if j.State != "passed" || j.Applicability != tc.state || j.Reason != tc.reason || j.Profile != "fast" {
			t.Fatal(j)
		}
		detail := jobs(t, e, "--id", j.ID).Jobs[0]
		if len(detail.Inputs) != 2 || detail.Inputs[0].Name != "config" || !detail.Inputs[1].Automatic || detail.Report == nil {
			t.Fatal(detail)
		}
	}
	var report reportBuffer
	payload := bytes.Repeat([]byte("x"), 2*reportLimit)
	if n, err := report.Write(payload); err != nil || n != len(payload) || report.buf.Len() != reportLimit+1 || report.report("fast").Status != "unavailable" {
		t.Fatal("report limit", n, err)
	}
	for _, args := range [][]string{{"checkflow", "--plan", "fast", "--json"}, {"checkflow", "watch", "--json"}, {"other", "fast", "--json"}} {
		if profile, structured := projectCheck(args); profile != "" || structured {
			t.Fatal("unexpected Checkflow recognition", args)
		}
	}
}

func TestExecutionRestoreEpoch(t *testing.T) {
	e := newEnv(t, nil)
	e.must(e.alpha, "", "watch", "source", "parser", "--tree")
	cl := server.Client{Socket: e.cfg.AgentSocket}
	data, problem := cl.Call(t.Context(), "track", contract.TrackRequest{Action: "start", Name: "verify"})
	var start struct{ Result contract.TrackReceipt }
	if problem != nil || json.Unmarshal(data, &start) != nil {
		t.Fatal(problem, string(data))
	}
	cursor := jobs(t, e).Cursor
	backup := filepath.Join(e.root, "snapshot.db")
	e.must(e.root, "", "backup", backup)
	e.stop()
	var stderr bytes.Buffer
	if code := restore(e.cfgPath, backup, &bytes.Buffer{}, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	e.start()
	if r := e.cli(e.alpha, "", "jobs", "--cursor", cursor); r.errCode() != contract.CodeCursorExpired {
		t.Fatal(r)
	}
	if j := jobs(t, e, "--id", start.Result.ID).Jobs[0]; j.State != "interrupted" || j.Recovery != "restored" {
		t.Fatal(j)
	}
	zero := 0
	if _, err := cl.Call(t.Context(), "track", contract.TrackRequest{Action: "finish", ID: start.Result.ID, Token: start.Result.Token, Exit: &zero}); err == nil || err.Code != contract.CodeConflict {
		t.Fatal("old lease revived", err)
	}
}

func TestExecutionSingleReaderWithSharedClaim(t *testing.T) {
	e := newEnv(t, func(cfg *config.Config) { cfg.Limits.Readers = 1 })
	e.enroll(e.alpha)
	recipient := e.enroll(e.beta)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{
		Kind: "decision", Title: "Synthetic parser fixture", Body: "Use only in the synthetic parser fixture, outside it this is not applicable.",
		ExpiresAt: time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
	})[0]
	e.must(e.root, "", "share", claim, "--to", recipient)
	if err := os.Chdir(e.beta); err != nil {
		t.Fatal(err)
	}
	cl := server.Client{Socket: e.cfg.AgentSocket, Timeout: 2 * time.Second}
	result, problem := cl.Call(t.Context(), "jobs", contract.JobsRequest{})
	var snapshot struct{ Result contract.JobsResult }
	if problem != nil || json.Unmarshal(result, &snapshot) != nil || snapshot.Result.Cursor == "" {
		t.Fatal("snapshot must not require a second database reader", problem)
	}
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "note", Title: "Unrelated fixture edit"})
	var delta contract.JobsResult
	e.must(e.beta, "", "jobs", "--cursor", snapshot.Result.Cursor).into(t, &delta)
	if delta.Cursor == "" || len(delta.Jobs)+len(delta.Watches) != 0 {
		t.Fatal("foreign claim edits affected the execution stream", delta)
	}
}
