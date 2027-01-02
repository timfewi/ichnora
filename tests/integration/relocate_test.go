package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/server"
)

func mapArgs(action, project string, extra []string, maps ...string) []string {
	args := []string{"relocate", action, project}
	for _, m := range maps {
		args = append(args, "--map", m)
	}
	return append(args, extra...)
}

func (e *testEnv) relocatePreview(project string, extra []string, maps ...string) core.Relocation {
	e.t.Helper()
	var out core.Relocation
	e.must(e.root, "", mapArgs("preview", project, extra, maps...)...).into(e.t, &out)
	return out
}

func (e *testEnv) relocate(project, flags string, maps ...string) core.Relocation {
	e.t.Helper()
	extra := strings.Fields(flags)
	preview := e.relocatePreview(project, extra, maps...)
	if preview.Confirm == "" || len(preview.Conflicts) != 0 {
		e.t.Fatalf("blocked preview: %+v", preview)
	}
	var out core.Relocation
	e.must(e.root, "", mapArgs("apply", project, append(extra, "--confirm", preview.Confirm), maps...)...).into(e.t, &out)
	if !out.Applied {
		e.t.Fatalf("not applied: %+v", out)
	}
	return out
}

func (e *testEnv) blocked(project string, extra []string, code string, maps ...string) core.Relocation {
	e.t.Helper()
	out := e.relocatePreview(project, extra, maps...)
	if out.Confirm != "" || !slices.ContainsFunc(out.Conflicts, func(c core.RelocationConflict) bool { return c.Code == code }) {
		e.t.Fatalf("expected conflict %s: %+v", code, out)
	}
	return out
}

func repairLink(t *testing.T, primary, checkout, name string) {
	t.Helper()
	admin := filepath.Join(primary, ".git", "worktrees", name)
	writeFile(t, filepath.Join(checkout, ".git"), "gitdir: "+admin+"\n")
	writeFile(t, filepath.Join(admin, "gitdir"), filepath.Join(checkout, ".git")+"\n")
}

// historyRows captures the complete content of every table that a move must preserve.
func (e *testEnv) historyRows() string {
	e.t.Helper()
	var out strings.Builder
	for _, table := range []string{"projects", "tasks", "checkpoints", "transitions", "claims", "claim_changes", "task_changes",
		"refs", "links", "shares", "sessions", "events", "turns", "write_receipts", "execution_state", "sim_attempts"} {
		db := e.openStored()
		rows, err := db.Query("SELECT * FROM " + table + " ORDER BY rowid")
		if err != nil {
			e.t.Fatal(err)
		}
		columns, _ := rows.Columns()
		for rows.Next() {
			values := make([]any, len(columns))
			for i := range values {
				values[i] = new(any)
			}
			if err := rows.Scan(values...); err != nil {
				e.t.Fatal(err)
			}
			data, _ := json.Marshal(values)
			out.WriteString(table + string(data) + "\n")
		}
		rows.Close()
		db.Close()
	}
	return out.String()
}

