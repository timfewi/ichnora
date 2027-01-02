package integration

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
)

func TestReadOnlyPrototype(t *testing.T) {
	e := newEnvIn(t, "/tmp", func(cfg *config.Config) {
		cfg.ReadOnlyWorktree = filepath.Join(cfg.WorkspaceRoots[0], "alpha")
	})
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	command := func(ctx context.Context, dir string, args ...string) *exec.Cmd {
		cmd := exec.CommandContext(ctx, self, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "ICHNORA_TEST_MAIN=1")
		return cmd
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	requireCode := func(r result, code contract.Code) {
		t.Helper()
		if r.Code == 0 || r.errCode() != code {
			t.Fatalf("wanted %s, got %s", code, r.Raw)
		}
	}
	requireCode(e.cli(e.alpha, "", "status"), contract.CodeOutOfScope)
	alphaID := e.enroll(e.alpha)
	e.enroll(e.beta)
	other := filepath.Join(e.ws, "alpha-other-worktree")
	mkRepo(t, other, strings.Repeat("a", 40))
	e.enroll(other, "--worktree-of", alphaID)

	var enrolled struct {
		Roots []struct {
			Worktree string
			Path     string
		}
	}
	info := e.must(e.root, "", "projects")
	var projects []json.RawMessage
	info.into(t, &projects)
	var worktree string
	for _, project := range projects {
		if err := json.Unmarshal(project, &enrolled); err != nil {
			t.Fatal(err)
		}
		for _, r := range enrolled.Roots {
			if r.Path == e.alpha {
				worktree = r.Worktree
			}
		}
	}
	if worktree == "" {
		t.Fatalf("missing enrolled worktree: %s", info.Raw)
	}
	checkScope := func(r result) {
		t.Helper()
		var status struct {
			Scope   contract.ScopeInfo
			Service map[string]any
		}
		r.into(t, &status)
		if status.Service["version"] != contract.ReleaseVersion {
			t.Fatalf("unexpected service version: %v", status.Service["version"])
		}
		if schema, ok := status.Service["schema"].(float64); !ok || schema < 9 {
			t.Fatalf("service lacks measured root migration: %v", status.Service["schema"])
		}
		if status.Scope != (contract.ScopeInfo{Project: "alpha", ProjectID: alphaID, Worktree: worktree}) || status.Service["sqlite"] == "" || status.Service["sqlite"] == nil {
			t.Fatalf("unexpected scope or SQLite status: %s", r.Raw)
		}
	}
	checkScope(e.must(e.alpha, "", "status"))
	for _, dir := range []string{e.beta, other, e.ws} {
		requireCode(e.cli(dir, "", "status"), contract.CodeOutOfScope)
	}
	cl := server.Client{Socket: e.cfg.AgentSocket, Role: "reader,capture,admin"}
	if _, err := cl.Call(ctx, "search", map[string]string{"query": "", "cwd": e.alpha, "project": "alpha"}); err == nil || err.Code != contract.CodeOutOfScope {
		t.Fatalf("agent-supplied scope was not refused: %v", err)
	}
	checkScope(e.must(filepath.Join(e.alpha, "parser"), "", "status"))
	if _, err := cl.Call(ctx, "status", map[string]string{"project": "alpha"}); err == nil || err.Code != contract.CodeInvalid {
		t.Fatalf("status accepted a scope field: %v", err)
	}

	input := contract.ClaimInput{Kind: "decision", Title: "Cache keys include the source digest", Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}}
	requireCode(e.cli(e.alpha, capture(t, input), "capture"), contract.CodeForbidden)
	requireCode(e.cli(e.alpha, "", "projects", "--admin-socket", e.cfg.AgentSocket), contract.CodeForbidden)
	seed := func(dir string, input contract.ClaimInput) string {
		t.Helper()
		var seeded contract.CaptureResult
		e.must(dir, capture(t, input), "capture", "--socket", e.cfg.AdminSocket).into(t, &seeded)
		if !seeded.Durable || len(seeded.IDs) != 1 {
			t.Fatalf("capture not durable: %+v", seeded)
		}
		return seeded.IDs[0]
	}
	claim := seed(e.alpha, input)
	hidden := seed(e.beta, contract.ClaimInput{Kind: "decision", Title: "Cache keys contain outside-marker"})
	external := filepath.Join(e.beta, "README.md")
	link := filepath.Join(e.alpha, "escape.md")
	if err := os.Symlink(external, link); err != nil {
		t.Fatal(err)
	}
	denied := contract.ClaimInput{Kind: "decision", Title: "Excluded source", Depends: []contract.Ref{{Kind: "file", Path: "escape.md"}}}
	requireCode(e.cli(e.alpha, capture(t, denied), "capture", "--socket", e.cfg.AdminSocket), contract.CodePolicyDenied)
	var found contract.SearchResult
	e.must(e.alpha, "", "search", "cache keys", "--question", "What do the cache keys include?").into(t, &found)
	if item := find(found.Items, claim); item == nil || item.Applicability != "current" || find(found.Items, hidden) != nil {
		t.Fatalf("question did not return only in-scope current evidence: %+v", found.Items)
	}
	checkEvidence := func(state, validation string) {
		t.Helper()
		var ev contract.EvidenceResult
		e.must(e.alpha, "", "evidence", claim).into(t, &ev)
		if ev.Applicability != state || len(ev.Checks) != 1 || ev.Checks[0].Validation != validation {
			t.Fatalf("evidence: %+v", ev)
		}
	}
	checkEvidence("current", "unchanged")

	mcpStatus := func(dir string, code contract.Code) {
		t.Helper()
		cmd := command(ctx, dir, "mcp", "--socket", e.cfg.AgentSocket)
		bridge, err := mcp.NewClient(&mcp.Implementation{Name: "scope-test", Version: "1"}, nil).Connect(ctx, &mcp.CommandTransport{Command: cmd}, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer bridge.Close()
		call := func(tool string, args map[string]any) result {
			t.Helper()
			response, err := bridge.CallTool(ctx, &mcp.CallToolParams{Name: tool, Arguments: args})
			if err != nil {
				t.Fatal(err)
			}
			if len(response.Content) != 1 {
				t.Fatalf("invalid tool response: %+v", response)
			}
			text, ok := response.Content[0].(*mcp.TextContent)
			if !ok {
				t.Fatalf("expected text result: %+v", response)
			}
			var out result
			if err := json.Unmarshal([]byte(text.Text), &out); err != nil {
				t.Fatal(err)
			}
			out.Raw = text.Text
			if response.IsError {
				out.Code = 1
			}
			return out
		}
		r := call("memory_status", map[string]any{})
		if code != "" {
			requireCode(r, code)
			return
		}
		checkScope(r)
		var search contract.SearchResult
		call("memory_search", map[string]any{"query": "cache keys"}).into(t, &search)
		if find(search.Items, claim) == nil || find(search.Items, hidden) != nil {
			t.Fatalf("MCP search leaked or lost data: %+v", search.Items)
		}
	}
	mcpStatus(e.alpha, "")
	mcpStatus(other, contract.CodeOutOfScope)

	if out, err := command(ctx, e.root, "serve", "--config", e.cfgPath).CombinedOutput(); err == nil || !strings.Contains(string(out), "state directory is locked") {
		t.Fatalf("second service did not hit state lock: %v %s", err, out)
	}
	writeFile(t, filepath.Join(e.alpha, "parser", "cache.go"), "package parser\n// updated fixture\n")
	checkEvidence("stale", "changed since capture")
	e.stop()
	requireCode(e.cli(e.alpha, "", "status"), contract.CodeUnavailable)
	e.start()
	checkScope(e.must(e.alpha, "", "status"))
	checkEvidence("stale", "changed since capture")

	file := filepath.Join(e.alpha, "parser", "cache.go")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(external, file); err != nil {
		t.Fatal(err)
	}
	var swapped contract.EvidenceResult
	e.must(e.alpha, "", "evidence", claim).into(t, &swapped)
	if len(swapped.Checks) != 1 || !strings.HasPrefix(swapped.Checks[0].Validation, "missing:") || swapped.Checks[0].Current != "" {
		t.Fatalf("evidence opened an out-of-project replacement: %+v", swapped)
	}

	nested := filepath.Join(e.alpha, "nested")
	mkRepo(t, nested, strings.Repeat("d", 40))
	e.enroll(nested)
	for _, args := range [][]string{{"status"}, {"search", "cache keys"}, {"read", claim}, {"evidence", claim}} {
		requireCode(e.cli(nested, "", args...), contract.CodeOutOfScope)
	}
	if err := os.Chdir(e.root); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(e.alpha, e.alpha+"-old"); err != nil {
		t.Fatal(err)
	}
	mkRepo(t, e.alpha, strings.Repeat("b", 40))
	requireCode(e.cli(e.alpha, "", "status"), contract.CodeOutOfScope)
}
