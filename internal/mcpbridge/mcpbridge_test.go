package mcpbridge

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
)

// connect returns a client of the bridge and the resolved input schema of
// every advertised tool.
func connect(t *testing.T) (*mcp.ClientSession, map[string]*jsonschema.Resolved) {
	t.Helper()
	return connectAs(t, "")
}

func connectAs(t *testing.T, role string) (*mcp.ClientSession, map[string]*jsonschema.Resolved) {
	t.Helper()
	ctx := t.Context()
	st, ct := mcp.NewInMemoryTransports()
	s := Server("test", server.Client{Role: role})
	ss, err := s.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ss.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	schemas := map[string]*jsonschema.Resolved{}
	for tool, err := range client.Tools(ctx, nil) {
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatal(err)
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatal(err)
		}
		if schemas[tool.Name], err = schema.Resolve(nil); err != nil {
			t.Fatal(err)
		}
	}
	return client, schemas
}

func TestAdvertisedSearchBudget(t *testing.T) {
	client, schemas := connect(t)
	resolved := schemas["memory_search"]
	if resolved == nil {
		t.Fatal("memory_search missing from tools/list")
	}
	args := map[string]any{"query": "benchmark luna"}
	if err := resolved.Validate(args); err != nil {
		t.Fatalf("omitting the budget: %v", err)
	}
	for _, n := range []int{0, 1000, contract.MinBudget, contract.MaxBudget, contract.MaxBudget + 1} {
		args["max_bytes"] = n
		_, budgetErr := contract.Budget(n)
		if schemaErr := resolved.Validate(args); (schemaErr == nil) != (budgetErr == nil) {
			t.Errorf("budget %d: schema error %v, contract error %v", n, schemaErr, budgetErr)
		}
	}
	args["max_bytes"] = 1000
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_search", Arguments: args})
	if err != nil {
		t.Fatal(err)
	}
	if !result.IsError || len(result.Content) != 1 {
		t.Fatalf("expected MCP validation error for 1000 bytes: %+v", result)
	}
	message, ok := result.Content[0].(*mcp.TextContent)
	if !ok || !strings.Contains(message.Text, "max_bytes") {
		t.Fatalf("expected validation error to identify max_bytes: %+v", result.Content[0])
	}
}

// The schemas name the values of docs/contract.md. An optional field keeps
// accepting the empty string that the service reads as omitted.
func TestAdvertisedValues(t *testing.T) {
	_, schemas := connect(t)
	claim := func(field string, value any) map[string]any {
		return map[string]any{"claims": []any{map[string]any{"kind": "decision", "title": "t", field: value}}}
	}
	ref := func(role string) func(string) map[string]any {
		return func(kind string) map[string]any { return claim(role, []any{map[string]any{"kind": kind}}) }
	}
	task := func(field string) func(string) map[string]any {
		return func(value string) map[string]any { return map[string]any{"action": "list", field: value} }
	}
	for _, c := range []struct {
		tool, field string
		args        func(string) map[string]any
		values      string
		omitted     map[string]any
	}{
		{"memory_search", "view", func(v string) map[string]any { return map[string]any{"query": "", "view": v} }, "working history all review", map[string]any{"query": ""}},
		{"memory_search", "kinds", func(v string) map[string]any { return map[string]any{"query": "", "kinds": []any{v}} }, "observation decision summary note source", nil},
		{"memory_capture", "kind", func(v string) map[string]any { return claim("kind", v) }, "observation decision summary note", nil},
		{"memory_capture", "status", func(v string) map[string]any { return claim("status", v) }, "observed inferred", map[string]any{"claims": []any{map[string]any{"kind": "decision", "title": "t"}}}},
		{"memory_capture", "support", ref("support"), "file ast json_field tabula event turn claim checkpoint attempt check external", nil},
		{"memory_capture", "depends", ref("depends"), "file ast json_field tabula revision environment", nil},
		{"memory_update", "status", func(v string) map[string]any { return map[string]any{"id": "clm_x", "status": v, "reason": "r"} }, "disputed invalidated", nil},
		{"memory_task", "action", func(v string) map[string]any { return map[string]any{"action": v} }, "list create checkpoint transition resume", nil},
		{"memory_task", "to", task("to"), "active blocked completed cancelled reopened", map[string]any{"action": "list"}},
		{"memory_task", "outcome", func(v string) map[string]any {
			check := map[string]any{"check": "c", "outcome": v, "inputs": map[string]any{}}
			return map[string]any{"action": "checkpoint", "checkpoint": map[string]any{"verification": []any{check}}}
		}, "passed failed skipped", nil},
		{"memory_sim", "action", func(v string) map[string]any { return map[string]any{"action": v, "problem": "p"} }, "history compare propose observe", nil},
	} {
		schema := schemas[c.tool]
		for _, value := range strings.Fields(c.values) {
			if err := schema.Validate(c.args(value)); err != nil {
				t.Errorf("%s %s %q: %v", c.tool, c.field, value, err)
			}
		}
		if err := schema.Validate(c.args("unlisted")); err == nil {
			t.Errorf("%s %s accepts an unlisted value", c.tool, c.field)
		}
		if err := schema.Validate(c.args("")); err == nil {
			t.Errorf("%s %s accepts an empty string", c.tool, c.field)
		}
		if c.omitted != nil {
			if err := schema.Validate(c.omitted); err != nil {
				t.Errorf("%s rejects omitted %s: %v", c.tool, c.field, err)
			}
		}
	}
}

