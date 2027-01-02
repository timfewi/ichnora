package integration

import (
	"bytes"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/service"
)

func TestDecisionHistoryRestoreAndErasure(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	e.must(e.alpha, "", "sim", "propose", "cache", "one", "--cause", "old state", "--change", "retry", "--prediction", "probe passes", "--context", "synthetic")
	e.must(e.alpha, "", "sim", "observe", "cache", "one", "--outcome", "probe failed", "--evidence", "parser/cache.go")
	var task contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Review").into(t, &task)
	a := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Original rule", TaskID: task.Task.ID, Rationale: "probe failed", Alternatives: []string{"retry"}, Consequences: []string{"extra check"}, ExpiresAt: futureExpiry(), Support: []contract.Ref{{Kind: "attempt", Ref: "cache/one"}}})[0]
	e.must(e.alpha, "", "update", a, "--status", "disputed", "--reason", "incomplete inputs", "--expected-revision", "1")
	b := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Second rule", Supersedes: []string{a}, ExpiresAt: futureExpiry()})[0]
	e.must(e.alpha, "", "update", b, "--status", "invalidated", "--reason", "private correction", "--request-id", "invalidate")
	history := func(id string) contract.TimelineResult {
		t.Helper()
		var timeline contract.TimelineResult
		e.must(e.alpha, "", "timeline", id).into(t, &timeline)
		return timeline
	}
	before := history(a)
	if !before.Complete || !before.HistoryComplete || before.Total != 5 || before.Verification != "unknown" {
		t.Fatalf("history: %+v", before)
	}
	for i, entry := range before.Entries {
		if entry.ID != []string{a, a, b, a, b}[i] || entry.Action != []string{"created", "disputed", "created", "superseded", "invalidated"}[i] || entry.Revision != []int64{1, 2, 1, 3, 2}[i] {
			t.Fatalf("event %d: %+v", i, entry)
		}
		if i > 0 {
			prev := before.Entries[i-1]
			if prev.Sequence > entry.Sequence || prev.Sequence == entry.Sequence && prev.Position >= entry.Position {
				t.Fatal("non-monotone ordering")
			}
		}
	}
	original := before.Entries[0].Decision
	if len(original.Attempts) != 1 || original.Attempts[0].Outcome != "probe failed" || original.Attempts[0].Digest == "" || original.Rationale != "probe failed" || !slices.Equal(original.Alternatives, []string{"retry"}) || !slices.Equal(original.Consequences, []string{"extra check"}) || !slices.Equal(original.Replacements, []string{b}) || before.Entries[1].Reason != "incomplete inputs" || before.Entries[3].Previous != "disputed" || before.Entries[3].RelatedID != b || before.Entries[2].Sequence != before.Entries[3].Sequence {
		t.Fatalf("lost explanation: %+v", before)
	}
	backup := filepath.Join(e.root, "history.db")
	e.must(e.root, "", "backup", backup)
	e.stop()
	var stderr bytes.Buffer
	if code := service.Restore(e.cfgPath, backup, &bytes.Buffer{}, &stderr); code != 0 {
		t.Fatal(stderr.String())
	}
	e.start()
	var restored contract.TimelineResult
	recallMCP(t, t.Context(), stdioClient(t, e.alpha), "memory_timeline", map[string]any{"id": b}, &restored)
	if !reflect.DeepEqual(before.Entries, restored.Entries) {
		t.Fatalf("history changed: %+v", restored)
	}
	e.must(e.root, "", "share", a, "--to", beta)
	var grant struct{ ID string }
	e.must(e.root, "", "share", b, "--to", beta).into(t, &grant)
	var shared contract.TimelineResult
	raw := e.must(e.beta, "", "timeline", b)
	raw.into(t, &shared)
	if !shared.Shared || shared.HistoryComplete || len(shared.Entries) != 1 || strings.Contains(raw.Raw, "private correction") || strings.Contains(raw.Raw, a) {
		t.Fatalf("owner history leaked: %s", raw.Raw)
	}
	var page contract.SearchResult
	e.must(e.beta, "", "search", "rule", "--view", "all", "--limit", "1").into(t, &page)
	if page.NextCursor == "" {
		t.Fatal("no cursor")
	}
	e.must(e.root, "", "revoke", grant.ID)
	checkHidden := func() {
		t.Helper()
		for _, args := range [][]string{{"timeline", b}, {"evidence", b}} {
			if r := e.cli(e.beta, "", args...); r.errCode() != contract.CodeNotFound {
				t.Fatalf("revealed held ID: %s", r.Raw)
			}
		}
		for _, args := range [][]string{{"read", a}, {"timeline", a}, {"search", "rule", "--view", "all"}, {"evidence", a}} {
			r := e.must(e.beta, "", args...)
			if strings.Contains(r.Raw, b) || strings.Contains(r.Raw, task.Task.ID) || strings.Contains(r.Raw, "private correction") || strings.Contains(r.Raw, "cache/one") {
				t.Fatalf("leaked via %v: %s", args, r.Raw)
			}
		}
		if r := e.cli(e.beta, "", "search", "rule", "--view", "all", "--limit", "1", "--cursor", page.NextCursor); r.errCode() != contract.CodeCursorExpired {
			t.Fatal("old cursor survived")
		}
	}
	checkHidden()
	e.must(e.alpha, "", "update", b, "--status", "invalidated", "--reason", "no longer retained", "--request-id", "remove")
	erased := deleteClaim(t, e, b)
	if erased.Counts["claim_changes"] != 3 || erased.Counts["write_receipts"] != 1 || erased.Counts["related_claims"] != 1 {
		t.Fatalf("erasure coverage: %+v", erased)
	}
	checkHidden()
	after := history(a)
	if after.HistoryComplete || after.Entries[len(after.Entries)-1].Status != "superseded" || after.Entries[len(after.Entries)-1].Action != "history_pruned" {
		t.Fatalf("replacement deletion resurrected A: %+v", after)
	}
	for _, args := range [][]string{{"read", a}, {"timeline", a}, {"resume", task.Task.ID}, {"search", "rule", "--view", "all"}} {
		if r := e.must(e.alpha, "", args...); strings.Contains(r.Raw, b) {
			t.Fatalf("retained erased ID: %s", r.Raw)
		}
	}
	if r := e.search(e.alpha, "rule"); r.Totals.Working != 0 {
		t.Fatal("survivor became current")
	}
}

