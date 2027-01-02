package integration

import (
	"encoding/json"
	"regexp"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"
)

var checkTime = regexp.MustCompile(`"checked_at":"[^"]*"`)

// Every MCP tool and its command return the same envelope, for results and
// for service errors, to a client that Ichnora has never heard of.
func TestCLIAndMCPShareEveryEnvelope(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Cache keys include the source digest",
		Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	var created contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Review cache keys").into(t, &created)
	task := created.Task.ID
	e.must(e.alpha, "", "sim", "propose", "cache-collisions", "digest-v1", "--cause", "short keys",
		"--change", "add the digest", "--prediction", "no collisions", "--context", "synthetic suite")

	cs, closeSession := connectMCP(t, t.Context(), mcpbridge.Server("test", server.Client{Socket: e.cfg.AgentSocket}),
		&mcp.Implementation{Name: "unlisted-client", Version: "0"})
	defer closeSession()

	type args = map[string]any
	note := args{"kind": "note", "title": "x", "supersedes": []string{"clm_missing"}}
	compared := map[string]bool{}
	for _, c := range []struct {
		dir, stdin string
		cli        []string
		tool       string
		args       args
		code       contract.Code
	}{
		{e.alpha, "", []string{"status"}, "memory_status", args{}, ""},
		{e.beta, "", []string{"status"}, "memory_status", args{}, ""},
		{e.root, "", []string{"status"}, "memory_status", args{}, ""},
		{e.alpha, "", []string{"context", "cache keys"}, "memory_context", args{"query": "cache keys"}, ""},
		{e.alpha, "", []string{"context", "--task", task}, "memory_context", args{"task_id": task}, ""},
		{e.alpha, "", []string{"search", "cache keys"}, "memory_search", args{"query": "cache keys"}, ""},
		{e.beta, "", []string{"search", "cache keys"}, "memory_search", args{"query": "cache keys"}, ""},
		{e.root, "", []string{"search", "cache keys"}, "memory_search", args{"query": "cache keys"}, contract.CodeOutOfScope},
		{e.alpha, "", []string{"search", "cache", "--cursor", "unknown"}, "memory_search", args{"query": "cache", "cursor": "unknown"}, contract.CodeCursorExpired},
		{e.alpha, "", []string{"read", claim, task, "clm_missing"}, "memory_read", args{"ids": []string{claim, task, "clm_missing"}}, ""},
		{e.beta, "", []string{"read", claim}, "memory_read", args{"ids": []string{claim}}, ""},
		{e.alpha, "", []string{"read", claim, "--max-bytes", "100"}, "memory_read", args{"ids": []string{claim}, "max_bytes": 100}, contract.CodeBudgetTooSmall},
		{e.alpha, "", []string{"evidence", claim}, "memory_evidence", args{"id": claim}, ""},
		{e.beta, "", []string{"evidence", claim}, "memory_evidence", args{"id": claim}, contract.CodeNotFound},
		{e.alpha, "", []string{"timeline", claim}, "memory_timeline", args{"id": claim}, ""},
		{e.alpha, "", []string{"timeline", claim, "--known-at", "yesterday"}, "memory_timeline", args{"id": claim, "known_at": "yesterday"}, contract.CodeInvalid},
		{e.alpha, "", []string{"changes", task}, "memory_changes", args{"task_id": task}, ""},
		{e.alpha, "", []string{"jobs"}, "memory_jobs", args{}, ""},
		{e.alpha, "", []string{"task", "list"}, "memory_task", args{"action": "list"}, ""},
		{e.alpha, "", []string{"resume", task}, "memory_task", args{"action": "resume", "task_id": task}, ""},
		{e.beta, "", []string{"resume", task}, "memory_task", args{"action": "resume", "task_id": task}, contract.CodeNotFound},
		{e.alpha, "", []string{"recover", "--latest"}, "memory_task", args{"action": "recover"}, ""},
		{e.alpha, `{"completed":["x"]}`, []string{"task", "checkpoint", task, "--expected-revision", "9", "--checkpoint-stdin"},
			"memory_task", args{"action": "checkpoint", "task_id": task, "expected_revision": 9, "checkpoint": args{"completed": []string{"x"}}}, contract.CodeConflict},
		{e.alpha, "", []string{"task", "transition", task, "--to", "blocked", "--expected-revision", "9", "--reason", "x"},
			"memory_task", args{"action": "transition", "task_id": task, "to": "blocked", "expected_revision": 9, "reason": "x"}, contract.CodeConflict},
		{e.alpha, mustMarshal(t, args{"claims": []args{note}}), []string{"capture"}, "memory_capture", args{"claims": []args{note}}, contract.CodeOutOfScope},
		{e.alpha, "", []string{"update", claim, "--status", "disputed", "--reason", "x", "--expected-revision", "9"},
			"memory_update", args{"id": claim, "status": "disputed", "reason": "x", "expected_revision": 9}, contract.CodeConflict},
		{e.alpha, "", []string{"sim", "history", "cache-collisions"}, "memory_sim", args{"action": "history", "problem": "cache-collisions"}, ""},
		{e.alpha, "", []string{"sim", "observe", "cache-collisions", "unknown", "--outcome", "x", "--evidence", "parser/cache.go"},
			"memory_sim", args{"action": "observe", "problem": "cache-collisions", "attempt": "unknown", "outcome": "x", "evidence": "parser/cache.go"}, contract.CodeNotFound},
	} {
		compared[c.tool] = true
		viaCLI := e.cli(c.dir, c.stdin, c.cli...)
		if viaCLI.errCode() != c.code {
			t.Errorf("%v: code %q, want %q: %s", c.cli, viaCLI.errCode(), c.code, viaCLI.Raw)
		}
		res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: c.tool, Arguments: c.args})
		if err != nil {
			t.Fatalf("%s: %v", c.tool, err)
		}
		viaMCP := res.Content[0].(*mcp.TextContent).Text
		if res.IsError != (c.code != "") || checkTime.ReplaceAllString(viaMCP, "") != checkTime.ReplaceAllString(viaCLI.Raw, "") {
			t.Errorf("%v and %s disagree\ncli %s\nmcp %s", c.cli, c.tool, viaCLI.Raw, viaMCP)
		}
	}
	for tool, err := range cs.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if !compared[tool.Name] {
			t.Errorf("%s has no comparison with its command", tool.Name)
		}
	}
}

func mustMarshal(t *testing.T, value any) string {
	t.Helper()
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}