func TestToolListFollowsRequestedRole(t *testing.T) {
	_, all := connect(t)
	for _, role := range []string{"reader,capture", " capture , reader"} {
		if _, schemas := connectAs(t, role); len(schemas) != len(all) {
			t.Errorf("role %q lists %d of %d tools", role, len(schemas), len(all))
		}
	}
	_, reader := connectAs(t, "reader")
	for name := range all {
		write := name == "memory_capture" || name == "memory_update"
		if _, listed := reader[name]; listed == write {
			t.Errorf("%s listed for a reader: %t", name, listed)
		}
	}
	for _, c := range []struct {
		tool  string
		args  map[string]any
		reads bool
	}{
		{"memory_task", map[string]any{"action": "list", "limit": 5, "cursor": "c"}, true},
		{"memory_task", map[string]any{"action": "resume", "task_id": "tsk_x", "max_bytes": 2048}, true},
		{"memory_task", map[string]any{"action": "recover"}, true},
		{"memory_task", map[string]any{"action": "create", "title": "t"}, false},
		{"memory_task", map[string]any{"action": "checkpoint"}, false},
		{"memory_task", map[string]any{"action": "transition"}, false},
		{"memory_task", map[string]any{"action": "list", "checkpoint": map[string]any{}}, false},
		{"memory_sim", map[string]any{"action": "history", "problem": "p", "offset": 1, "limit": 5}, true},
		{"memory_sim", map[string]any{"action": "compare", "problem": "p", "left": "a", "right": "b", "max_bytes": 2048}, true},
		{"memory_sim", map[string]any{"action": "compare", "problem": "p", "learn_from": []any{"config"}}, false},
		{"memory_sim", map[string]any{"action": "propose", "problem": "p"}, false},
		{"memory_sim", map[string]any{"action": "observe", "problem": "p"}, false},
		{"memory_sim", map[string]any{"action": "history", "problem": "p", "outcome": "o"}, false},
	} {
		if err := reader[c.tool].Validate(c.args); (err == nil) != c.reads {
			t.Errorf("reader schema of %s for %v: %v", c.tool, c.args, err)
		}
		if err := all[c.tool].Validate(c.args); err != nil {
			t.Errorf("full schema of %s for %v: %v", c.tool, c.args, err)
		}
	}
}

// The bridge fills in the session hint, so no tool advertises it.
func TestSchemasHideClientSetSession(t *testing.T) {
	for name, s := range map[string]*jsonschema.Schema{"search": searchSchema(), "capture": captureSchema(), "task": taskSchema()} {
		if _, ok := s.Properties["session"]; ok {
			t.Errorf("%s schema advertises session", name)
		}
	}
}