func TestTimelineProgressAndTaskTransitions(t *testing.T) {
	e := newEnv(t, nil)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Title: "Large record", Kind: "decision", Rationale: strings.Repeat("ü", 1500)})[0]
	e.must(e.alpha, "", "update", id, "--status", "disputed", "--reason", "revisit")
	var small contract.TimelineResult
	e.must(e.alpha, "", "timeline", id, "--limit", "1", "--max-bytes", "1024").into(t, &small)
	if small.Complete || small.NextCursor != "" || small.MinBytes <= 1024 || small.OmittedBudget != 1 {
		t.Fatalf("no progress: %+v", small)
	}
	var page contract.TimelineResult
	e.must(e.alpha, "", "timeline", id, "--limit", "1", "--max-bytes", strconv.Itoa(small.MinBytes)).into(t, &page)
	if len(page.Entries) != 1 || page.NextCursor == "" {
		t.Fatalf("retry: %+v", page)
	}
	var last contract.TimelineResult
	e.must(e.alpha, "", "timeline", id, "--limit", "1", "--cursor", page.NextCursor).into(t, &last)
	if !last.Complete || len(last.Entries) != 1 || last.Entries[0].Revision != 2 {
		t.Fatalf("final page: %+v", last)
	}
	var task contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Review").into(t, &task)
	e.must(e.alpha, "", "task", "transition", task.Task.ID, "--expected-revision", "1", "--to", "blocked", "--reason", "review gate")
	var history contract.TimelineResult
	e.must(e.alpha, "", "timeline", task.Task.ID).into(t, &history)
	if !history.HistoryComplete || len(history.Entries) != 2 || history.Entries[0].RelatedID != task.CheckpointID || history.Entries[1].Previous != "active" || history.Entries[1].Status != "blocked" || history.Entries[1].Reason != "review gate" {
		t.Fatalf("task timeline %+v", history)
	}
}

