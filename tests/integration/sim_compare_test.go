package integration

import (
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"
)

func TestSimCompare(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta)
	for _, key := range []string{"ttl", "digest"} {
		e.must(e.alpha, "", "sim", "propose", "cache", key, "--cause", "collision", "--change", key, "--prediction", "two pass", "--context", "synthetic suite")
	}
	writeFile(t, e.alpha+"/check.txt", "1 passed")
	e.must(e.alpha, "", "sim", "observe", "cache", "ttl", "--outcome", "one passed", "--evidence", "check.txt")
	if r := e.cli(e.beta, "", "sim", "compare", "cache", "digest", "ttl"); r.errCode() != contract.CodeNotFound {
		t.Errorf("wrong scope result: %s", r.Raw)
	}
	args := []string{"sim", "compare", "cache", "digest", "ttl"}
	generation := func() int64 {
		var status struct{ Service struct{ Generation int64 } }
		e.must(e.alpha, "", "status").into(t, &status)
		return status.Service.Generation
	}
	before := generation()
	first := e.must(e.alpha, "", args...)
	var pair contract.SimComparison
	first.into(t, &pair)
	if pair.Left.Attempt != "digest" || pair.Left.EvidenceStatus != "pending" || pair.Right.Attempt != "ttl" ||
		pair.Right.EvidenceStatus != "match" || pair.Right.Prediction != "two pass" || pair.Right.Outcome != "one passed" ||
		pair.SameChange == nil || *pair.SameChange || pair.SameContext == nil || !*pair.SameContext {
		t.Fatal(first.Raw)
	}

	reader := server.Client{Socket: e.cfg.AgentSocket, Role: "reader"}
	req := contract.SimRequest{Action: "compare", Problem: "cache", Left: "digest", Right: "ttl"}
	cs, closeSession := connectMCP(t, t.Context(), mcpbridge.Server("test", reader), &mcp.Implementation{Name: "trial-reader", Version: "1"})
	defer closeSession()
	if raw := recallMCP(t, t.Context(), cs, "memory_sim", req, &pair); raw != first.Raw {
		t.Errorf("reader comparison differs from CLI: %s", raw)
	}
	writer := server.Client{Socket: e.cfg.AgentSocket, Role: "capture"}
	if _, err := writer.Call(t.Context(), "sim", req); err == nil || err.Code != contract.CodeForbidden {
		t.Errorf("comparison without reader permission: %v", err)
	}
	if before == 0 || before != generation() {
		t.Error("comparison advanced the service generation")
	}

	writeFile(t, e.alpha+"/check.txt", "2 passed")
	e.must(e.alpha, "", "sim", "observe", "cache", "digest", "--outcome", "both passed", "--evidence", "check.txt")
	var drift contract.SimComparison
	e.must(e.alpha, "", args...).into(t, &drift)
	if drift.Left.EvidenceStatus != "match" || drift.Right.EvidenceStatus != "changed" || drift.Right.EvidenceSHA256 != pair.Right.EvidenceSHA256 {
		t.Fatalf("reused result path erased a historical difference: %+v", drift)
	}
	if err := os.Remove(e.alpha + "/check.txt"); err != nil {
		t.Fatal(err)
	}
	e.must(e.alpha, "", args...).into(t, &drift)
	if drift.Left.EvidenceStatus != "unavailable" || drift.Right.EvidenceStatus != "unavailable" {
		t.Fatalf("missing file: %+v", drift)
	}
	writeFile(t, e.beta+"/check.txt", "2 passed")
	if err := os.Symlink(e.beta+"/check.txt", e.alpha+"/check.txt"); err != nil {
		t.Fatal(err)
	}
	e.must(e.alpha, "", args...).into(t, &drift)
	if drift.Left.EvidenceStatus != "unavailable" || drift.Right.EvidenceStatus != "unavailable" {
		t.Fatalf("followed a replacement outside the current project: %+v", drift)
	}
}

func TestSimCompareWorktreesAndRedaction(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta, "--worktree-of", "alpha")
	hidden := "clm_0123456789abcdef01234567"
	for _, key := range []string{"slow", "fast"} {
		e.must(e.alpha, "", "sim", "propose", "queue", key, "--cause", "delay", "--change", hidden,
			"--prediction", "recover", "--context", "suite "+key)
	}
	writeFile(t, e.alpha+"/log.txt", "report")
	writeFile(t, e.beta+"/log.txt", "report")
	e.must(e.alpha, "", "sim", "observe", "queue", "slow", "--outcome", hidden, "--evidence", "log.txt")
	writeFile(t, e.beta+"/"+hidden, "report")
	e.must(e.beta, "", "sim", "observe", "queue", "fast", "--outcome", "ok", "--evidence", hidden)
	raw := e.must(e.beta, "", "sim", "compare", "queue", "slow", "fast")
	var pair contract.SimComparison
	raw.into(t, &pair)
	if strings.Contains(raw.Raw, hidden) || pair.SameChange != nil || pair.SameContext == nil || *pair.SameContext ||
		pair.Left.EvidenceStatus != "other_worktree" || pair.Right.EvidenceStatus != "unavailable" {
		t.Fatalf("hidden or foreign evidence treated as local: %s", raw.Raw)
	}
}

func TestSimCompareValidationAndBudget(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	for _, key := range []string{"first", "second"} {
		e.must(e.alpha, "", "sim", "propose", "suite", key, "--cause", "noise", "--change", "repeat",
			"--prediction", strings.Repeat("x", 800), "--context", key)
	}
	args := []string{"sim", "compare", "suite", "first", "second"}
	wanted := e.must(e.alpha, "", args...)
	small := e.cli(e.alpha, "", append(args, "--max-bytes", "1024")...)
	if small.errCode() != contract.CodeInsufficientBudget || small.Error.MinBytes != len(wanted.Raw) || len(small.Result) != 0 {
		t.Fatalf("partial pair: %s", small.Raw)
	}
	if r := e.cli(e.alpha, "", "sim", "compare", "suite", "first", "unknown"); r.errCode() != contract.CodeNotFound {
		t.Fatalf("unexpected missing attempt result: %s", r.Raw)
	}
	for _, request := range [][]string{
		{"sim", "compare", "suite", "first", "first"},
		{"sim", "compare", "suite", "first", "bad/key"},
		append(args, "--limit", "1"),
		append(args, "--offset", "1"),
		append(args, "--outcome", "x"),
		append(args, "--learn-from", "x"),
	} {
		if r := e.cli(e.alpha, "", request...); r.errCode() != contract.CodeInvalid {
			t.Errorf("%v: %s", request, r.Raw)
		}
	}
	client := server.Client{Socket: e.cfg.AgentSocket}
	for _, action := range []string{"history", "propose", "observe"} {
		req := contract.SimRequest{Action: action, Problem: "suite", Left: "first", Right: "second"}
		if _, err := client.Call(t.Context(), "sim", req); err == nil || err.Code != contract.CodeInvalid {
			t.Errorf("accepted comparison keys on %s: %v", action, err)
		}
	}
}
