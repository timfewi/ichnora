package integration

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
)

func quarantineOn(c *config.Config) { c.PruneMissingProjects = true }

func (e *testEnv) projects() map[string]core.Project {
	e.t.Helper()
	var all []core.Project
	e.must(e.root, "", "projects").into(e.t, &all)
	out := map[string]core.Project{}
	for _, p := range all {
		out[p.ID] = p
	}
	return out
}

func (e *testEnv) cleanup(action string) core.CleanupResult {
	e.t.Helper()
	var out core.CleanupResult
	e.must(e.root, "", "cleanup", action).into(e.t, &out)
	return out
}

func mustRename(t testing.TB, from, to string) {
	t.Helper()
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
}

func TestMissingProjectIsQuarantinedAndErasedOnlyExplicitly(t *testing.T) {
	e := newEnv(t, quarantineOn)
	scope := checkoutScope(t, e, e.alpha)
	e.enroll(e.beta)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "note", Title: "Suspended project memory"})[0]
	keep := e.captureIDs(e.beta, contract.ClaimInput{Kind: "note", Title: "Unrelated project memory"})[0]
	e.seedStoredTurn(scope.ProjectID, "missing-project", "", "Cache invalidation fix")
	e.stop()
	away := filepath.Join(e.root, "alpha-away")
	mustRename(t, e.alpha, away)
	e.start()
	p := e.projects()[scope.ProjectID]
	if !p.Quarantined || !p.Enrolled || p.ReviewDue || p.QuarantinedSince == "" || p.Roots[0].MissingSince == "" || p.Roots[0].Condition != "missing" {
		t.Fatalf("missing project not quarantined: %+v", p)
	}
	status := e.cleanup("status")
	if status.Effective != "quarantine" || len(status.Affected) != 1 || status.Affected[0].ID != scope.ProjectID || status.ReviewAfterDays != 30 {
		t.Fatalf("cleanup status: %+v", status)
	}
	if got := e.must(e.beta, "", "read", keep); !strings.Contains(got.Raw, "Unrelated project memory") {
		t.Fatal("unrelated project memory was lost")
	}

	// The reappearing original directory does not restore access.
	mustRename(t, away, e.alpha)
	requireNoCheckout(t, e, e.alpha)
	if got := e.cli(e.root, "", "enroll", e.alpha); got.errCode() != contract.CodeConflict {
		t.Fatalf("enrollment bypassed quarantine: %s", got.Raw)
	}
	e.relocate(scope.ProjectID, "", scope.Worktree+"="+e.alpha)
	if got := checkoutScope(t, e, e.alpha); got != scope {
		t.Fatalf("restoration changed the scope: %+v", got)
	}
	if got := e.search(e.alpha, "cache invalidation fix"); got.Totals.Sources != 1 || !strings.Contains(e.must(e.alpha, "", "read", claim).Raw, "Suspended project memory") {
		t.Fatal("quarantine lost project history")
	}

	args := []string{"--selector", "project", "--target", scope.ProjectID}
	var preview core.RetentionResult
	e.must(e.root, "", append([]string{"retention", "preview"}, args...)...).into(t, &preview)
	if got := e.cli(e.root, "", append([]string{"retention", "apply"}, args...)...); got.errCode() != contract.CodeConflict {
		t.Fatalf("erasure without confirmation: %s", got.Raw)
	}
	e.must(e.root, "", append([]string{"retention", "apply", "--confirm", preview.Confirm}, args...)...)
	if got := e.search(e.alpha, "cache invalidation fix"); got.Totals.Sources != 0 {
		t.Fatal("explicit erasure kept a session")
	}
	if got := e.must(e.alpha, "", "read", claim); strings.Contains(got.Raw, "Suspended project memory") {
		t.Fatal("explicit erasure kept a claim")
	}
}

func TestMissingProjectScanUsesCompleteInventory(t *testing.T) {
	e := newEnv(t, quarantineOn)
	id := e.enroll(e.beta)
	e.execStoredFixture(`WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<257)
		INSERT INTO projects(id,name,enrolled,created_at)
		SELECT printf('prj_%03d',i),printf('a%03d',i),1,'now' FROM n`)
	e.execStoredFixture(`INSERT INTO roots(path,project_id,worktree_id,kind,added_at)
		SELECT ?||'/gone-'||name,id,'wt_'||name,'primary','now' FROM projects WHERE id LIKE 'prj____'`, e.ws)
	e.stop()
	if err := os.RemoveAll(e.beta); err != nil {
		t.Fatal(err)
	}
	e.start()
	projects := e.projects()
	if len(projects) != 258 || !projects[id].Quarantined {
		t.Fatalf("incomplete inventory of %d projects", len(projects))
	}
	for id, p := range projects {
		if !p.Quarantined {
			t.Fatalf("%s escaped the scan", id)
		}
	}
	status := e.cleanup("status")
	if len(status.Affected) != 100 || status.Omitted != 158 {
		t.Fatalf("unbounded status: %d listed, %d omitted", len(status.Affected), status.Omitted)
	}
}

