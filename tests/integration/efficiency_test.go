package integration

import (
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
)

func TestPreviewDiscardsIncidentalMatches(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	claim := func(title, body string, conflicts ...string) string {
		return e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: title, Body: body, Contradicts: conflicts, ExpiresAt: "2099-01-01T00:00:00Z"})[0]
	}
	preview := func(query string) string { return e.must(e.alpha, "", "context", query).Raw }
	noise := claim("Export heading", "Use the value from the bank.")
	query := "What value should audit_days have?"
	if got := preview(query); strings.Contains(got, noise) {
		t.Errorf("body coincidence returned without relevant evidence: %s", got)
	}
	correct := claim("Audit log retention (audit_days)", "Keep records for 400 days.")
	if got := preview(query); !strings.Contains(got, correct) || strings.Contains(got, noise) {
		t.Errorf("wrong identifier match: %s", got)
	}
	if got := e.search(e.alpha, query); len(got.Items) != 2 {
		t.Fatalf("explicit search lost a fallback: %+v", got)
	}
	if got := preview("How long do we keep audit logs?"); !strings.Contains(got, correct) {
		t.Fatalf("paraphrase lost: %s", got)
	}
	other := claim("Storage policy", "Configure cache_ttl in seconds.")
	if got := preview("What value should cache_ttl have?"); !strings.Contains(got, other) {
		t.Errorf("body identifier lost: %s", got)
	}
	unrelatedTitle := claim("Default value", "Used for printing.")
	if got := preview("What value should cache_ttl have?"); !strings.Contains(got, other) || strings.Contains(got, unrelatedTitle) {
		t.Errorf("a generic title displaced an identifier: %s", got)
	}
	numeric := claim("Retry 8 times", "Circuit breaker settings.")
	if got := preview("What does drain(5, 6, 8) return?"); strings.Contains(got, numeric) {
		t.Errorf("number was the only match: %s", got)
	}
	if got := preview("8"); !strings.Contains(got, numeric) {
		t.Errorf("explicit number lost: %s", got)
	}
	fileQuery := "Which port does deploy/gateway.yaml use?"
	unrelated := claim("Console port", "Local listener.")
	if got := preview(fileQuery); strings.Contains(got, unrelated) {
		t.Errorf("single word with unrelated path: %s", got)
	}
	writeFile(t, e.alpha+"/deploy/gateway.yaml", "port: 9100")
	port := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Port mapping", Depends: []contract.Ref{{Kind: "file", Path: "deploy/gateway.yaml"}}})[0]
	if got := preview(fileQuery); !strings.Contains(got, port) {
		t.Errorf("explicit file lost: %s", got)
	}
	partner := claim("Logging exception", "A different value applies.", correct)
	if got := preview(query); !strings.Contains(got, partner) || !strings.Contains(got, correct) {
		t.Fatalf("conflict partner lost: %s", got)
	}
}

func TestPreviewFileEvidence(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	file := ".deploy/api_gateway.prod.yaml"
	writeFile(t, e.alpha+"/"+file, "port: 9100")
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Port mapping", Depends: []contract.Ref{{Kind: "file", Path: file}}})[0]
	body := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Network mapping", Body: "The port is 9100.", Depends: []contract.Ref{{Kind: "file", Path: file}}})[0]
	if got := e.must(e.alpha, "", "context", "Which port does "+file+" use?"); !strings.Contains(got.Raw, body) {
		t.Errorf("missing body match for file: %s", got.Raw)
	}
	other := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Console port", ExpiresAt: "2099-01-01T00:00:00Z"})[0]
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "API naming", Body: "Use api_gateway.", ExpiresAt: "2099-01-01T00:00:00Z"})
	for _, path := range []string{file, "./" + file} {
		got := e.must(e.alpha, "", "context", "Which port does "+path+" use?")
		if !strings.Contains(got.Raw, id) || strings.Contains(got.Raw, other) {
			t.Errorf("wrong evidence for %s: %s", path, got.Raw)
		}
	}
	writeFile(t, e.alpha+"/"+file, "port: 9200")
	var stale contract.ContextResult
	e.must(e.alpha, "", "context", "Which port does "+file+" use?").into(t, &stale)
	if stale.Stale != 2 {
		t.Errorf("missing stale file warning: %+v", stale)
	}
}

