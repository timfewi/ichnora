package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/server"
)

func readEvidence(t *testing.T, e *testEnv, id string) contract.EvidenceResult {
	t.Helper()
	var result contract.EvidenceResult
	e.must(e.alpha, "", "evidence", id, "--max-bytes", "65536").into(t, &result)
	if !result.Complete {
		t.Fatalf("incomplete evidence: %+v", result)
	}
	return result
}

func TestCaptureReferenceCollisions(t *testing.T) {
	e := newEnv(t, nil)
	first := contract.Ref{Kind: "tabula", Card: ".tabula/ENTRY.md", Section: "cache", Fingerprint: "f1", Path: "parser/cache.go"}
	second := first
	second.Fingerprint = "f2"
	writeFile(t, filepath.Join(e.alpha, "parser/cache.go#Key"), "another source")
	for _, pair := range [][2]contract.Ref{
		{first, second},
		{{Kind: "ast", Path: "parser/cache.go", Symbol: "Key"}, {Kind: "ast", Path: "parser/cache.go#Key"}},
		{{Kind: "external", Ref: "ab", Locator: "c"}, {Kind: "external", Ref: "a", Locator: "bc"}},
	} {
		for i := range 2 {
			items := []contract.Ref{pair[i], pair[1-i]}
			claim := contract.ClaimInput{Kind: "decision", Title: "Conflicting references"}
			if pair[0].Kind == "external" {
				claim.Support = items
			} else {
				claim.Depends = items
			}
			req := contract.CaptureRequest{RequestID: pair[0].Kind + itoaT(int64(i)), Claims: []contract.ClaimInput{{Kind: "decision", Title: "Batch marker"}, claim}}
			input, err := json.Marshal(req)
			if err != nil {
				t.Fatal(err)
			}
			if r := e.cli(e.alpha, string(input), "capture"); r.errCode() != contract.CodeInvalid {
				t.Errorf("collision for %s order %d: %s", pair[0].Kind, i, r.Raw)
			}
		}
	}
	if got := e.search(e.alpha, "--view", "all"); len(got.Items) != 0 {
		t.Fatalf("partial batch: %+v", got.Items)
	}
	// A rejected request must not consume the receipt. Exact duplicates are harmless.
	req := contract.CaptureRequest{RequestID: "tabula0", Claims: []contract.ClaimInput{{Kind: "decision", Title: "Exact duplicate", Depends: []contract.Ref{first, first}}}}
	input, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	var saved contract.CaptureResult
	e.must(e.alpha, string(input), "capture").into(t, &saved)
	if got := readEvidence(t, e, saved.IDs[0]); len(got.Checks) != 1 {
		t.Fatalf("expected one check: %+v", got)
	}
	var replay contract.CaptureResult
	e.must(e.alpha, string(input), "capture").into(t, &replay)
	if !replay.Replayed || replay.IDs[0] != saved.IDs[0] {
		t.Fatalf("retry: %+v", replay)
	}
}

func TestRevisionReadFailureDoesNotConfirmPackedValue(t *testing.T) {
	e := newEnv(t, nil)
	dir := filepath.Join(e.alpha, ".git")
	loose := filepath.Join(dir, "refs", "heads", "main")
	old := strings.Repeat("a", 40)
	writeFile(t, filepath.Join(dir, "packed-refs"), old+" refs/heads/main\n")
	in := contract.ClaimInput{Kind: "decision", Title: "Recorded revision", Depends: []contract.Ref{{Kind: "revision", Value: "current"}}}
	id := e.captureIDs(e.alpha, in)[0]
	if err := os.Remove(loose); err != nil {
		t.Fatal(err)
	}
	if got := readEvidence(t, e, id); got.Applicability != "current" {
		t.Fatalf("missing loose ref: %+v", got)
	}
	// A directory gives a deterministic read error even for privileged test users.
	if err := os.Mkdir(loose, 0755); err != nil {
		t.Fatal(err)
	}
	if got := readEvidence(t, e, id); got.Applicability != "unknown" || got.ReasonCode != "revision_unavailable" {
		t.Errorf("unreadable ref: %+v", got)
	}
	if r := e.cli(e.alpha, capture(t, in), "capture"); r.errCode() != contract.CodeInvalid {
		t.Errorf("captured unknown revision: %s", r.Raw)
	}
	if err := os.Remove(loose); err != nil {
		t.Fatal(err)
	}
	writeFile(t, loose, strings.Repeat("b", 40)+"\n")
	if got := readEvidence(t, e, id); got.Applicability != "stale" {
		t.Fatalf("new loose ref: %+v", got)
	}
}