func TestRelocationMovesPrimaryAndLinkedWorktreesTogether(t *testing.T) {
	e := newEnv(t, quarantineOn)
	linked := filepath.Join(e.ws, "linked")
	linkedCheckout(t, e.alpha, linked)
	source, err := os.ReadFile(filepath.Join(e.alpha, "parser", "cache.go"))
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(linked, "parser", "cache.go"), string(source))
	primary, worktree, other := checkoutScope(t, e, e.alpha), checkoutScope(t, e, linked), checkoutScope(t, e, e.beta)
	ref := contract.Ref{Kind: "file", Path: "parser/cache.go"}
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Relocated cache decision", Depends: []contract.Ref{ref}, Support: []contract.Ref{ref}})[0]
	var share core.Share
	e.must(e.root, "", "share", claim, "--to", other.ProjectID).into(t, &share)
	var task contract.TaskResult
	checkpoint := `{"next_action":"Review the cache","decisions":["` + claim + `"],"working_set":{"step":"cache","required":[{"id":"cache","path":"parser/cache.go","start":1,"end":1,"fidelity":"exact"}]}}`
	e.must(linked, checkpoint, "task", "create", "--title", "Linked work", "--checkpoint-stdin").into(t, &task)
	e.must(e.alpha, "", "watch", "cache", "parser/cache.go")
	var jobs contract.JobsResult
	e.must(e.alpha, "", "jobs").into(t, &jobs)
	if jobs.Cursor == "" {
		t.Fatal("no jobs cursor to invalidate")
	}
	e.seedStoredTurn(primary.ProjectID, "moved", "", "Relocated source turn")
	revoked := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "note", Title: "Revoked statement"})[0]
	retry := []string{"update", revoked, "--status", "disputed", "--reason", "Synthetic review", "--request-id", "before-move"}
	var ended core.Share
	e.must(e.root, "", "share", revoked, "--to", other.ProjectID).into(t, &ended)
	e.must(e.root, "", "revoke", ended.ID)
	e.must(e.alpha, "", retry...)

	before := e.historyRows()
	movedPrimary, movedLinked := filepath.Join(e.ws, "group", "renamed"), filepath.Join(e.ws, "linked-renamed")
	if err := os.MkdirAll(filepath.Dir(movedPrimary), 0o755); err != nil {
		t.Fatal(err)
	}
	mustRename(t, e.alpha, movedPrimary)
	mustRename(t, linked, movedLinked)
	maps := []string{primary.Worktree + "=" + movedPrimary, worktree.Worktree + "=" + movedLinked}
	e.blocked(primary.ProjectID, nil, "git_relationship", maps...)
	repairLink(t, movedPrimary, movedLinked, "linked")
	// The primary checkout must be part of the same request.
	e.blocked(primary.ProjectID, nil, "git_relationship", maps[1])

	// First use before the relocation neither registers nor exposes anything.
	requireNoCheckout(t, e, movedPrimary)
	requireNoCheckout(t, e, movedLinked)
	if raw := e.must(movedPrimary, "", "status").Raw; !strings.Contains(raw, "moved, replaced or quarantined") || strings.Contains(raw, primary.ProjectID) {
		t.Fatalf("scope gap: %s", raw)
	}
	if len(e.projects()) != 2 {
		t.Fatal("a moved checkout was registered again")
	}

	// A failure on the second mapping rolls back the first.
	e.execStoredFixture(`CREATE TRIGGER fail_second BEFORE UPDATE OF path ON roots WHEN old.worktree_id = '` + worktree.Worktree + `'
		BEGIN SELECT RAISE(ABORT, 'injected'); END`)
	preview := e.relocatePreview(primary.ProjectID, nil, maps...)
	if got := e.cli(e.root, "", mapArgs("apply", primary.ProjectID, []string{"--confirm", preview.Confirm}, maps...)...); preview.Confirm == "" || got.errCode() != contract.CodeInternal {
		t.Fatalf("injected failure: %s", got.Raw)
	}
	e.execStoredFixture(`DROP TRIGGER fail_second`)
	unmoved := e.projects()[primary.ProjectID].Roots
	if len(unmoved) != 2 {
		t.Fatalf("roots after rollback: %+v", unmoved)
	}
	for _, r := range unmoved {
		if r.Path != e.alpha && r.Path != linked {
			t.Fatalf("partial move: %+v", r)
		}
	}

	moved := e.relocate(primary.ProjectID, "", maps...)
	for _, m := range moved.Moves {
		if m.Identity != "verified" || m.Action != "move" || m.Source != "missing" {
			t.Fatalf("move: %+v", m)
		}
	}
	if after := e.historyRows(); after != before {
		t.Fatalf("relocation changed history\nbefore: %s\nafter: %s", before, after)
	}
	verify := func() {
		t.Helper()
		if checkoutScope(t, e, movedPrimary) != primary || checkoutScope(t, e, movedLinked) != worktree {
			t.Fatal("relocation changed project or worktree IDs")
		}
		if got := e.must(movedLinked, "", "resume", task.Task.ID); !strings.Contains(got.Raw, "Review the cache") {
			t.Fatalf("resume: %s", got.Raw)
		}
		if got := e.must(movedLinked, "", "context", "--task", task.Task.ID, "--mode", "working_set"); !strings.Contains(got.Raw, `"status":"ready"`) {
			t.Fatalf("working set: %s", got.Raw)
		}
		if got := e.must(movedPrimary, "", "evidence", claim); !strings.Contains(got.Raw, "file_digest_matched") {
			t.Fatalf("evidence: %s", got.Raw)
		}
		if got := e.must(e.beta, "", "read", claim); !strings.Contains(got.Raw, "Relocated cache decision") {
			t.Fatalf("grant lost: %s", got.Raw)
		}
	}
	verify()
	if got := e.cli(movedPrimary, "", "jobs", "--cursor", jobs.Cursor); got.errCode() != contract.CodeCursorExpired {
		t.Fatalf("old cursor: %s", got.Raw)
	}
	e.must(movedPrimary, "", retry...)
	if e.historyRows() != before {
		t.Fatal("a retried request was applied twice after the move")
	}
	if got := e.must(e.beta, "", "read", revoked); strings.Contains(got.Raw, "Revoked statement") {
		t.Fatal("relocation restored a revoked grant")
	}
	e.stop()
	e.start()
	verify()
	writeFile(t, filepath.Join(movedPrimary, "parser", "cache.go"), "package changed\n")
	if got := e.must(movedPrimary, "", "evidence", claim); !strings.Contains(got.Raw, "file_digest_changed") {
		t.Fatalf("edited evidence presented as current: %s", got.Raw)
	}
	mkRepo(t, e.alpha, strings.Repeat("a", 40))
	if got := checkoutScope(t, e, e.alpha); got.ProjectID == "" || got.ProjectID == primary.ProjectID {
		t.Fatalf("path reuse: %+v", got)
	}
	if got := e.must(e.alpha, "", "read", claim); strings.Contains(got.Raw, "Relocated cache decision") {
		t.Fatal("a new checkout at the old path inherited memory")
	}
}