func TestBriefContextPreservesConflictsAndIdentifiers(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	primary := contract.ClaimInput{Kind: "decision", Title: "Storage budget", Body: "The archive has separate retention and review limits.", ExpiresAt: "2099-01-01T00:00:00Z"}
	id := e.captureIDs(e.alpha, primary)[0]
	full := e.must(e.alpha, "", "context", "storage")
	brief := e.must(e.alpha, "", "context", "storage", "--brief")
	var got contract.ContextResult
	brief.into(t, &got)
	if len(brief.Raw) >= len(full.Raw) || got.Context == nil || len(got.Context.Items) != 1 || got.Context.Items[0].ID != id || !got.Context.Items[0].Truncated || got.Context.Items[0].Text != primary.Title || got.Context.Notice == "" {
		t.Fatalf("brief preview lost its meaning: %s", brief.Raw)
	}
	if r := e.must(e.alpha, "", "read", id); !strings.Contains(r.Raw, primary.Body) {
		t.Fatalf("cannot retrieve omitted body: %s", r.Raw)
	}
	if r := e.cli(e.alpha, "", "context", "--mode", "working_set", "--task", "tsk_test", "--brief"); r.errCode() != contract.CodeInvalid {
		t.Fatalf("brief used outside preview: %s", r.Raw)
	}
	other := primary
	other.Title = "Storage alternative"
	other.Contradicts = []string{id}
	e.captureIDs(e.alpha, other)
	if a, b := e.must(e.alpha, "", "context", "storage"), e.must(e.alpha, "", "context", "storage", "--brief"); a.Raw != b.Raw || !strings.Contains(a.Raw, "Unresolved conflict") {
		t.Fatalf("conflict details changed: %s vs %s", a.Raw, b.Raw)
	}
}

func TestLearnedTrialTracksInputsAndEvidence(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta)
	for _, path := range []string{"worker.go", "limits.ini", "result.txt"} {
		writeFile(t, e.alpha+"/"+path, path+" original\n")
	}
	e.must(e.alpha, "", "sim", "propose", "worker-hang", "raise-timeout", "--cause", "network delay",
		"--change", "double the timeout", "--prediction", "fixture passes", "--context", "synthetic fixture")
	observe := []string{"sim", "observe", "worker-hang", "raise-timeout", "--outcome", "Still hanging.", "--evidence", "result.txt"}
	for _, path := range []string{"result.txt", "../beta/result.txt", "missing.go"} {
		if got := e.cli(e.alpha, "", append(observe, "--learn-from", path)...); got.errCode() == "" {
			t.Fatalf("invalid learning input accepted: %s", got.Raw)
		}
	}
	var history contract.SimHistory
	e.must(e.alpha, "", "sim", "history", "worker-hang").into(t, &history)
	if len(history.Attempts) != 1 || history.Attempts[0].Outcome != "" {
		t.Fatal("failed learning committed an observation")
	}
	args := append(observe, "--learn-from", "worker.go", "--learn-from", "limits.ini")
	first := e.must(e.alpha, "", args...)
	var stored map[string]string
	first.into(t, &stored)
	id := stored["claim_id"]
	if id == "" {
		t.Fatalf("missing trial claim: %s", first.Raw)
	}
	e.stop()
	e.start()
	replay := e.must(e.alpha, "", append(observe, "--learn-from", "limits.ini", "--learn-from", "worker.go")...)
	if first.Raw != replay.Raw {
		t.Fatal("replay changed the trial")
	}
	if got := e.cli(e.alpha, "", append(observe, "--learn-from", "worker.go")...); got.errCode() != contract.CodeConflict {
		t.Errorf("replay accepted a missing dependency: %s", got.Raw)
	}
	found := e.search(e.alpha, "worker hang")
	if len(found.Items) != 1 || found.Items[0].ID != id {
		t.Fatalf("expected one trial: %+v", found.Items)
	}
	probe := func(workspace string) contract.ContextResult {
		var result contract.ContextResult
		e.must(workspace, "", "context", "worker hang").into(t, &result)
		return result
	}
	if got := probe(e.beta); got.Context != nil || got.Stale != 0 {
		t.Fatal("cross-project recall")
	}
	if got := probe(e.alpha); got.Context == nil || len(got.Context.Items) != 1 || !strings.Contains(got.Context.Items[0].Text, "Still hanging.") || !strings.Contains(got.Context.Items[0].Text, "double the timeout") {
		t.Fatalf("missing outcome or intervention: %+v", got)
	}
	if r := e.must(e.alpha, "", "evidence", id); !strings.Contains(r.Raw, "historical_attempt") || !strings.Contains(r.Raw, "fixture passes") {
		t.Fatalf("lost attempt evidence: %s", r.Raw)
	}
	for _, path := range []string{"limits.ini", "worker.go", "result.txt"} {
		writeFile(t, e.alpha+"/"+path, "changed\n")
		if got := probe(e.alpha); got.Context != nil || got.Stale != 1 {
			t.Fatalf("reused a stale trial for %s: %+v", path, got)
		}
		if got := e.cli(e.alpha, "", args...); got.errCode() != contract.CodeConflict {
			t.Errorf("replay accepted drift in %s: %s", path, got.Raw)
		}
		writeFile(t, e.alpha+"/"+path, path+" original\n")
	}
	if got := probe(e.alpha); got.Context == nil {
		t.Fatal("restored inputs did not restore eligibility")
	}
}