func TestEvidenceFileAliases(t *testing.T) {
	e := newEnv(t, nil)
	writeFile(t, filepath.Join(e.alpha, "config.json"), `{"port":80}`)
	if err := os.Symlink("config.json", filepath.Join(e.alpha, "alias.json")); err != nil {
		t.Fatal(err)
	}
	support := []contract.Ref{
		{Kind: "file", Path: "alias.json"},
		{Kind: "file", Path: "config.json"},
		{Kind: "file", Path: "./config.json"},
		{Kind: "file", Path: "src/../config.json"},
		{Kind: "ast", Path: "./config.json", Symbol: "port"},
		{Kind: "json_field", Path: "././config.json", Field: "port", Value: "80"},
	}
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "File aliases", Support: support})[0]
	derived := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "summary", Title: "Derived aliases", Support: support[:1], DerivedFrom: []string{id}})[0]
	for _, key := range []string{id, derived} {
		ev := readEvidence(t, e, key)
		_, record := readProvenanceClaim(t, e, e.alpha, key)
		item := find(e.search(e.alpha, "aliases", "--view", "all").Items, key)
		if ev.Observations != 1 || record.Support != 1 || item == nil || item.Provenance.Support != 1 {
			t.Errorf("aliases: observations=%d read=%d search=%+v", ev.Observations, record.Support, item)
		}
	}
}

func TestEvidenceRequiresMeasuredDigest(t *testing.T) {
	e := newEnv(t, nil)
	const path = "parser/cache.go"
	for _, kind := range []string{"file", "ast"} {
		for _, digest := range []string{"unverified", strings.Repeat("a", 64)} {
			in := contract.ClaimInput{Kind: "observation", Title: "Claimed bytes", Support: []contract.Ref{{Kind: kind, Path: path, SHA256: digest}}}
			if r := e.cli(e.alpha, capture(t, in), "capture"); r.errCode() != contract.CodeInvalid {
				if r.OK {
					var saved contract.CaptureResult
					r.into(t, &saved)
					t.Errorf("%s %q accepted, observations=%d", kind, digest, readEvidence(t, e, saved.IDs[0]).Observations)
				} else {
					t.Errorf("%s %q: %s", kind, digest, r.Raw)
				}
			}
		}
	}
	digest := sha(t, filepath.Join(e.alpha, path))
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Measured bytes", Support: []contract.Ref{{Kind: "file", Path: path, SHA256: digest}}})[0]
	if got := readEvidence(t, e, id); got.Observations != 1 {
		t.Fatalf("measured support: %+v", got)
	}
	writeFile(t, filepath.Join(e.alpha, path), "changed")
	if got := readEvidence(t, e, id); got.Observations != 1 || got.Checks[0].Outcome != "mismatch" {
		t.Fatalf("historical support: %+v", got)
	}
}

func TestTabulaEvidenceCompleteness(t *testing.T) {
	bin := t.TempDir()
	output := filepath.Join(bin, "output.json")
	writeScript(t, filepath.Join(bin, "tabula"), "#!/bin/sh\ncat \"$ICHNORA_FAKE_TABULA\"\n")
	t.Setenv("ICHNORA_FAKE_TABULA", output)
	e := newEnv(t, func(c *config.Config) { c.Tools.Tabula = filepath.Join(bin, "tabula") })
	ref := contract.Ref{Kind: "tabula", Card: ".tabula/ENTRY.md", Section: "cache", Path: "parser/cache.go", Fingerprint: "f1"}
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Cache card", Depends: []contract.Ref{ref}})[0]
	const section = `{"card":".tabula/ENTRY.md","id":"cache","section_fingerprint":"f1","freshness":"current"}`
	const valid = `{"status":"ok","unknown_paths":[],"sections":[` + section + `],"omitted":[]}`
	for _, tc := range []struct{ name, output, want string }{
		{"current", valid, "current"},
		{"unrelated omission", strings.Replace(valid, `"omitted":[]`, `"omitted":[{"id":"other"}]`, 1), "current"},
		{"ambiguous omission", strings.Replace(valid, `"omitted":[]`, `"omitted":[{"id":"cache"}]`, 1), "unknown"},
		{"missing coverage", strings.Replace(valid, `,"omitted":[]`, "", 1), "unknown"},
		{"stale", strings.Replace(valid, "current", "stale", 1), "stale"},
		{"changed", strings.Replace(valid, "f1", "f2", 1), "stale"},
		{"missing freshness", strings.Replace(valid, `,"freshness":"current"`, "", 1), "unknown"},
		{"unknown freshness", strings.Replace(valid, "current", "unknown", 1), "unknown"},
		{"wrong card", strings.Replace(valid, "ENTRY", "OTHER", 1), "stale"},
		{"not successful", strings.Replace(valid, `"ok"`, `"error"`, 1), "unknown"},
		{"ambiguous", strings.Replace(valid, section, section+","+section, 1), "unknown"},
		{"duplicate freshness", strings.Replace(valid, `"freshness":"current"`, `"freshness":"stale","freshness":"current"`, 1), "unknown"},
		{"duplicate status", strings.Replace(valid, `"status":"ok"`, `"status":"error","Status":"ok"`, 1), "unknown"},
		{"missing list", `{"status":"ok"}`, "unknown"},
		{"no coverage", `{"status":"ok","sections":[]}`, "unknown"},
		{"omitted", `{"status":"ok","unknown_paths":[],"sections":[],"omitted":[{"id":"cache","reason":"byte budget"}]}`, "unknown"},
		{"complete absence", `{"status":"ok","unknown_paths":[],"sections":[],"omitted":[]}`, "stale"},
		{"unknown path", `{"status":"no_matches","unknown_paths":["parser/cache.go"],"sections":[],"omitted":[]}`, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			writeFile(t, output, tc.output)
			ev := readEvidence(t, e, id)
			wantOutcome := map[string]string{"current": "match", "unknown": "unknown", "stale": "mismatch"}[tc.want]
			if ev.Applicability != tc.want || len(ev.Checks) != 1 || ev.Checks[0].Outcome != wantOutcome {
				t.Errorf("wanted %s, got %s (%s)", tc.want, ev.Applicability, ev.ReasonCode)
			}
		})
	}
}

