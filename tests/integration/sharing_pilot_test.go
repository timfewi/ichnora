package integration

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/mcpbridge"
	"github.com/timfewi/ichnora/internal/server"
)

func sharingProjects(t *testing.T, e *testEnv) (core.Project, []core.Project, core.Project) {
	t.Helper()
	mirror := filepath.Join(e.ws, "mirror")
	unrelated := filepath.Join(e.ws, "unrelated")
	mkRepo(t, mirror, strings.Repeat("c", 40))
	mkRepo(t, unrelated, strings.Repeat("d", 40))
	enroll := func(dir string) core.Project {
		t.Helper()
		var p core.Project
		e.must(e.root, "", "enroll", dir).into(t, &p)
		if len(p.Roots) != 1 || p.Roots[0].Path != dir {
			t.Fatalf("expected a manual-only synthetic project at %s: %+v", dir, p)
		}
		return p
	}
	owner := enroll(e.alpha)
	optedIn := []core.Project{enroll(e.beta), enroll(mirror)}
	control := enroll(unrelated)
	return owner, optedIn, control
}

func TestCuratedSharingPilot(t *testing.T) {
	e := newEnv(t, nil)
	owner, optedIn, control := sharingProjects(t, e)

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

	srv := mcpbridge.Server("test", server.Client{Socket: e.cfg.AgentSocket})
	cs, closeSession := connectMCP(t, t.Context(), srv, &mcp.Implementation{Name: "sharing-pilot", Version: "1"})
	defer closeSession()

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

func TestSharingIsolation(t *testing.T) {
	for _, target := range []string{"project", "space"} {
		t.Run(target+"/rationale-only", func(t *testing.T) { checkSharingIsolation(t, target, false) })
		t.Run(target+"/checkpoint", func(t *testing.T) { checkSharingIsolation(t, target, true) })
	}
}

// grant shares a claim with one project, directly or through a space that
// contains only this project.
func (e *testEnv) grant(target, claim string, p core.Project) core.Share {
	e.t.Helper()
	args := []string{"share", claim, "--to", p.ID}
	if target == "space" {
		e.must(e.root, "", "space", "add", p.Name, "--path", p.Roots[0].Path)
		args = []string{"share", claim, "--space", p.Name}
	}
	var grant core.Share
	e.must(e.root, "", args...).into(e.t, &grant)
	return grant
}

func checkSharingIsolation(t *testing.T, target string, checkpoint bool) {
	e := newEnv(t, nil)
	owner, recipients, control := sharingProjects(t, e)
	const marker = "quartz"
	const literal = "clm_example"
	const unknown = "clm_1234567890abcdef12345678"
	source := e.captureIDs(e.alpha, contract.ClaimInput{
		Kind: "decision", Title: "Quartz cache rule", ExpiresAt: futureExpiry(),
		Body: "For fixture v1, hash the contents. Excludes v2.",
	})[0]
	type observer struct {
		project     core.Project
		local, task string
	}
	var viewers []observer
	for _, p := range append(recipients, control) {
		dir := p.Roots[0].Path
		local := e.captureIDs(dir,
			contract.ClaimInput{Kind: "decision", Title: "Receiver choice", Rationale: "Use " + literal + " and " + source + " or " + unknown, ExpiresAt: futureExpiry()},
			contract.ClaimInput{Kind: "decision", Title: "Receiver fallback", ExpiresAt: futureExpiry()})[0]
		cp := contract.Checkpoint{Decisions: []string{local}, NextAction: "Review " + literal}
		if checkpoint {
			cp.NextAction += " and " + source
		}
		var task contract.TaskResult
		e.must(dir, checkpointJSON(t, cp), "task", "create", "--title", "Review", "--checkpoint-stdin").into(t, &task)
		viewers = append(viewers, observer{p, local, task.Task.ID})
	}
	srv := mcpbridge.Server("test", server.Client{Socket: e.cfg.AgentSocket})
	cs, closeSession := connectMCP(t, t.Context(), srv, &mcp.Implementation{Name: "isolation", Version: "1"})
	defer closeSession()

	// Compare stable projections across private writes, revocation and erasure.
	// Keep request times and generation-dependent cursors out of the comparison.
	type projection struct {
		local, timeline, next string
		totals                contract.Totals
		order                 [2]string
	}
	type access struct {
		project string
		visible bool
	}
	snapshots := map[access]projection{}
	check := func(stage string, first, second bool) {
		t.Helper()
		for i, v := range viewers {
			dir := v.project.Roots[0].Path
			visible := []bool{first, second, false}[i]
			read := e.must(dir, "", "read", v.local)
			timeline := e.must(dir, "", "timeline", v.local)
			wantID := "[unavailable]"
			if visible {
				wantID = source
			}
			wantText := "Use " + literal + " and " + wantID + " or [unavailable]"
			for _, r := range []result{read, timeline} {
				if !strings.Contains(r.Raw, wantText) || strings.Contains(r.Raw, source) != visible || strings.Contains(r.Raw, unknown) {
					t.Fatalf("%s %s: unexpected text projection %s", stage, dir, r.Raw)
				}
			}
			var resume contract.ResumeResult
			e.must(dir, "", "resume", v.task).into(t, &resume)
			if strings.Contains(resume.NextAction, source) != (checkpoint && visible) || !strings.Contains(resume.NextAction, literal) {
				t.Fatalf("%s %s: resume %q", stage, dir, resume.NextAction)
			}
			ev := e.cli(dir, "", "evidence", source)
			if visible && !ev.OK || !visible && ev.errCode() != contract.CodeNotFound {
				t.Fatalf("%s %s: evidence %s", stage, dir, ev.Raw)
			}
			var wantIDs []string
			if visible {
				wantIDs = []string{v.local}
			}
			for _, q := range []string{source, strings.TrimPrefix(source, "clm_")} {
				got := e.search(dir, q, "--view", "all")
				if !slices.Equal(ids(got.Items), wantIDs) || got.Totals != (contract.Totals{Working: len(wantIDs)}) {
					t.Fatalf("%s %s: unexpected matches for %q: %+v", stage, dir, q, got)
				}
			}
			query := "receiver " + source
			page := e.search(dir, query, "--limit", "1", "--view", "all")
			if len(page.Items) != 1 || page.NextCursor == "" || page.Totals.Working != 2 {
				t.Fatalf("%s %s: invalid first page %+v", stage, dir, page)
			}
			last := e.search(dir, query, "--limit", "1", "--view", "all", "--cursor", page.NextCursor)
			if len(last.Items) != 1 || last.NextCursor != "" || last.Totals != page.Totals || last.Items[0].ID == page.Items[0].ID {
				t.Fatalf("%s %s: invalid continuation %+v", stage, dir, last)
			}
			order := [2]string{page.Items[0].ID, last.Items[0].ID}
			if !slices.Contains(order[:], v.local) {
				t.Fatalf("%s: mixed query lost visible match", stage)
			}
			snapshot := projection{string(read.Result), string(timeline.Result), resume.NextAction, page.Totals, order}
			key := access{v.project.ID, visible}
			if prior, ok := snapshots[key]; ok && prior != snapshot {
				t.Fatalf("%s %s: stable projection changed: %+v vs %+v", stage, dir, prior, snapshot)
			}
			snapshots[key] = snapshot
			cli := e.must(dir, "", "context", marker)
			var status struct{ Scope contract.ScopeInfo }
			recallMCP(t, t.Context(), cs, "memory_status", map[string]any{}, &status)
			if status.Scope.ProjectID != v.project.ID || status.Scope.Worktree != v.project.Roots[0].Worktree {
				t.Fatalf("%s: unexpected scope %+v", stage, status.Scope)
			}
			var context contract.ContextResult
			raw := recallMCP(t, t.Context(), cs, "memory_context", contract.ContextRequest{Query: marker}, &context)
			if raw != cli.Raw || strings.Contains(raw, source) != visible || strings.Contains(raw, "Private quartz") {
				t.Fatalf("%s %s: context %s", stage, dir, raw)
			}
			var found contract.SearchResult
			recallMCP(t, t.Context(), cs, "memory_search", contract.SearchRequest{Query: query, View: "all"}, &found)
			if !slices.Equal(ids(found.Items), order[:]) || found.Totals != page.Totals {
				t.Fatalf("%s %s: CLI and MCP disagree", stage, dir)
			}
		}
	}

	check("before grants", false, false)
	var grants []core.Share
	for _, p := range recipients {
		grants = append(grants, e.grant(target, source, p))
	}
	check("both granted", true, true)
	e.seedStoredTurn(owner.ID, "private", "", "Private quartz change "+unknown)
	if result := e.search(e.alpha, marker, "--view", "all"); find(result.Items, source) == nil {
		t.Fatal("owner lost the shared claim")
	}
	check("private edit", true, true)
	e.must(e.root, "", "withdraw", owner.ID)
	check("withdrawn", false, false)
	if e.enroll(e.alpha) != owner.ID {
		t.Fatal("owner identity changed")
	}
	check("re-enrolled", true, true)

	// cli changes process cwd. Use the admin socket directly for the concurrent
	// writer so the reader remains in the first recipient throughout.
	cursor := e.search(e.beta, "receiver", "--limit", "1").NextCursor
	if cursor == "" {
		t.Fatal("expected a pre-revocation cursor")
	}
	done := make(chan *contract.Error, 1)
	go func() {
		client := server.Client{Socket: e.cfg.AdminSocket}
		_, err := client.Call(t.Context(), "revoke", contract.AdminRequest{ShareID: grants[0].ID})
		done <- err
	}()
	var read contract.ReadResult
	response := e.cli(e.beta, "", "read", viewers[0].local, source)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	response.into(t, &read)
	if len(read.Records) == 0 || read.Records[0].ID != viewers[0].local || strings.Contains(string(read.Records[0].Data), source) != (len(read.Records) == 2) {
		t.Fatal("one request mixed pre- and post-revocation snapshots")
	}
	if got := e.cli(e.beta, "", "search", "receiver", "--limit", "1", "--cursor", cursor); got.errCode() != contract.CodeCursorExpired {
		t.Fatalf("pre-revocation cursor survived: %s", got.Raw)
	}
	check("first revoked", false, true)
	e.must(e.root, "", "revoke", grants[1].ID)
	check("both revoked", false, false)
	deleteClaim(t, e, source)
	if got := e.cli(e.alpha, "", "evidence", source); got.errCode() != contract.CodeNotFound {
		t.Fatal("deleted source is still available to the owner")
	}
	check("deleted", false, false)
	e.stop()
	e.start()
	check("restart", false, false)
}
