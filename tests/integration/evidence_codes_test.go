package integration

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
)

// No score depends on the text of an explanation, a path or a timestamp.
type assessment struct {
	ID, Status, Applicability, Code string
	Checks                          []string
	Complete                        bool
	Error                           contract.Code
}

func assess(t *testing.T, data []byte, budget int) assessment {
	t.Helper()
	var env result
	if len(data) > budget || json.Unmarshal(data, &env) != nil {
		t.Fatalf("invalid or oversized response: %s", data)
	}
	if !env.OK {
		return assessment{Error: env.errCode()}
	}
	var e contract.EvidenceResult
	env.into(t, &e)
	v := assessment{ID: e.ID, Status: e.Status, Applicability: e.Applicability, Code: e.ReasonCode, Complete: e.Complete}
	if v.Code == "" || e.CheckedAt == "" || e.Complete != (e.Omitted == 0) {
		t.Fatalf("missing evaluation metadata: %s", data)
	}
	for _, c := range e.Checks {
		if c.CheckedAt != e.CheckedAt || c.ReasonCode == "" || c.Basis == "" || c.Outcome == "" {
			t.Fatalf("partial evaluation: %+v", c)
		}
		v.Checks = append(v.Checks, c.Kind+"/"+c.Outcome+"/"+c.ReasonCode)
	}
	return v
}

func TestEvidenceClientParity(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	cs, other := stdioClient(t, e.alpha), stdioClient(t, e.beta)
	ref := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Review cache", Depends: []contract.Ref{ref}})[0]
	check := func(dir, id string, budget int, want assessment) {
		t.Helper()
		cli := e.cli(dir, "", "evidence", id, "--max-bytes", strconv.Itoa(budget))
		req := contract.EvidenceRequest{ID: id, MaxBytes: budget}
		raw, _ := (server.Client{Socket: e.cfg.AgentSocket}).Call(t.Context(), "evidence", req)
		bridge := cs
		if dir == e.beta {
			bridge = other
		}
		mr, err := bridge.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_evidence", Arguments: req})
		if err != nil || mr.IsError != (want.Error != "") || len(mr.Content) != 1 {
			t.Fatalf("MCP: %+v %v", mr, err)
		}
		text := []byte(mr.Content[0].(*mcp.TextContent).Text)
		var env any
		if json.Unmarshal(text, &env) != nil || !reflect.DeepEqual(env, mr.StructuredContent) {
			t.Fatalf("inconsistent MCP output: %s %+v", text, mr.StructuredContent)
		}
		for name, data := range map[string][]byte{"cli": []byte(cli.Raw), "socket": raw, "mcp": text} {
			got := assess(t, data, budget)
			if !want.Complete && want.Error == "" {
				got.Checks = nil
			}
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s: got %+v want %+v (%s)", name, got, want, data)
			}
		}
	}
	stable := assessment{ID: id, Status: "observed", Applicability: "current", Code: "file_digest_matched", Checks: []string{"file/match/file_digest_matched"}, Complete: true}
	check(e.alpha, id, 8192, stable)
	writeFile(t, filepath.Join(e.alpha, ref.Path), "changed")
	check(e.alpha, id, 8192, assessment{ID: id, Status: "observed", Applicability: "stale", Code: "file_digest_changed", Checks: []string{"file/mismatch/file_digest_changed"}, Complete: true})
	if err := os.Remove(filepath.Join(e.alpha, ref.Path)); err != nil {
		t.Fatal(err)
	}
	check(e.alpha, id, 8192, assessment{ID: id, Status: "observed", Applicability: "unknown", Code: "file_unavailable", Checks: []string{"file/unknown/file_unavailable"}, Complete: true})
	expired := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Past", ExpiresAt: "2001-01-01T00:00:00Z"})[0]
	check(e.alpha, expired, 8192, assessment{ID: expired, Status: "observed", Applicability: "expired", Code: "expired", Complete: true})
	e.must(e.alpha, "", "update", expired, "--status", "disputed", "--reason", "unverified")
	check(e.alpha, expired, 8192, assessment{ID: expired, Status: "disputed", Applicability: "expired", Code: "expired", Complete: true})
	var grant struct{ ID string }
	e.must(e.root, "", "share", id, "--to", beta).into(t, &grant)
	e.must(e.root, "", "revoke", grant.ID)
	check(e.beta, id, 8192, assessment{Error: contract.CodeNotFound})
	refs := []contract.Ref{}
	for i := range 10 {
		refs = append(refs, contract.Ref{Kind: "external", Locator: strconv.Itoa(i)})
	}
	many := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Many", Support: refs})[0]
	check(e.alpha, many, 1024, assessment{ID: many, Status: "observed", Applicability: "unchecked", Code: "decision_unchecked"})
	e.execStoredFixture("UPDATE refs SET detail='{' WHERE claim_id=?", id)
	check(e.alpha, id, 8192, assessment{Error: contract.CodeInvalidStored})
	for _, args := range [][]string{{"context", "Review cache"}, {"read", id}, {"search", "Review cache"}} {
		if r := e.cli(e.alpha, "", args...); r.errCode() != contract.CodeInvalidStored {
			t.Errorf("%v lost integrity error: %s", args, r.Raw)
		}
	}
}