// A stored root without a measurement only matters for kinds whose digest a
// caller could assert. Each kind is the claim's only support.
func TestUnmeasuredSupportIsNotAnObservation(t *testing.T) {
	e := newEnv(t, nil)
	writeFile(t, filepath.Join(e.alpha, "check.json"), `{"collisions":0}`)
	e.must(e.alpha, "", "sim", "propose", "cache", "digest-v1", "--cause", "short keys", "--change", "add the digest",
		"--prediction", "no collisions", "--context", "synthetic suite")
	e.must(e.alpha, "", "sim", "observe", "cache", "digest-v1", "--outcome", "0 collisions", "--evidence", "check.json")
	depends := []contract.Ref{{Kind: "revision", Value: "current"}}
	for _, tc := range []struct {
		ref              contract.Ref
		observations     int
		measured, stored string
	}{
		{contract.Ref{Kind: "file", Path: "parser/cache.go"}, 0, "match file_digest_matched", "not_checked caller_assertion"},
		{contract.Ref{Kind: "ast", Path: "parser/cache.go", Symbol: "Key"}, 0, "match file_digest_matched", "not_checked caller_assertion"},
		{contract.Ref{Kind: "json_field", Path: "check.json", Field: "collisions", Value: "0"}, 1, "match field_matched", "match field_matched"},
		{contract.Ref{Kind: "attempt", Ref: "cache/digest-v1"}, 1, "not_checked historical_attempt", "not_checked historical_attempt"},
	} {
		t.Run(tc.ref.Kind, func(t *testing.T) {
			check := func(id string, observations int, want string) {
				t.Helper()
				got := readEvidence(t, e, id)
				if got.Observations != observations || got.Applicability != "current" {
					t.Errorf("%s: observations=%d, want %d, applicability=%s", id, got.Observations, observations, got.Applicability)
				}
				var support []string
				for _, c := range got.Checks {
					if c.Role == "support" && c.Kind == tc.ref.Kind {
						support = append(support, c.Outcome+" "+c.ReasonCode)
					}
				}
				if len(support) != 1 || support[0] != want {
					t.Errorf("%s: support checks %v, want %s", id, support, want)
				}
			}
			input := contract.ClaimInput{Kind: "observation", Title: "Measured " + tc.ref.Kind, Support: []contract.Ref{tc.ref}, Depends: depends}
			check(e.captureIDs(e.alpha, input)[0], 1, tc.measured)

			input.Title = "Stored " + tc.ref.Kind
			stored := e.captureIDs(e.alpha, input)[0]
			e.execStoredFixture("UPDATE refs SET root='file:'||ref||'@asserted' WHERE claim_id=? AND role='support'", stored)
			check(stored, tc.observations, tc.stored)

			inherited := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "summary", Title: "Inherited " + tc.ref.Kind, DerivedFrom: []string{stored}, Depends: depends})[0]
			if got := readEvidence(t, e, inherited); got.Observations != tc.observations {
				t.Errorf("inherited observations=%d, want %d", got.Observations, tc.observations)
			}

			title := "Repeated " + tc.ref.Kind
			repeated := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "summary", Title: title, DerivedFrom: []string{stored}, Support: input.Support, Depends: depends})[0]
			if item := find(e.search(e.alpha, title, "--view", "all").Items, repeated); item == nil || item.Provenance.Support != 1 {
				t.Errorf("one source cited by old and new claims should count once: %+v", item)
			}
		})
	}
}

