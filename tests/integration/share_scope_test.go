package integration

import (
	"encoding/json"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

func TestShareRetriesAndRevocation(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	recipient := e.enroll(e.beta)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Fixture palettes"})[0]
	share := func(to string) core.Share {
		t.Helper()
		var grant core.Share
		e.must(e.root, "", "share", claim, "--to", to).into(t, &grant)
		return grant
	}
	first := share(recipient)
	e.stop()
	e.start()
	if replay := share("beta"); replay != first {
		t.Errorf("retry created another grant: %+v -> %+v", first, replay)
	}
	e.must(e.root, "", "revoke", first.ID)
	if item := find(e.search(e.beta, "palettes").Items, claim); item != nil {
		t.Fatal("a retried share survived revocation")
	}
	next := share(recipient)
	if next.ID == first.ID {
		t.Fatal("a new grant reused a revoked ID")
	}
	e.must(e.root, "", "revoke", first.ID)
	if find(e.search(e.beta, "palettes").Items, claim) == nil {
		t.Fatal("a revoke retry affected a later grant")
	}
	e.must(e.root, "", "revoke", next.ID)
}

func TestLegacyOverlappingGrantsRemainExplicit(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	recipient := e.enroll(e.beta)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Fixture palettes"})[0]
	var first core.Share
	e.must(e.root, "", "share", claim, "--to", recipient).into(t, &first)
	e.execStoredFixture(`INSERT INTO shares (id, claim_id, to_project, origin, created_at)
		SELECT 'shr_legacy', claim_id, to_project, origin, created_at FROM shares WHERE id=?`, first.ID)
	var revoked struct {
		Remaining string `json:"remaining_grant_id"`
	}
	e.must(e.root, "", "revoke", first.ID).into(t, &revoked)
	if revoked.Remaining != "shr_legacy" {
		t.Fatalf("remaining access was not disclosed: %+v", revoked)
	}
	e.must(e.root, "", "revoke", revoked.Remaining)
	if find(e.search(e.beta, "palettes").Items, claim) != nil {
		t.Fatal("claim still visible after all grants were revoked")
	}
}

func TestAmbiguousProjectReference(t *testing.T) {
	e := newEnv(t, nil)
	alpha := e.enroll(e.alpha)
	if r := e.cli(e.root, "", "enroll", e.beta, "--name", alpha); r.errCode() != contract.CodeInvalid {
		t.Fatalf("enrollment accepted another project's ID as its name: %s", r.Raw)
	}
	beta := e.enroll(e.beta)
	// Older databases can contain a name that equals another project's ID.
	e.execStoredFixture("UPDATE projects SET name=? WHERE id=?", alpha, beta)
	for _, args := range [][]string{{"withdraw", alpha}, {"retention", "preview", "--selector", "project", "--target", alpha}} {
		if r := e.cli(e.root, "", args...); r.errCode() != contract.CodeInvalid {
			t.Errorf("ambiguous %s target: %s", args[0], r.Raw)
		}
	}
}

func TestProjectInventoryIncludesAllMappings(t *testing.T) {
	e := newEnv(t, func(c *config.Config) { c.Limits.Readers = 1 })
	id := e.enroll(e.alpha)
	e.enroll(e.beta, "--worktree-of", id)
	e.execStoredFixture(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<257)
		INSERT INTO projects(id,name,enrolled,created_at)
		SELECT printf('prj_%03d',i),printf('fixture-%03d',i),i%2,'now' FROM n`)
	var projects []core.Project
	e.must(e.root, "", "projects").into(t, &projects)
	if len(projects) != 258 || projects[0].ID != id || len(projects[0].Roots) != 2 || projects[0].Roots[0].Kind != "primary" ||
		projects[257].Name != "fixture-257" || projects[256].Enrolled || projects[257].Roots == nil {
		t.Fatalf("unexpected project inventory, got %d projects", len(projects))
	}
}

func TestShareVisibilityFollowsOwnerEnrollment(t *testing.T) {
	t.Run("project", func(t *testing.T) { checkShareVisibility(t, "project") })
	t.Run("space", func(t *testing.T) { checkShareVisibility(t, "space") })
}

func checkShareVisibility(t *testing.T, target string) {
	e := newEnv(t, nil)
	owner := e.enroll(e.alpha)
	var recipient core.Project
	e.must(e.root, "", "enroll", e.beta).into(t, &recipient)
	owned := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "decision", Title: "Fixture colors: blue"},
		contract.ClaimInput{Kind: "decision", Title: "Fixture colors: amber"})
	shared, revoked := owned[0], owned[1]
	sharedGrant := e.grant(target, shared, recipient)
	e.must(e.root, "", "revoke", e.grant(target, revoked, recipient).ID)
	local := e.captureIDs(e.beta,
		contract.ClaimInput{Kind: "decision", Title: "Fixture colors: green", Contradicts: []string{shared}},
		contract.ClaimInput{Kind: "summary", Title: "Fixture colors summary", DerivedFrom: []string{shared}})
	var task contract.TaskResult
	cp := checkpointJSON(t, contract.Checkpoint{Decisions: []string{shared, local[0]}})
	e.must(e.beta, cp, "task", "create", "--title", "Fixture colors", "--checkpoint-stdin").into(t, &task)

	check := func(visible bool) {
		t.Helper()
		result := e.search(e.beta, "fixture colors", "--view", "all")
		if (find(result.Items, shared) != nil) != visible || find(result.Items, revoked) != nil {
			t.Fatalf("unexpected shared search visibility: %+v", result.Items)
		}
		contradiction, derivative := find(result.Items, local[0]), find(result.Items, local[1])
		wantRoots := 0
		if visible {
			wantRoots = 1
		}
		if contradiction == nil || slices.Contains(contradiction.ConflictsWith, shared) != visible || derivative == nil || derivative.Provenance.Support != wantRoots {
			t.Fatalf("unexpected conflict or premise visibility: conflict=%+v derivative=%+v", contradiction, derivative)
		}
		var read contract.ReadResult
		e.must(e.beta, "", "read", shared, local[1]).into(t, &read)
		hasShared := slices.ContainsFunc(read.Records, func(rec contract.Record) bool { return rec.ID == shared })
		if hasShared != visible || slices.Contains(read.Missing, shared) == visible || len(read.Records) == 0 {
			t.Fatalf("unexpected read visibility: %+v", read)
		}
		if rec := read.Records[len(read.Records)-1]; rec.ID != local[1] || strings.Contains(string(rec.Data), shared) != visible {
			t.Fatalf("unexpected read premise visibility: %+v", rec)
		}
		var evidence contract.EvidenceResult
		e.must(e.beta, "", "evidence", local[1]).into(t, &evidence)
		if (len(evidence.Checks) == 1 && evidence.Checks[0].Ref == shared) != visible || !visible && evidence.Applicability != "unknown" {
			t.Fatalf("unexpected evidence premise visibility: %+v", evidence)
		}
		if visible {
			e.must(e.beta, "", "evidence", shared)
		} else if out := e.cli(e.beta, "", "evidence", shared); out.errCode() != contract.CodeNotFound {
			t.Fatalf("unexpected evidence visibility: %s", out.Raw)
		}
		var taskRead contract.ReadResult
		e.must(e.beta, "", "read", task.Task.ID, task.CheckpointID).into(t, &taskRead)
		wantDecisions := []string{local[0]}
		if visible {
			wantDecisions = []string{shared, local[0]}
		}
		if len(taskRead.Records) != 2 {
			t.Fatalf("expected the task and checkpoint: %+v", taskRead)
		}
		for _, rec := range taskRead.Records {
			var data struct {
				Checkpoint contract.Checkpoint `json:"checkpoint"`
			}
			if err := json.Unmarshal(rec.Data, &data); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(data.Checkpoint.Decisions, wantDecisions) {
				t.Fatalf("unexpected %s decisions: got %v, want %v", rec.Type, data.Checkpoint.Decisions, wantDecisions)
			}
		}
		var resume contract.ResumeResult
		e.must(e.beta, "", "resume", task.Task.ID).into(t, &resume)
		if has := slices.ContainsFunc(resume.Lines, func(line contract.Line) bool { return line.Ref == shared }); has != visible {
			t.Fatalf("unexpected resume visibility: %+v", resume.Lines)
		}
	}

	check(true)
	page := e.search(e.beta, "fixture colors", "--limit", "1")
	if page.NextCursor == "" {
		t.Fatal("expected a search cursor")
	}
	e.must(e.root, "", "withdraw", owner)
	check(false)
	if out := e.cli(e.beta, "", "search", "fixture colors", "--limit", "1", "--cursor", page.NextCursor); out.errCode() != contract.CodeCursorExpired {
		t.Fatalf("expected withdrawal to expire the cursor: %s", out.Raw)
	}
	if restored := e.enroll(e.alpha); restored != owner {
		t.Fatalf("re-enrollment changed owner identity: got %s want %s", restored, owner)
	}
	check(true)
	e.must(e.root, "", "revoke", sharedGrant.ID)
	check(false)
}

func TestSearchDeduplicatesUsingOnlyVisibleReferences(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	recipient := e.enroll(e.beta)
	writeFile(t, filepath.Join(e.beta, "manual.txt"), "retry once")
	manual := contract.Ref{Kind: "file", Path: "manual.txt"}
	sources := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "decision", Title: "First owner decision"},
		contract.ClaimInput{Kind: "decision", Title: "Second owner decision"})
	var grants []string
	for _, source := range sources {
		var grant struct {
			ID string `json:"id"`
		}
		e.must(e.root, "", "share", source, "--to", recipient).into(t, &grant)
		grants = append(grants, grant.ID)
		e.captureIDs(e.beta, contract.ClaimInput{
			Kind: "observation", Title: "Retry once", Depends: []contract.Ref{manual},
			Support: []contract.Ref{manual, {Kind: "claim", Ref: source}},
		})
	}
	if got := len(e.search(e.beta, "retry once").Items); got != 2 {
		t.Fatalf("distinct visible sources should keep both items, got %d", got)
	}
	for _, grant := range grants {
		e.must(e.root, "", "revoke", grant)
	}
	if got := len(e.search(e.beta, "retry once").Items); got != 1 {
		t.Fatalf("revoked sources should not distinguish otherwise identical items, got %d", got)
	}
}
