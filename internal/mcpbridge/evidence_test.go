package mcpbridge

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestEvidenceSchemas(t *testing.T) {
	client, _ := connect(t)
	schema, err := evidenceSchema().Resolve(nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"success", "error"} {
		data, err := os.ReadFile("schema/ichnora-2-evidence." + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		var env map[string]any
		if err := json.Unmarshal(data, &env); err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(env); err != nil {
			t.Fatal(err)
		}
		if name == "success" {
			result := env["result"].(map[string]any)
			check := result["checks"].([]any)[0].(map[string]any)
			delete(check, "outcome")
			if err := schema.Validate(env); err == nil {
				t.Fatal("partial typed evidence check accepted")
			}
			for _, k := range []string{"revision", "reason_code", "checked_at", "independent_observations"} {
				delete(result, k)
			}
			if err := schema.Validate(env); err == nil {
				t.Fatal("typed check without typed verdict accepted")
			}
			for _, k := range []string{"basis", "reason_code", "checked_at"} {
				delete(check, k)
			}
			if err := schema.Validate(env); err != nil {
				t.Fatalf("legacy result rejected: %v", err)
			}
		}
		env["ok"] = name == "error"
		if err := schema.Validate(env); err == nil {
			t.Fatal("mismatched envelope accepted")
		}
	}
	advertised := false
	for tool, err := range client.Tools(t.Context(), nil) {
		if err != nil {
			t.Fatal(err)
		}
		if tool.Name == "memory_evidence" {
			advertised = tool.OutputSchema != nil
		}
	}
	if !advertised {
		t.Fatal("missing evidence output schema")
	}
	// Even when the socket is unavailable, the bridge must construct a
	// structured error alongside the original text contract.
	r, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_evidence", Arguments: map[string]any{"id": "clm_fixture"}})
	if err != nil || !r.IsError || r.StructuredContent == nil || schema.Validate(r.StructuredContent) != nil {
		t.Fatalf("unavailable service: %+v %v", r, err)
	}
}