func TestRelocationRejectsUnsafeRequests(t *testing.T) {
	e := newEnv(t, nil)
	scope, other := checkoutScope(t, e, e.alpha), checkoutScope(t, e, e.beta)
	moved := filepath.Join(e.ws, "moved")
	from := scope.Worktree + "="
	mkRepo(t, filepath.Join(e.ws, "free"), strings.Repeat("a", 40))
	e.blocked(scope.ProjectID, nil, "source_present", from+filepath.Join(e.ws, "free"))
	mustRename(t, e.alpha, moved)

	outside := filepath.Join(e.root, "outside")
	mkRepo(t, outside, strings.Repeat("d", 40))
	alias := filepath.Join(e.ws, "alias")
	if err := os.Symlink(moved, alias); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(e.ws, "plain")
	writeFile(t, filepath.Join(plain, "README"), "no repository\n")
	forged := filepath.Join(e.ws, "forged")
	writeFile(t, filepath.Join(forged, ".git"), "gitdir: "+filepath.Join(e.beta, ".git", "worktrees", "forged")+"\n")
	for name, tc := range map[string]struct {
		code contract.Code
		maps []string
	}{
		"relative":      {contract.CodeInvalid, []string{from + "moved"}},
		"traversal":     {contract.CodeInvalid, []string{from + e.beta + "/../moved"}},
		"alias":         {contract.CodePolicyDenied, []string{from + alias}},
		"outside":       {contract.CodePolicyDenied, []string{from + outside}},
		"workspace":     {contract.CodePolicyDenied, []string{from + e.ws}},
		"plain":         {contract.CodePolicyDenied, []string{from + plain}},
		"absent":        {contract.CodePolicyDenied, []string{from + filepath.Join(e.ws, "absent")}},
		"git directory": {contract.CodePolicyDenied, []string{from + filepath.Join(moved, ".git")}},
		"foreign root":  {contract.CodeNotFound, []string{other.Worktree + "=" + moved}},
		"twice":         {contract.CodeInvalid, []string{from + moved, from + moved}},
	} {
		if got := e.cli(e.root, "", mapArgs("preview", scope.ProjectID, nil, tc.maps...)...); got.errCode() != tc.code {
			t.Errorf("%s: %s", name, got.Raw)
		}
	}
	if got := e.cli(moved, "", mapArgs("preview", scope.ProjectID, nil, from+moved)...); got.errCode() != contract.CodeInvalid {
		t.Errorf("caller inside the destination: %s", got.Raw)
	}
	for _, action := range []string{"preview", "apply"} {
		args := append(mapArgs(action, scope.ProjectID, []string{"--confirm", "1.x"}, from+moved), "--admin-socket", e.cfg.AgentSocket)
		if got := e.cli(e.root, "", args...); got.errCode() != contract.CodeForbidden {
			t.Errorf("agent %s: %s", action, got.Raw)
		}
	}
	if got := e.blocked(scope.ProjectID, nil, "destination_registered", from+e.beta); got.Conflicts[len(got.Conflicts)-1].Project != other.ProjectID {
		t.Errorf("collision does not name the other project: %+v", got)
	}
	e.blocked(scope.ProjectID, nil, "identity_changed", from+filepath.Join(e.ws, "free"))
	e.blocked(scope.ProjectID, []string{"--accept-identity-change"}, "git_relationship", from+forged)
	e.blocked(scope.ProjectID, []string{"--name", "beta"}, "name_taken", from+moved)

	// Every change after the review invalidates the confirmation.
	apply := func(token string, extra ...string) result {
		return e.cli(e.root, "", mapArgs("apply", scope.ProjectID, append(extra, "--confirm", token), from+moved)...)
	}
	stale := e.relocatePreview(scope.ProjectID, nil, from+moved).Confirm
	for name, got := range map[string]result{
		"altered": apply(stale + "x"), "extended": apply("9" + stale), "empty": apply(""), "renamed": apply(stale, "--name", "new-name"),
		"flag": apply(stale, "--accept-identity-change"),
	} {
		if got.errCode() != contract.CodeConflict {
			t.Errorf("%s confirmation: %s", name, got.Raw)
		}
	}
	e.must(e.root, "", "withdraw", other.ProjectID)
	if got := apply(stale); got.errCode() != contract.CodeConflict {
		t.Errorf("policy change kept the confirmation: %s", got.Raw)
	}
	stale = e.relocatePreview(scope.ProjectID, nil, from+moved).Confirm
	mustRename(t, moved, filepath.Join(e.root, "aside"))
	mkRepo(t, moved, strings.Repeat("a", 40))
	if got := apply(stale); got.errCode() != contract.CodeConflict {
		t.Errorf("replaced destination: %s", got.Raw)
	}
	if roots := e.projects()[scope.ProjectID].Roots; len(roots) != 1 || roots[0].Path != e.alpha {
		t.Fatalf("a refused request changed the mapping: %+v", roots)
	}
}