func TestTrialLearningRequiresExplicitInputs(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.must(e.alpha, "", "sim", "propose", "queue", "batch", "--cause", "delay", "--change", "batch requests", "--prediction", "passes", "--context", "synthetic")
	writeFile(t, e.alpha+"/queue.txt", "a")
	writeFile(t, e.alpha+"/test.txt", "b")
	args := []string{"sim", "observe", "queue", "batch", "--outcome", "failed", "--evidence", "test.txt"}
	e.must(e.alpha, "", args...)
	if r := e.cli(e.alpha, "", append(args, "--learn-from", "queue.txt")...); r.errCode() != contract.CodeConflict {
		t.Fatalf("retroactive promotion of a trial: %s", r.Raw)
	}
	if got := e.search(e.alpha, "queue"); len(got.Items) != 0 {
		t.Fatal("ordinary observations must not create claims")
	}
	if r := e.cli(e.alpha, "", "sim", "history", "queue", "--learn-from", "queue.txt"); r.errCode() != contract.CodeInvalid {
		t.Fatal("history accepted learning options")
	}
}

func TestEfficientContextMCP(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	writeFile(t, e.alpha+"/input.txt", "setup\n")
	writeFile(t, e.alpha+"/output.txt", "result\n")
	e.must(e.alpha, "", "sim", "propose", "import-timeout", "buffer", "--cause", "disk access",
		"--change", "buffer writes", "--prediction", "import completes", "--context", "synthetic import")
	cs := contextMCP(t, e, e.alpha)
	var result map[string]string
	recallMCP(t, t.Context(), cs, "memory_sim", map[string]any{
		"problem": "import-timeout", "attempt": "buffer", "action": "observe", "outcome": "Import completed under the time limit.",
		"evidence": "output.txt", "learn_from": []string{"input.txt"},
	}, &result)
	var preview contract.ContextResult
	raw := recallMCP(t, t.Context(), cs, "memory_context", contract.ContextRequest{Query: "import timeout", Brief: true}, &preview)
	if result["claim_id"] == "" || preview.Context == nil || len(preview.Context.Items) != 1 ||
		preview.Context.Items[0].ID != result["claim_id"] || !preview.Context.Items[0].Truncated ||
		raw != e.must(e.alpha, "", "context", "import timeout", "--brief").Raw {
		t.Fatalf("CLI and MCP trial preview mismatch: %s", raw)
	}
}

func TestIdentifierPreviewAcrossGroups(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	claim := func(title, body string, conflicts ...string) string {
		return e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: title, Body: body, Contradicts: conflicts, ExpiresAt: "2099-01-01T00:00:00Z"})[0]
	}
	a := claim("cache_ttl policy", "One minute.")
	b := claim("cache_ttl policy", "Two minutes.", a)
	claim("Cache configuration", "Enable cache_ttl.")
	got := e.must(e.alpha, "", "context", "cache_ttl value production sessions")
	if !strings.Contains(got.Raw, a) || !strings.Contains(got.Raw, b) || !strings.Contains(got.Raw, "Unresolved conflict") {
		t.Errorf("identifier displaced a conflict: %s", got.Raw)
	}
	generic := claim("Default value", "Other settings.")
	file := contract.Ref{Kind: "file", Path: "policy.txt"}
	writeFile(t, e.alpha+"/policy.txt", "before")
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Queue policy", Body: "The value of queue_limit is 60.", Depends: []contract.Ref{file}})[0]
	got = e.must(e.alpha, "", "context", "value queue_limit")
	if !strings.Contains(got.Raw, id) || strings.Contains(got.Raw, generic) {
		t.Errorf("multi-word identifier result: %s", got.Raw)
	}
	writeFile(t, e.alpha+"/policy.txt", "after")
	var stale contract.ContextResult
	e.must(e.alpha, "", "context", "queue_limit production").into(t, &stale)
	if stale.Stale != 1 || stale.Context != nil {
		t.Errorf("missing stale identifier: %+v", stale)
	}
}