func TestEvidenceKindsAndRoots(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	e.enroll(e.beta, "--worktree-of", "alpha")
	_, event, turn := e.seedStoredTurn(alpha, "other", "", "check")
	var task contract.TaskResult
	e.must(e.alpha, `{"objective":"synthetic"}`, "task", "create", "--title", "test", "--checkpoint-stdin").into(t, &task)
	e.must(e.alpha, "", "sim", "propose", "cache", "one", "--cause", "old state", "--change", "retry", "--prediction", "probe passes", "--context", "synthetic")
	e.must(e.alpha, "", "sim", "observe", "cache", "one", "--outcome", "probe failed", "--evidence", "parser/cache.go")
	writeFile(t, filepath.Join(e.alpha, "settings.json"), `{"value":1}`)
	ref := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	first := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Premise", Support: []contract.Ref{ref}, Depends: []contract.Ref{ref}})[0]
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Derived", Depends: []contract.Ref{
		ref, {Kind: "revision"}, {Kind: "json_field", Path: "settings.json", Field: "value", Value: "1"}, {Kind: "environment", Epoch: "fixture"},
		{Kind: "ast", Path: ref.Path, Symbol: "Key"}, {Kind: "tabula", Card: "intro", Section: "a", Fingerprint: "test"},
	}, Support: []contract.Ref{{Kind: "event", Ref: event}, {Kind: "turn", Ref: turn}, {Kind: "attempt", Ref: "cache/one"},
		{Kind: "checkpoint", Ref: task.CheckpointID}, {Kind: "check", Ref: "caller"}, {Kind: "external", Ref: "assertion"}, {Kind: "claim", Ref: first}}})[0]
	get := func(dir, id string) contract.EvidenceResult {
		var r contract.EvidenceResult
		e.must(dir, "", "evidence", id, "--max-bytes", "65536").into(t, &r)
		return r
	}
	if r := get(e.alpha, first); r.Observations != 1 || !r.DecisionRecord {
		t.Fatalf("counted decision as technical evidence: %+v", r)
	}
	same := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "One observation",
		Support:     []contract.Ref{ref, {Kind: "ast", Path: ref.Path, Symbol: "Key"}, {Kind: "attempt", Ref: "cache/one"}},
		DerivedFrom: []string{first}})[0]
	if got := get(e.alpha, same); got.Observations != 1 || len(got.Checks) != 4 {
		t.Fatal("one file counted repeatedly through AST, SIM and derivation")
	}
	r := get(e.alpha, id)
	if !r.Complete || len(r.Checks) != 13 {
		t.Fatalf("lost checks: %+v", r)
	}
	for _, c := range r.Checks {
		want := "not_checked"
		if slices.Contains([]string{"file", "json_field", "ast", "revision", "claim"}, c.Kind) {
			want = "match"
		}
		if c.Kind == "environment" || c.Kind == "tabula" {
			want = "unknown"
		}
		if c.Outcome != want || c.ReasonCode == "" || c.CheckedAt != r.CheckedAt {
			t.Errorf("%s: %+v", want, c)
		}
	}
	writeFile(t, filepath.Join(e.beta, ref.Path), "different")
	r = get(e.beta, first)
	if r.Applicability != "stale" || r.SourceWorktree == "" {
		t.Fatalf("foreign worktree: %+v", r)
	}
	for _, c := range r.Checks {
		if c.Outcome != "match" || c.Basis != "source_worktree" || c.Role == "depends" && (c.Calling == nil || c.Calling.Outcome != "mismatch") {
			t.Fatalf("caller mismatch: %+v", c)
		}
	}
}