func TestRevisionWorktreeAndMalformedMetadata(t *testing.T) {
	e := newEnv(t, nil)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Git check", Depends: []contract.Ref{{Kind: "revision"}}})[0]
	linked := filepath.Join(e.ws, "linked")
	linkedCheckout(t, e.alpha, linked)
	// Local branches are shared. A stale copy under the worktree admin
	// directory must not shadow the main checkout's branch.
	writeFile(t, filepath.Join(e.alpha, ".git", "worktrees", "linked", "refs", "heads", "main"), strings.Repeat("b", 40)+"\n")
	var ev contract.EvidenceResult
	e.must(linked, "", "evidence", id).into(t, &ev)
	if ev.Applicability != "current" || ev.Checks[0].Calling == nil || ev.Checks[0].Calling.Outcome != "match" {
		t.Fatalf("shared branch: %+v", ev)
	}
	gitdir := filepath.Join(e.alpha, ".git")
	writeFile(t, filepath.Join(gitdir, "HEAD"), strings.Repeat("a", 40)+"\n")
	if got := readEvidence(t, e, id); got.Applicability != "current" {
		t.Fatal("valid detached HEAD", got)
	}
	for _, head := range []string{"", strings.Repeat("0", 40), strings.Repeat("z", 40), "abc123", "ref: refs/heads/../main"} {
		writeFile(t, filepath.Join(gitdir, "HEAD"), head+"\n")
		if got := readEvidence(t, e, id); got.Applicability != "unknown" {
			t.Errorf("invalid HEAD %q: %+v", head, got)
		}
	}
	writeFile(t, filepath.Join(gitdir, "HEAD"), "ref: refs/heads/main\n")
	if err := os.Mkdir(filepath.Join(gitdir, "commondir"), 0755); err != nil {
		t.Fatal(err)
	}
	if got := readEvidence(t, e, id); got.Applicability != "unknown" {
		t.Fatalf("invalid common directory: %+v", got)
	}
}

func TestOptionalToolsAndUnverifiedClaimsInStatus(t *testing.T) {
	e := newEnv(t, nil)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Pending documentation", Depends: []contract.Ref{{Kind: "tabula", Card: ".tabula/ENTRY.md", Section: "cache", Path: "parser/cache.go", Fingerprint: "f1"}}})[0]
	var status struct {
		Tools  map[string]bool `json:"evidence_tools"`
		Gaps   []string
		Counts map[string]int
	}
	e.must(e.alpha, "", "status").into(t, &status)
	if len(status.Tools) != 3 || len(status.Gaps) > 0 {
		t.Fatalf("unconfigured tools: %+v", status)
	}
	for name, enabled := range status.Tools {
		if enabled {
			t.Errorf("%s unexpectedly enabled", name)
		}
	}
	if status.Counts["claims_active"] != 1 || status.Counts["claims_working"] != 0 {
		t.Fatalf("status cannot establish applicability: %+v", status)
	}
	if got := readEvidence(t, e, id); got.Applicability != "unknown" {
		t.Fatalf("missing adapter: %+v", got)
	}
	if got := e.search(e.alpha, "Pending"); got.Totals.Working != 0 {
		t.Fatalf("unverified decision promoted: %+v", got)
	}
}

func TestArtifactCopiesAndAttemptsAreOneObservation(t *testing.T) {
	e := newEnv(t, nil)
	writeFile(t, filepath.Join(e.alpha, "a.txt"), "same bytes")
	writeFile(t, filepath.Join(e.alpha, "b.txt"), "same bytes")
	e.must(e.alpha, "", "sim", "propose", "task", "one", "--cause", "timeout", "--change", "limit", "--prediction", "done", "--context", "synthetic")
	e.must(e.alpha, "", "sim", "observe", "task", "one", "--outcome", "done", "--evidence", "./a.txt")
	in := contract.ClaimInput{Kind: "decision", Title: "One observation", Support: []contract.Ref{{Kind: "file", Path: "b.txt"}, {Kind: "attempt", Ref: "task/one"}}}
	id := e.captureIDs(e.alpha, in)[0]
	if got := readEvidence(t, e, id); got.Observations != 1 || len(got.Checks) != 2 {
		t.Fatalf("copied bytes: %+v", got)
	}
	writeFile(t, filepath.Join(e.alpha, "b.txt"), "different bytes")
	id = e.captureIDs(e.alpha, in)[0]
	if got := readEvidence(t, e, id); got.Observations != 2 {
		t.Fatalf("distinct measurements: %+v", got)
	}
}