func TestHistoryOfVisiblePremises(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	source := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Original", ExpiresAt: futureExpiry()})[0]
	var grant struct{ ID string }
	e.must(e.root, "", "share", source, "--to", beta).into(t, &grant)
	derived := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Derived", Rationale: "uses " + source, DerivedFrom: []string{source}, ExpiresAt: futureExpiry()})[0]
	inspect := func(dir, id string) contract.TimelineResult {
		t.Helper()
		var h contract.TimelineResult
		e.must(dir, "", "timeline", id).into(t, &h)
		return h
	}
	other := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Local conflict", Contradicts: []string{source, derived}})[0]
	if h := inspect(e.alpha, source); h.Total != 1 || len(h.Entries[0].Decision.Conflicts) != 0 {
		t.Fatal("local contradiction touched owner")
	}
	if h := inspect(e.beta, derived); h.Total != 2 || h.Entries[1].Action != "contradicted" || h.Entries[1].RelatedID != other {
		t.Fatalf("missing contradiction: %+v", h)
	}
	e.must(e.root, "", "revoke", grant.ID)
	hidden := inspect(e.beta, derived)
	if hidden.Total != 3 || hidden.Entries[2].Action != "support_lost" || strings.Contains(hidden.Entries[0].Decision.Rationale, source) {
		t.Fatalf("hidden premise exposed: %+v", hidden)
	}
	e.must(e.root, "", "share", source, "--to", beta).into(t, &grant)
	if h := inspect(e.beta, derived); h.Total != 4 || h.Entries[3].Action != "support_restored" {
		t.Fatalf("missing support recovery: %+v", h)
	}
	e.must(e.root, "", "revoke", grant.ID)
	before := inspect(e.beta, derived)
	e.must(e.alpha, "", "update", source, "--status", "invalidated", "--reason", "no longer supported")
	if after := inspect(e.beta, derived); !reflect.DeepEqual(before.Entries, after.Entries) {
		t.Fatal("activity on hidden source exposed")
	}
}

func TestTemporalFiltersAcrossClientsAndGrants(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	from := "2026-03-01T00:00:00Z"
	until := "2026-03-10T00:00:00Z"
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Port 8080", ValidFrom: from, ExpiresAt: until, ReviewDueAt: "2026-03-05T00:00:00Z"})[0]
	cs := stdioClient(t, e.alpha)
	for _, tc := range []struct {
		valid string
		count int
	}{{from, 1}, {until, 0}} {
		var cli, rpc contract.TimelineResult
		e.must(e.alpha, "", "timeline", id, "--known-at", "2099-01-01T00:00:00Z", "--valid-at", tc.valid).into(t, &cli)
		recallMCP(t, t.Context(), cs, "memory_timeline", contract.TimelineRequest{ID: id, KnownAt: "2099-01-01T00:00:00Z", ValidAt: tc.valid}, &rpc)
		if !reflect.DeepEqual(cli.Assertions, rpc.Assertions) || len(cli.Assertions) != tc.count || rpc.Verification != "unknown" {
			t.Fatalf("boundary: %+v %+v", cli, rpc)
		}
	}
	var grant struct{ ID string }
	e.must(e.root, "", "share", id, "--to", beta).into(t, &grant)
	if r := e.cli(e.beta, "", "timeline", id, "--valid-at", from); r.errCode() != contract.CodeOutOfScope {
		t.Fatal("shared historical query revealed data")
	}
	local := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Another port", ValidFrom: from, Contradicts: []string{id}})[0]
	check := func(want bool) {
		t.Helper()
		var r contract.TimelineResult
		out := e.must(e.beta, "", "timeline", local, "--known-at", "2099-01-01T00:00:00Z", "--valid-at", from)
		out.into(t, &r)
		if len(r.Assertions) != 1 || r.Assertions[0].Conflict != want || want && r.HistoryComplete || !want && strings.Contains(out.Raw, id) {
			t.Errorf("shared opponent visibility: %+v", r)
		}
	}
	check(true)
	// The recipient cannot query past states from the foreign journal.
	e.must(e.alpha, "", "update", id, "--status", "invalidated", "--reason", "private correction")
	check(true)
	e.must(e.root, "", "revoke", grant.ID)
	check(false)
	if r := e.cli(e.beta, "", "timeline", id, "--known-at", until, "--valid-at", from); r.errCode() != contract.CodeNotFound {
		t.Fatal("past query bypassed current grant")
	}
}

