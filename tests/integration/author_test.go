package integration

import (
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"
)

func TestRecordsNameTheirAuthor(t *testing.T) {
	e := newEnv(t, nil)
	e.must(e.root, "", "enroll", e.alpha)
	e.must(e.root, "", "enroll", e.beta)
	if err := os.Chdir(e.alpha); err != nil {
		t.Fatal(err)
	}
	viaMCP := func(name, version, override string) string {
		t.Helper()
		srv := mcpbridge.Server("test", server.Client{Socket: e.cfg.AgentSocket, Author: override})
		// Other clients of the same bridge must not lend their name.
		_, first := connectMCP(t, t.Context(), srv, &mcp.Implementation{Name: "first"})
		defer first()
		cs, done := connectMCP(t, t.Context(), srv, &mcp.Implementation{Name: name, Version: version})
		defer done()
		_, last := connectMCP(t, t.Context(), srv, &mcp.Implementation{Name: "last"})
		defer last()
		var out contract.CaptureResult
		recallMCP(t, t.Context(), cs, "memory_capture", contract.CaptureRequest{
			Claims: []contract.ClaimInput{{Kind: "decision", Title: "Pin the parser grammar"}},
		}, &out)
		return out.IDs[0]
	}
	author := func(dir, id string) string {
		t.Helper()
		var ev contract.EvidenceResult
		e.must(dir, "", "evidence", id).into(t, &ev)
		var read contract.ReadResult
		e.must(dir, "", "read", id).into(t, &read)
		var data struct {
			Provenance struct{ Author string }
		}
		if err := json.Unmarshal(read.Records[0].Data, &data); err != nil {
			t.Fatal(err)
		}
		if ev.Author != data.Provenance.Author {
			t.Fatalf("evidence names %q, read names %q", ev.Author, data.Provenance.Author)
		}
		return ev.Author
	}

	claim := viaMCP("harness one", "2.1\n", "")
	for id, want := range map[string]string{
		claim:                                   "harness-one/2.1",
		viaMCP("harness", "", ""):               "harness",
		viaMCP("harness", "1", "x"):             "x",
		viaMCP("harness", "1", "---"):           "---",
		viaMCP("-harness-", "", ""):             "-harness-",
		viaMCP(strings.Repeat("a", 90), "", ""): strings.Repeat("a", 64),
		e.captureIDs(e.alpha, contract.ClaimInput{Kind: "note", Title: "From CLI"})[0]: "cli",
	} {
		if got := author(e.alpha, id); got != want {
			t.Errorf("author %q, want %q", got, want)
		}
	}

	e.must(e.root, "", "share", claim, "--to", "beta")
	if got := author(e.beta, claim); got != "harness-one/2.1" {
		t.Errorf("a recipient must see who made a shared claim, got %q", got)
	}

	t.Setenv("ICHNORA_AUTHOR", "owner")
	var task contract.TaskResult
	e.must(e.alpha, `{"next_action":"Check the grammar"}`, "task", "create", "--title", "Grammar", "--checkpoint-stdin").into(t, &task)
	var read contract.ReadResult
	e.must(e.alpha, "", "read", task.CheckpointID).into(t, &read)
	if !strings.Contains(string(read.Records[0].Data), `"author":"owner"`) {
		t.Errorf("checkpoint does not name its author: %s", read.Records[0].Data)
	}
}

func TestAuthorGrantsNothing(t *testing.T) {
	e := newEnv(t, nil)
	e.must(e.root, "", "enroll", e.alpha)
	if err := os.Chdir(e.alpha); err != nil {
		t.Fatal(err)
	}
	cl := server.Client{Socket: e.cfg.AgentSocket, Role: "reader", Author: "admin"}
	_, err := cl.Call(t.Context(), "capture", contract.CaptureRequest{Claims: []contract.ClaimInput{{Kind: "note", Title: "x"}}})
	if err == nil || err.Code != contract.CodeForbidden {
		t.Fatalf("an author label must not add a role: %v", err)
	}
}