// The stand-in schedules a source edit after the derivative's file check
// but before its premise is checked. Neither version satisfies both.
func TestDerivedClaimCannotCombineFileVersions(t *testing.T) {
	tool := filepath.Join(t.TempDir(), "tabula")
	writeScript(t, tool, `#!/bin/sh
set -eu
printf '%s' '{"port":90}' > "$2/config.json"
printf '%s' '{"status":"ok","unknown_paths":[],"omitted":[],"sections":[{"id":"cache","card":".tabula/ENTRY.md","section_fingerprint":"f1","freshness":"current"}]}'
`)
	e := newEnv(t, func(cfg *config.Config) { cfg.Tools.Tabula = tool })
	path := filepath.Join(e.alpha, "config.json")
	writeFile(t, path, `{"port":90}`)
	field := contract.Ref{Kind: "json_field", Path: "config.json", Field: "port", Value: "90"}
	premise := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Port 90", Depends: []contract.Ref{field}})[0]
	writeFile(t, path, `{"port":80}`)
	derived := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Combined configuration", DerivedFrom: []string{premise},
		Depends: []contract.Ref{{Kind: "file", Path: "config.json"}, {Kind: "tabula", Card: ".tabula/ENTRY.md", Section: "cache", Fingerprint: "f1", Path: "parser/cache.go"}}})[0]
	got := readEvidence(t, e, derived)
	if got.Applicability != "unknown" || got.ReasonCode != "premise_unknown" {
		t.Fatalf("mixed versions: %s (%s)", got.Applicability, got.ReasonCode)
	}
	if current := readEvidence(t, e, premise); current.Applicability != "current" {
		t.Fatal("writer did not install the second version")
	}
	writeFile(t, path, `{"port":80}`)
	if hit := find(e.search(e.alpha, "Combined configuration").Items, derived); hit == nil || hit.Group != "lead" || hit.Applicability != "unknown" {
		t.Fatalf("retrieval promoted mixed versions: %+v", hit)
	}
}

func TestMeasuredDigestMustMatchStoredDetail(t *testing.T) {
	e := newEnv(t, nil)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Stored measurement", Support: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}}})[0]
	e.execStoredFixture("UPDATE refs SET detail=json_set(detail,'$.sha256',?) WHERE claim_id=?", strings.Repeat("a", 64), id)
	for _, args := range [][]string{{"evidence", id}, {"read", id}, {"search", "Stored measurement"}} {
		if r := e.cli(e.alpha, "", args...); r.errCode() != contract.CodeInvalidStored {
			t.Errorf("%v returned %s", args, r.Raw)
		}
	}
}

func TestAmbiguousCaptureJSON(t *testing.T) {
	e := newEnv(t, nil)
	cs := stdioClient(t, e.alpha)
	cl := server.Client{Socket: e.cfg.AgentSocket}
	for _, deps := range []string{
		`"depends":[{"kind":"file","path":"missing"}],"depends":[{"kind":"file","path":"parser/cache.go"}]`,
		`"depends":[{"kind":"file","p\u0061th":"missing","path":"parser/cache.go"}]`,
		`"depends":[{"kind":"file","Path":"missing","path":"parser/cache.go"}]`,
	} {
		raw := json.RawMessage(`{"claims":[{"kind":"decision","title":"Ambiguous",` + deps + `}]}`)
		if r := e.cli(e.alpha, string(raw), "capture"); r.errCode() != contract.CodeInvalid {
			t.Errorf("CLI accepted %s: %s", deps, r.Raw)
		}
		if _, err := cl.Call(t.Context(), "capture", raw); err == nil || err.Code != contract.CodeInvalid {
			t.Errorf("service accepted %s: %v", deps, err)
		}
		r, err := cs.CallTool(t.Context(), &mcp.CallToolParams{Name: "memory_capture", Arguments: raw})
		if err != nil || !r.IsError {
			t.Errorf("MCP accepted %s: %v %v", deps, r, err)
		}
	}
	if got := e.search(e.alpha, "--view", "all"); len(got.Items) != 0 {
		t.Fatalf("unintended writes: %d", len(got.Items))
	}
}