func TestSharedRootsAndRevokedProjections(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	_, event, turn := e.seedStoredTurn(alpha, "other", "", "private source")
	shared := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Queue policy", Support: []contract.Ref{{Kind: "event", Ref: event}, {Kind: "turn", Ref: turn}}})[0]
	var grant struct{ ID string }
	e.must(e.root, "", "share", shared, "--to", beta).into(t, &grant)
	local := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Local policy", Rationale: "chosen using " + shared, DerivedFrom: []string{shared}, ExpiresAt: futureExpiry()})[0]
	for _, id := range []string{shared, local} {
		var evidence contract.EvidenceResult
		e.must(e.beta, "", "evidence", id).into(t, &evidence)
		if evidence.Observations != 0 {
			t.Errorf("private observations counted for %s", id)
		}
	}
	page := e.search(e.beta, "policy", "--view", "all")
	if len(page.Items) != 2 || find(page.Items, shared).Provenance.Support != 1 || find(page.Items, local).Provenance.Support != 2 {
		t.Error("count includes hidden support")
	}
	cp := contract.Checkpoint{Decisions: []string{shared}, Verification: []contract.Verification{{Check: "verify " + shared, Outcome: "passed"}}}
	var task contract.TaskResult
	e.must(e.beta, checkpointJSON(t, cp), "task", "create", "--title", "Queue "+shared, "--checkpoint-stdin").into(t, &task)
	e.must(e.root, "", "revoke", grant.ID)
	for _, args := range [][]string{{"task", "list"}, {"resume", task.Task.ID}, {"read", task.Task.ID}, {"read", task.CheckpointID}, {"context", "--task", task.Task.ID}} {
		if got := e.must(e.beta, "", args...); strings.Contains(got.Raw, shared) {
			t.Errorf("hidden ID via %v", args)
		}
	}
	before := e.must(e.beta, "", "read", local)
	history := e.must(e.beta, "", "timeline", local)
	for _, term := range []string{shared, strings.TrimPrefix(shared, "clm_")} {
		if got := e.search(e.beta, term, "--view", "all"); len(got.Items) != 0 {
			t.Errorf("search matched a withheld ID via %q", term)
		}
	}
	if got := e.search(e.beta, "policy "+shared, "--view", "all"); len(got.Items) != 1 || got.Items[0].ID != local {
		t.Error("visible words lost from a mixed query")
	}
	e.must(e.alpha, "", "update", shared, "--status", "invalidated", "--reason", "private update")
	if after := e.must(e.beta, "", "read", local); !bytes.Equal(before.Result, after.Result) {
		t.Errorf("hidden edit changed projection: %s vs %s", before.Result, after.Result)
	}
	deleted := deleteClaim(t, e, shared)
	if len(deleted.Dependants) != 0 || deleted.Counts["related_claims"] != 0 {
		t.Error("a hidden source still affected the recipient")
	}
	if after := e.must(e.beta, "", "read", local); !bytes.Equal(before.Result, after.Result) {
		t.Error("hidden deletion changed the local decision")
	}
	if after := e.must(e.beta, "", "timeline", local); !bytes.Equal(history.Result, after.Result) {
		t.Error("hidden deletion changed the local timeline")
	}
}