func TestRelocationPreservesWithdrawalAndRenames(t *testing.T) {
	e := newEnv(t, quarantineOn)
	scope := checkoutScope(t, e, e.alpha)
	e.must(e.root, "", "withdraw", scope.ProjectID)
	moved := filepath.Join(e.ws, "moved")
	mustRename(t, e.alpha, moved)
	// Moving a withdrawn checkout does not opt it in again.
	requireNoCheckout(t, e, moved)
	out := e.relocate(scope.ProjectID, "--name portable", scope.Worktree+"="+moved)
	if out.Enrolled || out.PreviousName != "alpha" || out.Name != "portable" {
		t.Fatalf("relocation: %+v", out)
	}
	requireNoCheckout(t, e, moved)
	e.must(e.root, "", "enroll", moved)
	if got := checkoutScope(t, e, moved); got.ProjectID != scope.ProjectID || got.Worktree != scope.Worktree || got.Project != "portable" {
		t.Fatalf("scope after explicit enrollment: %+v", got)
	}
}

func TestRelocationCopyAndCollisionReconciliation(t *testing.T) {
	e := newEnv(t, nil)
	scope := checkoutScope(t, e, e.alpha)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "note", Title: "Original history"})[0]
	mustRename(t, e.alpha, filepath.Join(e.root, "original"))
	// A copy has a new identity, so first use registers it as a new project.
	copied := filepath.Join(e.ws, "copied")
	mkRepo(t, copied, strings.Repeat("a", 40))
	accidental := checkoutScope(t, e, copied)
	newer := e.captureIDs(copied, contract.ClaimInput{Kind: "note", Title: "Accidental history"})[0]
	accept := []string{"--accept-identity-change"}
	if got := e.blocked(scope.ProjectID, accept, "destination_registered", scope.Worktree+"="+copied); got.Conflicts[0].Project != accidental.ProjectID {
		t.Fatalf("collision: %+v", got)
	}
	// Reconcile without erasing or merging: park the newer identity on an
	// empty checkout, then assign the reviewed copy to the original project.
	aside, parked := filepath.Join(e.ws, "aside"), filepath.Join(e.ws, "parked")
	mustRename(t, copied, aside)
	mkRepo(t, parked, strings.Repeat("e", 40))
	e.relocate(accidental.ProjectID, accept[0], accidental.Worktree+"="+parked)
	mustRename(t, aside, copied)
	e.relocate(scope.ProjectID, accept[0], scope.Worktree+"="+copied)
	if got := e.must(copied, "", "read", claim, newer); !strings.Contains(got.Raw, "Original history") || strings.Contains(got.Raw, "Accidental history") {
		t.Fatalf("original project: %s", got.Raw)
	}
	if got := e.must(parked, "", "read", claim, newer); strings.Contains(got.Raw, "Original history") || !strings.Contains(got.Raw, "Accidental history") {
		t.Fatalf("parked project: %s", got.Raw)
	}
}

