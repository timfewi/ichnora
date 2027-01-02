package integration

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
)

func checkoutScope(t *testing.T, e *testEnv, dir string) contract.ScopeInfo {
	t.Helper()
	var status struct{ Scope contract.ScopeInfo }
	e.must(dir, "", "status").into(t, &status)
	return status.Scope
}

func hookPrompt(t *testing.T, dir, query string) string {
	t.Helper()
	data, err := json.Marshal(map[string]string{"cwd": dir, "prompt": query, "hook_event_name": "UserPromptSubmit"})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func linkedCheckout(t *testing.T, main, checkout string) string {
	t.Helper()
	admin := filepath.Join(main, ".git", "worktrees", filepath.Base(checkout))
	marker := filepath.Join(checkout, ".git")
	target, err := filepath.Rel(checkout, admin)
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, marker, "gitdir: "+target+"\n")
	writeFile(t, filepath.Join(admin, "commondir"), "../..\n")
	writeFile(t, filepath.Join(admin, "gitdir"), marker+"\n")
	writeFile(t, filepath.Join(admin, "HEAD"), "ref: refs/heads/main\n")
	return target
}

func requireNoCheckout(t *testing.T, e *testEnv, dir string) {
	t.Helper()
	if scope := checkoutScope(t, e, dir); scope != (contract.ScopeInfo{}) {
		t.Fatalf("%s unexpectedly scoped to %+v", dir, scope)
	}
	if got := e.cli(dir, "", "search", "synthetic"); got.errCode() != contract.CodeOutOfScope {
		t.Fatalf("search from %s: %s", dir, got.Raw)
	}
	if got := e.cli(dir, hookPrompt(t, dir, "synthetic"), "recall", "--format", "prompt-hook"); got.Code != 0 || got.Raw != "{}" {
		t.Fatalf("hook from %s: %s", dir, got.Raw)
	}
}

func TestAutomaticScopeForNestedAndLinkedCheckouts(t *testing.T) {
	e := newEnv(t, nil)
	subdir := filepath.Join(e.alpha, "parser")
	main := checkoutScope(t, e, subdir)
	if main.Project != "alpha" || main.ProjectID == "" || main.Worktree == "" {
		t.Fatalf("first use did not enroll alpha: %+v", main)
	}
	claim := e.captureIDs(subdir, contract.ClaimInput{
		Kind: "decision", Title: "Use synthetic cache keys", Depends: []contract.Ref{{Kind: "file", Path: "parser/cache.go"}},
	})[0]
	if got := e.cli(e.alpha, hookPrompt(t, e.alpha, "synthetic cache"), "recall", "--format", "prompt-hook"); got.Code != 0 || !strings.Contains(got.Raw, claim) {
		t.Fatalf("hook without project flags: %s", got.Raw)
	}

	nested := filepath.Join(e.alpha, "nested", "alpha")
	mkRepo(t, nested, strings.Repeat("c", 40))
	found := e.search(nested, "synthetic cache")
	if found.Scope.ProjectID == "" || found.Scope.ProjectID == main.ProjectID || find(found.Items, claim) != nil {
		t.Fatalf("first search in nested repository inherited outer scope: %+v", found)
	}
	worktree := filepath.Join(e.ws, "linked")
	target := linkedCheckout(t, e.alpha, worktree)
	linked := checkoutScope(t, e, worktree)
	if linked.ProjectID != main.ProjectID || linked.Worktree == "" || linked.Worktree == main.Worktree {
		t.Fatalf("linked worktree did not get its own mapping: main=%+v linked=%+v", main, linked)
	}
	other := filepath.Join(e.ws, "copied-gitfile")
	writeFile(t, filepath.Join(other, ".git"), "gitdir: "+target+"\n")
	requireNoCheckout(t, e, other)

	betaWorktree := filepath.Join(e.ws, "beta-linked")
	linkedCheckout(t, e.beta, betaWorktree)
	e.captureIDs(betaWorktree, contract.ClaimInput{Kind: "note", Title: "Synthetic linked-first claim"})
	if beta := checkoutScope(t, e, e.beta); beta.Project != "beta" || beta.ProjectID != checkoutScope(t, e, betaWorktree).ProjectID {
		t.Fatalf("capture from a new linked checkout did not establish its main project: %+v", beta)
	}
}