func TestWithheldIdentifiersInSurvivingSources(t *testing.T) {
	e := newEnv(t, nil)
	owner := e.enroll(e.alpha)
	target := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Original"})[0]
	_, event, turn := e.seedStoredTurn(owner, "local", "", "Prüfung "+target+" bestätigt")
	path := "parser/" + target + ".go"
	writeFile(t, filepath.Join(e.alpha, path), "synthetic")
	e.must(e.alpha, "", "sim", "propose", target, "test", "--cause", target, "--change", "retry", "--prediction", "verify "+target, "--context", "synthetic")
	e.must(e.alpha, "", "sim", "observe", target, "test", "--outcome", "failed "+target, "--evidence", path)
	left := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Survivor", Support: []contract.Ref{
		{Kind: "event", Ref: event}, {Kind: "turn", Ref: turn}, {Kind: "attempt", Ref: target + "/test"}, {Kind: "external", Locator: "note " + target},
	}})[0]
	if got := e.search(e.alpha, target, "--view", "all"); len(got.Items) != 1 || got.Items[0].ID != turn {
		t.Fatal("authorized turn not found before deletion")
	}
	deleteClaim(t, e, target)
	for _, args := range [][]string{{"read", left, event, turn}, {"timeline", left}, {"sim", "history", target}, {"evidence", left}, {"search", "prufung", "--view", "all"}} {
		if got := e.must(e.alpha, "", args...); strings.Contains(got.Raw, target) || !strings.Contains(got.Raw, "[unavailable]") {
			t.Errorf("unsafe or empty projection for %v", args)
		}
	}
	if got := e.search(e.alpha, target, "--view", "all"); len(got.Items) > 0 {
		t.Fatal("hidden match via stored turn")
	}
	if got := e.search(e.alpha, target+" prufung", "--view", "all"); len(got.Items) != 1 || got.Items[0].ID != turn {
		t.Fatal("visible diacritic-insensitive FTS match lost")
	}
}

func TestHistoryOfConflictResolutionAndEnrollment(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	var task contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Review").into(t, &task)
	a := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Queue policy", TaskID: task.Task.ID})[0]
	b := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Other policy", Contradicts: []string{a}})[0]
	var before, after contract.ChangesResult
	e.must(e.alpha, "", "changes", task.Task.ID).into(t, &before)
	e.must(e.alpha, "", "update", b, "--status", "invalidated", "--reason", "wrong team")
	e.must(e.alpha, "", "changes", task.Task.ID, "--sync-token", before.SyncToken).into(t, &after)
	if len(after.Changes) != 1 || after.Changes[0].ID != a || after.Changes[0].Action != "conflict_resolved" || after.Changes[0].Revision != 3 {
		t.Fatalf("resolution missing from task changes: %+v", after)
	}
	e.must(e.root, "", "share", a, "--to", beta)
	derived := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Derived", DerivedFrom: []string{a}})[0]
	e.must(e.root, "", "withdraw", alpha)
	e.enroll(e.alpha)
	var history contract.TimelineResult
	e.must(e.beta, "", "timeline", derived).into(t, &history)
	if len(history.Entries) != 3 || history.Entries[1].Action != "support_lost" || history.Entries[2].Action != "support_restored" {
		t.Fatalf("enrollment changes missing: %+v", history)
	}
}

func TestChangesFollowIndirectConflict(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	e.enroll(e.beta)
	premise := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Warehouse exceptions"})[0]
	var grant struct{ ID string }
	e.must(e.root, "", "share", premise, "--to", alpha).into(t, &grant)
	var task contract.TaskResult
	e.must(e.alpha, "", "task", "create", "--title", "Review dispatch").into(t, &task)
	a := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Dispatch", TaskID: task.Task.ID})[0]
	derived := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Downstream", DerivedFrom: []string{a}, TaskID: task.Task.ID})[0]
	opponent := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Exception", DerivedFrom: []string{premise}, Contradicts: []string{a}})[0]
	for i, action := range []string{"conflict_resolved", "contradicted"} {
		if i == 0 {
			e.must(e.root, "", "revoke", grant.ID)
		} else {
			e.must(e.root, "", "share", premise, "--to", alpha)
		}
		var proof contract.EvidenceResult
		e.must(e.alpha, "", "evidence", a).into(t, &proof)
		if proof.ConflictCount != i || len(proof.ConflictsWith) != i || (i == 1 && proof.ConflictsWith[0] != opponent) {
			t.Fatalf("current evidence: %+v", proof)
		}
		var changes contract.ChangesResult
		e.must(e.alpha, "", "changes", task.Task.ID).into(t, &changes)
		if !changes.Complete || len(changes.Changes) != 7+2*i {
			t.Fatalf("unexpected change count after %s: %+v", action, changes)
		}
		last := changes.Changes[len(changes.Changes)-2:]
		if last[0].ID != a || last[0].Action != action || last[1].ID != derived || last[1].Action != "premise_changed" ||
			last[0].Sequence != last[1].Sequence || last[0].Revision != proof.Revision || last[1].Revision != int64(3+i) {
			t.Errorf("missing %s and downstream notification: %+v", action, changes.Changes)
		}
	}
}