func TestDamagedRecordsStayOutOfWorkingContext(t *testing.T) {
	e := newEnv(t, nil)
	project := e.enroll(e.alpha)
	_, event, _ := e.seedStoredTurn(project, "missing", "", "sample report")
	var task contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Proof").into(t, &task)
	id := e.captureIDs(e.alpha, contract.ClaimInput{TaskID: task.Task.ID, Kind: "observation", Title: "Proven", Support: []contract.Ref{{Kind: "event", Ref: event}}, Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	if got := e.search(e.alpha, "Proven"); got.Totals.Working != 1 {
		t.Fatal("positive evidence control failed")
	}
	broken := func(cases ...[]string) {
		t.Helper()
		for _, args := range cases {
			got := e.cli(e.alpha, "", args...)
			if got.errCode() != contract.CodeInvalidStored || strings.Contains(got.Raw, "Proven") {
				t.Errorf("unsafe result for %v: %s", args, got.errCode())
			}
		}
	}
	// A dangling internal reference is different from an external file
	// that is no longer available, or a reference marked lost by retention.
	e.execStoredFixture("DELETE FROM events WHERE id=?", event)
	broken([]string{"context", "Proven"}, []string{"search", "Proven"}, []string{"read", id}, []string{"resume", task.Task.ID}, []string{"evidence", id})
	e.execStoredFixture("UPDATE refs SET state='lost',lost_reason='source deleted' WHERE kind='event'")
	e.execStoredFixture("UPDATE claims SET valid_from='yesterday' WHERE id=?", id)
	broken([]string{"search", "Proven"}, []string{"evidence", id})
	e.execStoredFixture("UPDATE claims SET valid_from=NULL WHERE id=?", id)
	e.execStoredFixture(`UPDATE checkpoints SET body='{"constraints":[null]}'`)
	broken([]string{"resume", task.Task.ID}, []string{"context", "--task", task.Task.ID}, []string{"changes", task.Task.ID}, []string{"read", task.CheckpointID})
}

// Count actual newline-framed stdio bytes independently of the bounded
// text envelope. Only a provider can report how it tokenizes the input.
func TestEvidenceTransportSize(t *testing.T) {
	e := newEnv(t, nil)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Fixture", Depends: []contract.Ref{{Kind: "revision"}}})[0]
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), exe, "mcp")
	cmd.Dir = e.alpha
	cmd.Env = append(os.Environ(), "ICHNORA_TEST_MAIN=1")
	in, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	defer in.Close()
	var count syncBuffer
	reader := struct {
		io.Reader
		io.Closer
	}{io.TeeReader(out, &count), out}
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(t.Context(), &mcp.IOTransport{Reader: reader, Writer: in}, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	before := len(count.String())
	res, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_evidence", Arguments: map[string]any{"id": id}})
	if err != nil || res.IsError {
		t.Fatalf("call: %v %+v", err, res)
	}
	frame := len(count.String()) - before
	body := len(res.Content[0].(*mcp.TextContent).Text)
	if frame <= 2*body || body > 8192 {
		t.Fatalf("frame=%d envelope=%d", frame, body)
	}
	t.Logf("stdio_response_bytes=%d envelope_bytes=%d provider_tokens=unavailable", frame, body)
}
