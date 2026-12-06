package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"
)

func TestCuratedSharingPilot(t *testing.T) {
	e := newEnv(t, nil)
	mirror := filepath.Join(e.ws, "mirror")
	unrelated := filepath.Join(e.ws, "unrelated")
	mkRepo(t, mirror, strings.Repeat("c", 40))
	mkRepo(t, unrelated, strings.Repeat("d", 40))
	enroll := func(dir string) core.Project {
		t.Helper()
		var p core.Project
		e.must(e.root, "", "enroll", dir).into(t, &p)
		if len(p.Roots) != 1 || p.Roots[0].Path != dir || p.Collect || p.Recall {
			t.Fatalf("expected a manual-only synthetic project at %s: %+v", dir, p)
		}
		return p
	}
	owner := enroll(e.alpha)
	optedIn := []core.Project{enroll(e.beta), enroll(mirror)}
	control := enroll(unrelated)

	ids := e.captureIDs(e.alpha,
		contract.ClaimInput{
			Kind:      "decision",
			Title:     "Portable cache key for fixture format v1",
			Body:      "For fixture format v1, include the input content digest in the cache key. This does not cover v2.",
			ExpiresAt: time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339),
		},
		contract.ClaimInput{Kind: "note", Title: "Private cache key draft (not reviewed for sharing)"},
	)
	shared, private := ids[0], ids[1]

	srv := mcpbridge.Server("test", server.Client{Socket: e.cfg.AgentSocket}, func() *contract.SessionHint { return nil })
	st, ct := mcp.NewInMemoryTransports()
	ss, err := srv.Connect(t.Context(), st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "sharing-pilot", Version: "1"}, nil).Connect(t.Context(), ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()

	lookup := func(p core.Project) contract.SearchResult {
		t.Helper()
		if err := os.Chdir(p.Roots[0].Path); err != nil {
			t.Fatal(err)
		}
		var status struct {
			Scope *contract.ScopeInfo `json:"scope"`
		}
		recallMCP(t, t.Context(), cs, "memory_status", map[string]any{}, &status)
		if status.Scope == nil || status.Scope.ProjectID != p.ID || status.Scope.Worktree != p.Roots[0].Worktree {
			t.Fatalf("expected MCP scope %s/%s: %+v", p.ID, p.Roots[0].Worktree, status.Scope)
		}
		var found contract.SearchResult
		recallMCP(t, t.Context(), cs, "memory_search", contract.SearchRequest{Query: "cache key"}, &found)
		return found
	}
	if found := lookup(owner); find(found.Items, shared) == nil || find(found.Items, private) == nil {
		t.Fatalf("both claims must be searchable by the owner: %+v", found.Items)
	}

	checkLookup := func(p core.Project, wantShared bool) {
		t.Helper()
		found := lookup(p)
		item := find(found.Items, shared)
		if (item != nil) != wantShared || find(found.Items, private) != nil {
			t.Fatalf("project %s, shared visibility want %t (private must be absent): %+v", p.Name, wantShared, found.Items)
		}
		if item != nil && (item.Group != "working" || item.Applicability != "durable" || item.Provenance.SharedFrom == "" ||
			!strings.Contains(item.Preview, "include the input content digest in the cache key") || !strings.Contains(item.Preview, "does not cover v2")) {
			t.Fatalf("lookup must answer what belongs in the v1 cache key and preserve the applicability limit: %+v", item)
		}
	}

	var grants []core.Share
	for _, p := range optedIn {
		checkLookup(p, false)
		var grant core.Share
		e.must(e.root, "", "share", shared, "--to", p.ID).into(t, &grant)
		grants = append(grants, grant)
	}
	for _, p := range optedIn {
		checkLookup(p, true)
	}
	checkLookup(control, false)

	e.must(e.root, "", "revoke", grants[0].ID)
	checkLookup(optedIn[0], false)
	checkLookup(optedIn[1], true)
	checkLookup(control, false)
	e.must(e.root, "", "revoke", grants[1].ID)
	checkLookup(optedIn[1], false)
}