func TestUpdateAcknowledgesFinalRevision(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	id := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Assumption"})[0]
	e.captureIDs(e.alpha, contract.ClaimInput{Kind: "observation", Title: "Counterexample", DerivedFrom: []string{id}, Contradicts: []string{id}})
	args := []string{"update", id, "--status", "disputed", "--reason", "check premise", "--request-id", "challenge", "--expected-revision", "2"}
	var update, replay contract.UpdateResult
	e.must(e.alpha, "", args...).into(t, &update)
	e.must(e.alpha, "", args...).into(t, &replay)
	var proof contract.EvidenceResult
	e.must(e.alpha, "", "evidence", id).into(t, &proof)
	if proof.Revision != 4 || update.Revision != proof.Revision || !replay.Replayed || replay.Revision != proof.Revision {
		t.Fatalf("revision after dispute and indirect resolution: current=%d ack=%d replay=%d", proof.Revision, update.Revision, replay.Revision)
	}
	e.must(e.root, "", "backup", filepath.Join(e.root, "conflict.db"))
}

func TestBatchConflictBeforeReplacement(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	a := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Original"})[0]
	ids := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "observation", Title: "Counterexample", DerivedFrom: []string{a}, Contradicts: []string{a}},
		contract.ClaimInput{Kind: "decision", Title: "Replacement", Supersedes: []string{a}})
	var proof contract.EvidenceResult
	e.must(e.alpha, "", "evidence", ids[0]).into(t, &proof)
	if proof.Status != "unsupported" || proof.Revision < 2 {
		t.Fatalf("unexpected batch result: %+v", proof)
	}
	e.must(e.root, "", "backup", filepath.Join(e.root, "batch.db"))
}

func TestCheckpointAfterDecisionLoss(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	shared := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Shared"})[0]
	var grant struct{ ID string }
	e.must(e.root, "", "share", shared, "--to", beta).into(t, &grant)
	local := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Local"})[0]
	keep := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Keep"})[0]
	var task contract.TaskResult
	cp := contract.Checkpoint{Decisions: []string{shared, local, keep}}
	e.must(e.beta, checkpointJSON(t, cp), "task", "create", "--title", "Review", "--checkpoint-stdin").into(t, &task)
	e.must(e.root, "", "revoke", grant.ID)
	deleteClaim(t, e, local)
	args := []string{"task", "checkpoint", task.Task.ID, "--expected-revision", "1", "--checkpoint-stdin"}
	for _, id := range []string{shared, local} {
		if got := e.cli(e.beta, checkpointJSON(t, contract.Checkpoint{Decisions: []string{id}}), args...); got.errCode() != contract.CodeOutOfScope {
			t.Fatalf("explicit inaccessible decision: %s", got.Raw)
		}
	}
	e.must(e.beta, `{"next_action":"continue"}`, args...)
	e.must(e.root, "", "share", shared, "--to", beta)
	if got := e.must(e.beta, "", "read", task.Task.ID); strings.Contains(got.Raw, shared) || !strings.Contains(got.Raw, keep) || !strings.Contains(got.Raw, "continue") {
		t.Fatalf("unexpected inheritance: %s", got.Raw)
	}
}

func TestPrunedHistoryBeforeDeletion(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	a := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Original", ValidFrom: "2025-01-01T00:00:00Z"})[0]
	b := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Replacement", Supersedes: []string{a}, ValidFrom: "2025-01-10T00:00:00Z"})[0]
	var before, after contract.TimelineResult
	e.must(e.alpha, "", "timeline", b, "--valid-at", "2025-01-05T00:00:00Z").into(t, &before)
	if !before.HistoryComplete || len(before.Assertions) != 1 || before.Assertions[0].ID != a {
		t.Fatalf("missing predecessor: %+v", before)
	}
	deleteClaim(t, e, a)
	e.must(e.alpha, "", "timeline", b, "--known-at", before.KnownAt, "--valid-at", before.ValidAt).into(t, &after)
	if after.HistoryComplete || len(after.Assertions) != 0 || len(after.Entries) != 1 || after.Entries[0].Action != "created" {
		t.Fatalf("incorrect historical gap: %+v", after)
	}
}