func TestRelocationConfirmationBindsDestinationDirectory(t *testing.T) {
	e := newEnv(t, nil)
	scope := checkoutScope(t, e, e.alpha)
	mustRename(t, e.alpha, filepath.Join(e.root, "original"))
	first, second := filepath.Join(e.ws, "first"), filepath.Join(e.ws, "second")
	mkRepo(t, first, strings.Repeat("a", 40))
	mkRepo(t, second, strings.Repeat("a", 40))
	accept := "--accept-identity-change"
	apply := func(path, token string) result {
		return e.cli(e.root, "", mapArgs("apply", scope.ProjectID, []string{accept, "--confirm", token}, scope.Worktree+"="+path)...)
	}
	// Only the token can tell the reviewed copy from its replacement.
	token := e.relocatePreview(scope.ProjectID, []string{accept}, scope.Worktree+"="+first).Confirm
	mustRename(t, first, filepath.Join(e.root, "aside"))
	mkRepo(t, first, strings.Repeat("a", 40))
	if got := apply(first, token); token == "" || got.errCode() != contract.CodeConflict {
		t.Fatalf("replaced copy: %s", got.Raw)
	}
	// Of two reviewed plans, only the first one applied can win.
	one := e.relocatePreview(scope.ProjectID, []string{accept}, scope.Worktree+"="+first).Confirm
	two := e.relocatePreview(scope.ProjectID, []string{accept}, scope.Worktree+"="+second).Confirm
	if got := apply(first, one); !got.OK {
		t.Fatalf("first plan: %s", got.Raw)
	}
	if got := apply(second, two); got.errCode() != contract.CodeConflict {
		t.Fatalf("second plan: %s", got.Raw)
	}
	if roots := e.projects()[scope.ProjectID].Roots; len(roots) != 1 || roots[0].Path != first {
		t.Fatalf("roots: %+v", roots)
	}
}

func TestLinkedRootQuarantineAndGroupRecovery(t *testing.T) {
	e := newEnv(t, quarantineOn)
	linked := filepath.Join(e.ws, "linked")
	linkedCheckout(t, e.alpha, linked)
	primary, worktree := checkoutScope(t, e, e.alpha), checkoutScope(t, e, linked)
	away := filepath.Join(e.root, "linked-away")
	e.stop()
	mustRename(t, linked, away)
	e.start()
	p := e.projects()[primary.ProjectID]
	if p.Quarantined || p.Roots[0].MissingSince != "" || p.Roots[1].MissingSince == "" || len(e.cleanup("status").Affected) != 1 {
		t.Fatalf("one missing linked root: %+v", p)
	}
	mustRename(t, away, linked)
	requireNoCheckout(t, e, linked)
	if checkoutScope(t, e, e.alpha) != primary {
		t.Fatal("the surviving primary lost its scope")
	}
	if got := e.relocate(primary.ProjectID, "", worktree.Worktree+"="+linked); got.Moves[0].Action != "restore" || len(got.Unchanged) != 1 {
		t.Fatalf("restore: %+v", got)
	}
	if checkoutScope(t, e, linked) != worktree {
		t.Fatal("restored worktree changed")
	}

	e.stop()
	movedPrimary, movedLinked := filepath.Join(e.ws, "moved"), filepath.Join(e.ws, "moved-linked")
	mustRename(t, e.alpha, movedPrimary)
	mustRename(t, linked, movedLinked)
	repairLink(t, movedPrimary, movedLinked, "linked")
	// A replacement at the old path must not hide the verified move.
	mkRepo(t, e.alpha, strings.Repeat("a", 40))
	e.start()
	if got := e.cli(e.root, "", "enroll", e.alpha); got.errCode() != contract.CodeConflict {
		t.Fatalf("replacement enrolled: %s", got.Raw)
	}
	e.blocked(primary.ProjectID, nil, "identity_changed", primary.Worktree+"="+e.alpha)
	e.relocate(primary.ProjectID, "", primary.Worktree+"="+movedPrimary, worktree.Worktree+"="+movedLinked)
	for range 2 {
		p = e.projects()[primary.ProjectID]
		if p.Quarantined || p.Roots[0].MissingSince+p.Roots[1].MissingSince != "" ||
			checkoutScope(t, e, movedPrimary) != primary || checkoutScope(t, e, movedLinked) != worktree {
			t.Fatalf("group recovery: %+v", p)
		}
		e.stop()
		e.start()
	}
}