func TestAutomaticScopeDenialsSurviveRestart(t *testing.T) {
	e := newEnv(t, func(cfg *config.Config) {
		cfg.PruneMissingProjects = true
	})
	beta := checkoutScope(t, e, e.beta)
	e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Synthetic private claim", ExpiresAt: "2099-01-01T00:00:00Z"})
	alpha := checkoutScope(t, e, e.alpha)
	e.must(e.root, "", "withdraw", alpha.ProjectID)
	e.stop()
	if err := os.Rename(e.alpha, filepath.Join(e.root, "alpha-offline")); err != nil {
		t.Fatal(err)
	}
	alias := filepath.Join(e.ws, "private-alias")
	if err := os.Symlink(e.beta, alias); err != nil {
		t.Fatal(err)
	}
	newExcluded := filepath.Join(e.ws, "private-tree")
	settings, err := json.Marshal(map[string]any{
		"state_dir": e.state, "agent_socket": e.cfg.AgentSocket, "admin_socket": e.cfg.AdminSocket,
		"workspace_roots": []string{e.ws}, "prune_missing_projects": true,
		"excluded_projects": []string{alias, newExcluded},
	})
	if err != nil {
		t.Fatal(err)
	}
	writeFile(t, e.cfgPath, string(settings))
	e.cfg, err = config.Load(e.cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	e.start()
	if err := os.Rename(filepath.Join(e.root, "alpha-offline"), e.alpha); err != nil {
		t.Fatal(err)
	}
	withdrawnWorktree := filepath.Join(e.ws, "alpha-linked")
	linkedCheckout(t, e.alpha, withdrawnWorktree)
	privateWorktree := filepath.Join(e.ws, "beta-linked")
	linkedCheckout(t, e.beta, privateWorktree)
	privateNested := filepath.Join(newExcluded, "new")
	outside := filepath.Join(e.root, "outside")
	mkRepo(t, privateNested, strings.Repeat("c", 40))
	mkRepo(t, outside, strings.Repeat("d", 40))
	escape := filepath.Join(e.ws, "escape")
	if err := os.Symlink(outside, escape); err != nil {
		t.Fatal(err)
	}
	plain := filepath.Join(e.ws, "not-git")
	writeFile(t, filepath.Join(plain, "README"), "not a repository")
	for _, dir := range []string{e.alpha, withdrawnWorktree, e.beta, privateWorktree, privateNested, plain, outside, escape} {
		requireNoCheckout(t, e, dir)
	}
	if got := e.cli(e.root, "", "enroll", e.beta); got.errCode() != contract.CodePolicyDenied {
		t.Fatalf("admin enrollment bypassed exclusion: %s", got.Raw)
	}
	var projects []struct {
		ID       string
		Enrolled bool
		Roots    []struct{ Path string }
	}
	e.must(e.root, "", "projects").into(t, &projects)
	if len(projects) != 2 || projects[0].ID != alpha.ProjectID || projects[0].Enrolled || len(projects[0].Roots) != 1 ||
		projects[1].ID != beta.ProjectID || len(projects[1].Roots) != 1 {
		t.Fatalf("automatic enrollment changed denied projects: %+v", projects)
	}
}

func TestAutomaticScopePreservesManualEnrollmentOnReopen(t *testing.T) {
	e := newEnv(t, nil)
	project := e.enroll(e.alpha, "--name", "legacy")
	e.enroll(e.beta, "--worktree-of", project)
	main, mapped := checkoutScope(t, e, e.alpha), checkoutScope(t, e, e.beta)
	if mapped.ProjectID != project || mapped.Worktree == main.Worktree {
		t.Fatalf("invalid legacy fixture: main=%+v mapped=%+v", main, mapped)
	}
	claim := e.captureIDs(e.beta, contract.ClaimInput{Kind: "note", Title: "Synthetic legacy claim"})[0]
	var task contract.TaskResult
	e.must(e.beta, "", "task", "create", "--title", "Legacy task").into(t, &task)
	e.stop()
	e.start()
	if checkoutScope(t, e, e.alpha) != main || checkoutScope(t, e, e.beta) != mapped {
		t.Fatal("automatic scope changed the legacy project or worktree IDs")
	}
	if got := e.must(e.beta, "", "read", claim); !strings.Contains(got.Raw, claim) {
		t.Fatalf("legacy claim not found: %s", got.Raw)
	}
	if got := e.must(e.alpha, "", "resume", task.Task.ID); !strings.Contains(got.Raw, task.Task.ID) {
		t.Fatalf("legacy task not found: %s", got.Raw)
	}
}