func TestLocalConflictWithSharedPremise(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	a := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Shared", ExpiresAt: futureExpiry()})[0]
	e.must(e.root, "", "share", a, "--to", beta)
	var task contract.TaskResult
	e.must(e.beta, "", "task", "create", "--title", "Review").into(t, &task)
	d := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Derived", ExpiresAt: futureExpiry(), TaskID: task.Task.ID, DerivedFrom: []string{a}})[0]
	var page contract.ChangesResult
	e.must(e.beta, "", "changes", task.Task.ID).into(t, &page)
	opponent := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Opposing", Contradicts: []string{a}})[0]
	for i, want := range []string{"unknown", "durable"} {
		if i == 1 {
			e.must(e.beta, "", "update", opponent, "--status", "invalidated", "--reason", "withdrawn")
		}
		var proof contract.EvidenceResult
		e.must(e.beta, "", "evidence", d).into(t, &proof)
		var next contract.ChangesResult
		e.must(e.beta, "", "changes", task.Task.ID, "--sync-token", page.SyncToken).into(t, &next)
		if proof.Applicability != want || proof.Revision != int64(i+2) || len(next.Changes) != 1 || next.Changes[0].ID != d || next.Changes[0].Revision != proof.Revision || next.Changes[0].Action != "premise_changed" {
			t.Fatalf("evidence %+v, changes %+v", proof, next)
		}
		page = next
	}
	var owner contract.TimelineResult
	e.must(e.alpha, "", "timeline", a).into(t, &owner)
	if len(owner.Entries) != 1 {
		t.Fatalf("owner journal changed: %+v", owner)
	}
}

// No checkpoint, stored turn or structured link preserves the source ID.
func TestClaimIDInRationaleAfterErasure(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	beta := e.enroll(e.beta)
	source := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Original"})[0]
	var grant struct{ ID string }
	e.must(e.root, "", "share", source, "--to", beta).into(t, &grant)
	local := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Survivor", Rationale: "Based on " + source})[0]
	check := func(stage string, visible bool) {
		t.Helper()
		for _, args := range [][]string{{"read", local}, {"timeline", local}} {
			got := e.must(e.beta, "", args...).Raw
			if strings.Contains(got, source) != visible || !visible && !strings.Contains(got, "[unavailable]") {
				t.Errorf("%s: wrong ID visibility in %s", stage, args[0])
			}
		}
		for _, term := range []string{source, strings.TrimPrefix(source, "clm_")} {
			got := e.search(e.beta, term, "--view", "all")
			if (find(got.Items, local) != nil) != visible {
				t.Errorf("%s: wrong search visibility for %q", stage, term)
			}
		}
		mixed := e.search(e.beta, "Survivor "+source, "--view", "all")
		if find(mixed.Items, local) == nil {
			t.Errorf("%s: lost visible match", stage)
		}
	}
	check("shared", true)
	e.must(e.root, "", "revoke", grant.ID)
	check("revoked", false)
	deleteClaim(t, e, source)
	check("deleted", false)
}

func TestForeignTextCannotChangeClaimProjection(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	e.enroll(e.beta)
	const token = "clm_1234567890abcdef12345678"
	local := e.captureIDs(e.beta, contract.ClaimInput{Kind: "note", Title: "Example", Body: "Compare clm_example with " + token})[0]
	check := func(stage string) {
		t.Helper()
		got := e.must(e.beta, "", "read", local).Raw
		if !strings.Contains(got, "Compare clm_example with [unavailable]") || strings.Contains(got, token) {
			t.Errorf("%s: incorrect placeholder or token visibility", stage)
		}
		if len(e.search(e.beta, token, "--view", "all").Items) != 0 {
			t.Errorf("%s: unexpected token match", stage)
		}
	}
	check("before")
	e.seedStoredTurn(alpha, "private", "", "Example "+token)
	check("after")
}