func TestUnobservedRootNeedsConfirmation(t *testing.T) {
	for _, cleanup := range []bool{true, false} {
		e := newEnv(t, func(c *config.Config) { c.PruneMissingProjects = cleanup })
		scope := checkoutScope(t, e, e.alpha)
		claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "note", Title: "Legacy statement"})[0]
		e.stop()
		// Reproduce rows written before identities existed.
		e.execStoredFixture("DELETE FROM root_state")
		moved := filepath.Join(e.ws, "moved")
		mustRename(t, e.alpha, moved)
		e.start()
		mkRepo(t, e.alpha, strings.Repeat("a", 40))
		requireNoCheckout(t, e, e.alpha)
		if err := os.RemoveAll(e.alpha); err != nil {
			t.Fatal(err)
		}
		out := e.relocate(scope.ProjectID, "", scope.Worktree+"="+moved)
		if out.Moves[0].Identity != "unobserved" || !strings.Contains(out.Consequences[0], "no recorded directory identity") {
			t.Fatalf("legacy move: %+v", out)
		}
		if got := e.must(moved, "", "read", claim); checkoutScope(t, e, moved) != scope || !strings.Contains(got.Raw, "Legacy statement") {
			t.Fatalf("legacy scope: %s", got.Raw)
		}
		e.stop()
	}
}

func TestRelocationReportsBlockingState(t *testing.T) {
	e := newEnv(t, nil)
	inner := filepath.Join(e.ws, "outer", "inner")
	mkRepo(t, inner, strings.Repeat("c", 40))
	checkoutScope(t, e, inner)
	scope := checkoutScope(t, e, e.alpha)
	e.must(e.alpha, "", "watch", "cache", "parser/cache.go")
	var receipt contract.TrackReceipt
	data := `{"action":"start","name":"suite"}`
	raw, perr := server.Client{Socket: e.cfg.AgentSocket}.Call(t.Context(), "track", json.RawMessage(data))
	if perr != nil {
		t.Fatal(perr)
	}
	var envelope struct{ Result contract.TrackReceipt }
	if err := json.Unmarshal(raw, &envelope); err != nil || envelope.Result.ID == "" {
		t.Fatalf("start: %s", raw)
	}
	receipt = envelope.Result
	moved := filepath.Join(e.ws, "moved")
	mustRename(t, e.alpha, moved)
	target := scope.Worktree + "=" + moved
	e.blocked(scope.ProjectID, nil, "active_execution", target)
	// Once the lease has ended, a lost wrapper no longer blocks the owner.
	e.execStoredFixture(`UPDATE execution_state SET body = json_set(body, '$.Runs[0].Lease', 1) WHERE worktree_id = ?`, scope.Worktree)
	if got := e.relocatePreview(scope.ProjectID, nil, target); got.Confirm == "" {
		t.Fatalf("lost wrapper %s: %+v", receipt.ID, got)
	}

	if err := os.Symlink(moved, e.alpha); err != nil {
		t.Fatal(err)
	}
	e.blocked(scope.ProjectID, nil, "source_uncertain", target)
	if err := os.Remove(e.alpha); err != nil {
		t.Fatal(err)
	}
	// Losing its own Git boundary would let the outer checkout capture inner.
	mustRename(t, filepath.Join(inner, ".git"), filepath.Join(e.root, "inner-git"))
	mkRepo(t, filepath.Dir(inner), strings.Repeat("d", 40))
	e.blocked(scope.ProjectID, []string{"--accept-identity-change"}, "nested_scope", scope.Worktree+"="+filepath.Dir(inner))

	for _, tc := range []struct{ excluded, code string }{{moved, "policy_denied"}, {e.alpha, "excluded"}} {
		e.stop()
		e.cfg.ExcludedProjects = []string{tc.excluded}
		e.start()
		if tc.code == "excluded" {
			e.blocked(scope.ProjectID, nil, tc.code, target)
		} else if got := e.cli(e.root, "", mapArgs("preview", scope.ProjectID, nil, target)...); string(got.errCode()) != tc.code {
			t.Fatalf("excluded destination: %s", got.Raw)
		}
	}
}