func TestMissingProjectScanPreservesUncertainRoots(t *testing.T) {
	for kind, condition := range map[string]string{
		"disabled": "missing", "paused": "missing", "withdrawn": "missing", "excluded": "missing", "worktree-present": "missing",
		"workspace-unavailable": "workspace_unavailable", "alias": "alias", "file": "not_directory",
		"directory-present": "", "directory-replaced": "replaced", "permission": "inaccessible",
	} {
		t.Run(kind, func(t *testing.T) {
			e := newEnv(t, func(c *config.Config) { c.PruneMissingProjects = kind != "disabled" })
			parent := filepath.Join(e.ws, "group")
			target := filepath.Join(parent, "checkout")
			mkRepo(t, target, strings.Repeat("c", 40))
			id := e.enroll(target)
			switch kind {
			case "worktree-present":
				e.enroll(e.beta, "--worktree-of", id)
			case "paused":
				e.cleanup("pause")
			case "withdrawn":
				e.must(e.root, "", "withdraw", id)
			}
			e.stop()
			switch kind {
			case "directory-present":
			case "workspace-unavailable":
				mustRename(t, e.ws, e.ws+"-offline")
			case "permission":
				if os.Getuid() == 0 {
					t.Skip("root ignores directory permissions")
				}
				if err := os.Chmod(parent, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { os.Chmod(parent, 0o755) })
			default:
				// Keep the original so that its inode cannot be reused.
				mustRename(t, target, filepath.Join(e.root, "original"))
			}
			var err error
			switch kind {
			case "alias":
				err = os.Symlink(e.beta, target)
			case "file":
				err = os.WriteFile(target, nil, 0o600)
			case "directory-replaced":
				mkRepo(t, target, strings.Repeat("c", 40))
			case "excluded":
				e.cfg.ExcludedProjects = []string{target}
			}
			if err != nil {
				t.Fatal(err)
			}
			e.start()
			p := e.projects()[id]
			var got string
			for _, r := range p.Roots {
				if r.Path == target {
					got = r.Condition
				}
			}
			if p.Quarantined || got != condition || p.Enrolled == (kind == "withdrawn") {
				t.Fatalf("condition %q, project %+v", got, p)
			}
			if kind == "directory-replaced" {
				requireNoCheckout(t, e, target)
			}
		})
	}
}

func TestCleanupPolicyIsDurableAndOwnerOnly(t *testing.T) {
	e := newEnv(t, quarantineOn)
	for _, action := range []string{"status", "pause", "resume"} {
		if got := e.cli(e.root, "", "cleanup", action, "--admin-socket", e.cfg.AgentSocket); got.errCode() != contract.CodeForbidden {
			t.Fatalf("agent %s: %s", action, got.Raw)
		}
	}
	if got := e.cleanup("status"); got.Paused || !got.Configured {
		t.Fatalf("refused request changed the policy: %+v", got)
	}
	for range 2 {
		if got := e.cleanup("pause"); !got.Paused || got.Effective != "paused" {
			t.Fatalf("pause: %+v", got)
		}
	}
	e.stop()
	e.start()
	if got := e.cleanup("status"); !got.Paused {
		t.Fatalf("restart lost the pause: %+v", got)
	}
	e.stop()
	e.cfg.PruneMissingProjects = false
	e.start()
	if got := e.cleanup("status"); got.Configured || !got.Paused || got.Effective != "off" {
		t.Fatalf("the host ceiling must win: %+v", got)
	}
	if got := e.cleanup("resume"); got.Configured || got.Paused || got.Effective != "off" {
		t.Fatalf("resume raised the host ceiling: %+v", got)
	}
	raw := e.must(e.alpha, "", "status")
	if !strings.Contains(raw.Raw, `"cleanup_control_v1"`) || strings.Contains(raw.Raw, `"paused"`) {
		t.Fatalf("agent status must name the capability, not the policy: %s", raw.Raw)
	}
}

func TestPauseSuspendsOnlyNewQuarantine(t *testing.T) {
	e := newEnv(t, quarantineOn)
	alpha, beta := checkoutScope(t, e, e.alpha), checkoutScope(t, e, e.beta)
	claim := e.captureIDs(e.beta, contract.ClaimInput{Kind: "note", Title: "Erased while suspended"})[0]
	e.stop()
	away := filepath.Join(e.root, "beta-away")
	mustRename(t, e.beta, away)
	e.start()
	e.cleanup("pause")
	e.stop()
	mustRename(t, away, e.beta)
	mustRename(t, e.alpha, filepath.Join(e.root, "alpha-away"))
	e.start()
	requireNoCheckout(t, e, e.beta)
	if p := e.projects(); !p[beta.ProjectID].Quarantined || p[alpha.ProjectID].Quarantined || p[alpha.ProjectID].Roots[0].MissingSince != "" {
		t.Fatalf("pause: %+v", p)
	}
	e.cleanup("resume")
	e.stop()
	e.start()
	if !e.projects()[alpha.ProjectID].Quarantined {
		t.Fatal("resume did not re-enable quarantine")
	}

	// Explicit erasure also works while the project is suspended.
	args := []string{"--selector", "project", "--target", beta.ProjectID}
	var preview core.RetentionResult
	e.must(e.root, "", append([]string{"retention", "preview"}, args...)...).into(t, &preview)
	if preview.Counts["claims"] != 1 {
		t.Fatalf("preview: %+v", preview)
	}
	e.must(e.root, "", append([]string{"retention", "apply", "--confirm", preview.Confirm}, args...)...)
	if !e.projects()[beta.ProjectID].Quarantined {
		t.Fatal("erasure restored access")
	}
	e.relocate(beta.ProjectID, "", beta.Worktree+"="+e.beta)
	if got := e.must(e.beta, "", "read", claim); strings.Contains(got.Raw, "Erased while suspended") {
		t.Fatalf("erased claim: %s", got.Raw)
	}
}
