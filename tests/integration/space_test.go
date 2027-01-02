package integration

import (
	"database/sql"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/core"
	"github.com/timfewi/ichnora/internal/service"
)

func (e *testEnv) spaces(args ...string) []core.Space {
	e.t.Helper()
	var out core.SpacesResult
	e.must(e.root, "", append([]string{"space"}, args...)...).into(e.t, &out)
	return out.Spaces
}

func (e *testEnv) sees(dir, claim string) bool {
	e.t.Helper()
	r := e.cli(dir, "", "evidence", claim)
	if !r.OK && r.errCode() != contract.CodeNotFound {
		e.t.Fatalf("evidence in %s: %s", dir, r.Raw)
	}
	return r.OK
}

func TestSpaceMembershipFollowsItsRule(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	group := filepath.Join(e.ws, "group")
	inside, lookalike, late := filepath.Join(group, "one"), filepath.Join(e.ws, "group-two"), filepath.Join(group, "late")
	for i, dir := range []string{inside, lookalike, late} {
		mkRepo(t, dir, strings.Repeat(string(rune('c'+i)), 40))
	}
	e.enroll(inside)
	e.enroll(lookalike)
	linked := filepath.Join(group, "linked")
	linkedCheckout(t, lookalike, linked)

	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Time zone is UTC", ExpiresAt: futureExpiry()})[0]
	if got := e.spaces("list"); len(got) != 0 || e.sees(inside, claim) {
		t.Fatalf("spaces must be off by default: %+v", got)
	}
	e.spaces("add", "all")
	e.spaces("add", "team", "--path", group)
	var team, all core.Share
	e.must(e.root, "", "share", claim, "--space", "team").into(t, &team)
	want := func(stage string, visible map[string]bool) {
		t.Helper()
		for dir, ok := range visible {
			if e.sees(dir, claim) != ok {
				t.Errorf("%s: visibility in %s must be %t", stage, dir, ok)
			}
		}
	}
	// A linked worktree below the path does not make its project a member.
	want("team", map[string]bool{e.alpha: true, inside: true, lookalike: false, linked: false, e.beta: false})
	e.enroll(late)
	want("joined later", map[string]bool{late: true})
	members := e.spaces("list")
	if len(members) != 2 || !slices.Equal(members[1].Projects, []string{"late", "one"}) || members[1].Claims != 1 || members[0].Claims != 0 {
		t.Fatalf("unexpected spaces: %+v", members)
	}

	e.must(e.root, "", "share", claim, "--space", "all").into(t, &all)
	want("all", map[string]bool{inside: true, lookalike: true, linked: true, e.beta: true})
	e.must(e.root, "", "revoke", all.ID)
	want("one grant left", map[string]bool{inside: true, lookalike: false, e.beta: false})
	e.spaces("remove", "team")
	want("removed", map[string]bool{e.alpha: true, inside: false, late: false})
	e.spaces("add", "team", "--path", group)
	want("same name again", map[string]bool{inside: false})

	for _, args := range [][]string{
		{"share", claim}, {"share", claim, "--to", "one", "--space", "all"}, {"share", claim, "--space", "missing"},
		{"space", "add", "team", "--path", e.ws}, {"space", "add", "bad name"}, {"space", "add", "x", "--path", group + "/missing"},
		{"space", "add", "x", "--path", filepath.Join(inside, ".git/HEAD")},
		{"space", "remove", "missing"}, {"space", "rename", "team"},
	} {
		if r := e.cli(e.root, "", args...); r.OK {
			t.Errorf("%v must fail: %s", args, r.Raw)
		}
	}
}

func TestSpacePathFollowsLinks(t *testing.T) {
	e := newEnv(t, nil)
	team, other := filepath.Join(e.ws, "team"), filepath.Join(e.ws, "other")
	for i, dir := range []string{filepath.Join(team, "one"), filepath.Join(other, "two")} {
		mkRepo(t, dir, strings.Repeat(string(rune('c'+i)), 40))
		e.enroll(dir)
	}
	if err := os.Mkdir(filepath.Join(team, "sub"), 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(other, "link")
	if err := os.Symlink(filepath.Join(team, "sub"), link); err != nil {
		t.Fatal(err)
	}
	e.spaces("add", "a", "--path", link+"/..")
	e.must(link, "", "space", "add", "b", "--path", "..")
	e.spaces("add", "c", "--path", "/")
	got := e.spaces("list")
	for i, want := range [][]string{{"one"}, {"one"}, {"one", "two"}} {
		if !slices.Equal(got[i].Projects, want) {
			t.Errorf("space %s covers %v, want %v", got[i].Name, got[i].Projects, want)
		}
	}
}

func TestSpacesNeedTheOwner(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	claim := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "note", Title: "Private"})[0]
	e.spaces("add", "all")
	for _, args := range [][]string{{"space", "list"}, {"space", "add", "mine"}, {"space", "remove", "all"}, {"share", claim, "--space", "all"}} {
		if r := e.cli(e.alpha, "", append(args, "--admin-socket", e.cfg.AgentSocket)...); r.errCode() != contract.CodeForbidden {
			t.Errorf("%v on the agent socket: %s", args, r.Raw)
		}
	}
}

func TestProjectMatchesComeBeforeSharedOnes(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta)
	expiry := futureExpiry()
	shared := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Release tags are signed with the team key", ExpiresAt: expiry})[0]
	e.spaces("add", "system")
	e.must(e.root, "", "share", shared, "--space", "system")

	weak := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Nightly job", Body: "It skips the release branch.", ExpiresAt: expiry})[0]
	found := e.search(e.beta, "how are release tags signed")
	if !slices.Equal(ids(found.Items), []string{shared, weak}) || found.Items[0].WeakMatch || !found.Items[1].WeakMatch {
		t.Fatalf("a shared match must not hide a weaker project match: %+v", found.Items)
	}
	if got := found.Items[0].Provenance.SharedFrom; got != "shared claim from space system" {
		t.Errorf("shared_from = %q", got)
	}
	if err := os.Chdir(e.beta); err != nil {
		t.Fatal(err)
	}
	if r := e.cli(e.beta, `{"query":"how are release tags signed"}`, "recall"); r.Code != 0 || strings.Contains(r.Raw, "clm_") {
		t.Errorf("prompt recall must add neither shared nor weak claims: %s", r.Raw)
	}

	own := e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Release tags stay unsigned here, no key is signed in", ExpiresAt: expiry})[0]
	if r := e.cli(e.beta, `{"query":"release tags signed key"}`, "recall"); r.Code != 0 || !strings.Contains(r.Raw, own) || strings.Contains(r.Raw, shared) {
		t.Errorf("prompt recall must add the project's own claim only: %s", r.Raw)
	}
	if got := ids(e.search(e.beta, "release tags signed key").Items); !slices.Equal(got, []string{own, shared}) {
		t.Fatalf("the project's own claim must come first: %v", got)
	}
	e.captureIDs(e.beta, contract.ClaimInput{Kind: "decision", Title: "Backup window", ExpiresAt: expiry})
	if got := e.search(e.beta, "backup window signed"); len(got.Items) != 1 || got.Items[0].Provenance.SharedFrom != "" {
		t.Fatalf("a weaker shared match must stay out: %+v", got.Items)
	}
}

func TestDerivativesFollowSpaceMembership(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	group := filepath.Join(e.ws, "group")
	member := filepath.Join(group, "member")
	mkRepo(t, member, strings.Repeat("c", 40))
	var project core.Project
	e.must(e.root, "", "enroll", member).into(t, &project)
	source := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Time zone is UTC", ExpiresAt: futureExpiry()})[0]
	e.spaces("add", "group", "--path", group)
	var viaSpace, direct core.Share
	e.must(e.root, "", "share", source, "--space", "group").into(t, &viaSpace)
	local := e.captureIDs(member, contract.ClaimInput{Kind: "summary", Title: "Log times are UTC", DerivedFrom: []string{source}})[0]
	revision, dir := int64(1), member
	expect := func(stage, status string, changed bool) {
		t.Helper()
		var read contract.ReadResult
		e.must(dir, "", "read", local).into(t, &read)
		if changed {
			revision++
		}
		if r := read.Records[0]; r.Status != status || r.Revision != revision {
			t.Fatalf("%s: got %s at revision %d, want %s at %d", stage, r.Status, r.Revision, status, revision)
		}
	}
	move := func(to string) {
		t.Helper()
		if err := os.Rename(dir, to); err != nil {
			t.Fatal(err)
		}
		args := []string{"relocate", "preview", project.ID, "--map", project.Roots[0].Worktree + "=" + to}
		var plan struct{ Confirm string }
		e.must(e.root, "", args...).into(t, &plan)
		args[1] = "apply"
		e.must(e.root, "", append(args, "--confirm", plan.Confirm)...)
		dir = to
	}
	expect("shared", "inferred", false)
	e.must(e.root, "", "share", source, "--to", project.ID).into(t, &direct)
	expect("overlapping grant", "inferred", false)
	e.must(e.root, "", "revoke", direct.ID)
	expect("overlap ended", "inferred", false)
	move(filepath.Join(e.ws, "outside"))
	expect("moved out", "unsupported", true)
	move(member)
	expect("moved back", "inferred", true)
	e.spaces("remove", "group")
	expect("space removed", "unsupported", true)
}

func TestMoveSwapsVisiblePremises(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	left, right := filepath.Join(e.ws, "left"), filepath.Join(e.ws, "right")
	if err := os.Mkdir(right, 0o700); err != nil {
		t.Fatal(err)
	}
	from, to := filepath.Join(left, "member"), filepath.Join(right, "member")
	mkRepo(t, from, strings.Repeat("c", 40))
	var project core.Project
	e.must(e.root, "", "enroll", from).into(t, &project)
	expiry := futureExpiry()
	sources := e.captureIDs(e.alpha,
		contract.ClaimInput{Kind: "decision", Title: "Time zone is UTC", ExpiresAt: expiry},
		contract.ClaimInput{Kind: "decision", Title: "Ports start at 9000", ExpiresAt: expiry})
	e.spaces("add", "left", "--path", left)
	e.spaces("add", "right", "--path", right)
	e.must(e.root, "", "share", sources[0], "--space", "left")
	e.must(e.root, "", "share", sources[1], "--space", "right")
	var direct core.Share
	e.must(e.root, "", "share", sources[1], "--to", project.ID).into(t, &direct)
	derive := func(title string, premises ...string) string {
		return e.captureIDs(from, contract.ClaimInput{Kind: "summary", Title: title, DerivedFrom: premises})[0]
	}
	first, second := derive("Logs use UTC", sources[0]), derive("The gateway uses port 9001", sources[1])
	both := derive("Gateway logs use UTC on port 9001", first, second)
	e.must(e.root, "", "revoke", direct.ID)
	revisions := [3]int64{}
	expect := func(dir string, want ...string) {
		t.Helper()
		for i, id := range []string{first, second, both} {
			var read contract.ReadResult
			e.must(dir, "", "read", id).into(t, &read)
			if got := read.Records[0].Status; got != want[i] {
				t.Errorf("%s: claim %d is %s, want %s", dir, i, got, want[i])
			}
			if was, now := revisions[i], read.Records[0].Revision; was != 0 && now != was+1 {
				t.Errorf("%s: claim %d went from revision %d to %d, want one step", dir, i, was, now)
			}
			revisions[i] = read.Records[0].Revision
		}
	}
	expect(from, "inferred", "unsupported", "inferred")
	if err := os.Rename(from, to); err != nil {
		t.Fatal(err)
	}
	args := []string{"relocate", "preview", project.ID, "--map", project.Roots[0].Worktree + "=" + to}
	var plan struct{ Confirm string }
	e.must(e.root, "", args...).into(t, &plan)
	args[1] = "apply"
	e.must(e.root, "", append(args, "--confirm", plan.Confirm)...)
	expect(to, "unsupported", "inferred", "inferred")
}

func TestDerivativeFollowsAnIndirectPremise(t *testing.T) {
	e := newEnv(t, nil)
	e.enroll(e.alpha)
	e.enroll(e.beta)
	source := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Time zone is UTC", ExpiresAt: futureExpiry()})[0]
	summary := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "summary", Title: "All clocks use UTC", DerivedFrom: []string{source}})[0]
	e.spaces("add", "system")
	e.must(e.root, "", "share", summary, "--space", "system")
	var grant core.Share
	share := func() { e.must(e.root, "", "share", source, "--space", "system").into(t, &grant) }
	share()
	local := e.captureIDs(e.beta, contract.ClaimInput{Kind: "summary", Title: "Logs use UTC", DerivedFrom: []string{summary}})[0]
	expect := func(stage, status string) {
		t.Helper()
		var read contract.ReadResult
		e.must(e.beta, "", "read", local).into(t, &read)
		if got := read.Records[0].Status; got != status {
			t.Errorf("%s: got %s, want %s", stage, got, status)
		}
	}
	expect("both shared", "inferred")
	e.must(e.root, "", "revoke", grant.ID)
	expect("source hidden", "unsupported")
	share()
	expect("source shared again", "inferred")
}

func TestDerivativeFollowsPremisesAcrossProjects(t *testing.T) {
	e := newEnv(t, nil)
	alpha, beta := e.enroll(e.alpha), e.enroll(e.beta)
	expiry := futureExpiry()
	base := e.captureIDs(e.beta,
		contract.ClaimInput{Kind: "decision", Title: "Time zone is UTC", ExpiresAt: expiry},
		contract.ClaimInput{Kind: "decision", Title: "Ports start at 9000", ExpiresAt: expiry})
	share := func(claim, to string) string {
		var grant core.Share
		e.must(e.root, "", "share", claim, "--to", to).into(t, &grant)
		return grant.ID
	}
	derive := func(dir, title string, premises ...string) string {
		return e.captureIDs(dir, contract.ClaimInput{Kind: "summary", Title: title, DerivedFrom: premises})[0]
	}
	baseGrant := share(base[0], alpha)
	middle := derive(e.alpha, "Logs use UTC", base[0])
	middleGrant := share(middle, beta)
	mixed := derive(e.beta, "Gateway logs use UTC on port 9001", middle, base[1])
	share(mixed, alpha)
	last := derive(e.alpha, "Gateway reports use UTC", mixed)
	expect := func(stage, status string) {
		t.Helper()
		var read contract.ReadResult
		e.must(e.alpha, "", "read", last).into(t, &read)
		if got := read.Records[0].Status; got != status {
			t.Errorf("%s: got %s, want %s", stage, got, status)
		}
	}
	e.must(e.root, "", "revoke", middleGrant)
	expect("own premise remains", "inferred")
	e.must(e.root, "", "revoke", baseGrant)
	expect("no visible premise left", "unsupported")
}

func TestDerivativeFollowsAnotherProjectsPremise(t *testing.T) {
	e := newEnv(t, nil)
	var dirs, projects []string
	for i, name := range []string{"one", "two", "three"} {
		dir := filepath.Join(e.ws, name)
		mkRepo(t, dir, strings.Repeat(string(rune('c'+i)), 40))
		dirs, projects = append(dirs, dir), append(projects, e.enroll(dir))
	}
	decide := func(dir, title string) string {
		return e.captureIDs(dir, contract.ClaimInput{Kind: "decision", Title: title, ExpiresAt: futureExpiry()})[0]
	}
	derive := func(dir, title string, premises ...string) string {
		return e.captureIDs(dir, contract.ClaimInput{Kind: "summary", Title: title, DerivedFrom: premises})[0]
	}
	share := func(claim, to string) string {
		var grant core.Share
		e.must(e.root, "", "share", claim, "--to", to).into(t, &grant)
		return grant.ID
	}
	base := decide(dirs[0], "Time zone is UTC")
	baseGrant := share(base, projects[1])
	share(base, projects[2])
	middle := derive(dirs[1], "Logs use UTC", base)
	share(middle, projects[0])
	middleGrant := share(middle, projects[2])
	mixed := derive(dirs[2], "Gateway logs use UTC on port 9001", middle, decide(dirs[2], "Ports start at 9000"))
	share(mixed, projects[0])
	last := derive(dirs[0], "Gateway reports use UTC", mixed)
	expect := func(stage, dir, claim, status string, revision int64) {
		t.Helper()
		var read contract.ReadResult
		e.must(dir, "", "read", claim).into(t, &read)
		if r := read.Records[0]; r.Status != status || r.Revision != revision {
			t.Errorf("%s: got %s at revision %d, want %s at %d", stage, r.Status, r.Revision, status, revision)
		}
	}
	e.must(e.root, "", "revoke", middleGrant)
	var read contract.ReadResult
	e.must(dirs[2], "", "read", mixed).into(t, &read)
	kept := read.Records[0].Revision
	e.must(dirs[0], "", "read", last).into(t, &read)
	before := read.Records[0].Revision
	e.must(e.root, "", "revoke", baseGrant)
	expect("middle lost its premise", dirs[1], middle, "unsupported", 2)
	expect("only visible path lost", dirs[0], last, "unsupported", before+1)
	expect("independent support unchanged", dirs[2], mixed, "inferred", kept)
	share(base, projects[1])
	expect("premise restored", dirs[0], last, "inferred", before+2)
}

func TestIndirectChangesReachTheirDerivatives(t *testing.T) {
	e := newEnv(t, nil)
	alpha, beta := e.enroll(e.alpha), e.enroll(e.beta)
	derive := func(dir, title string, premises ...string) string {
		return e.captureIDs(dir, contract.ClaimInput{Kind: "summary", Title: title, DerivedFrom: premises})[0]
	}
	share := func(claim, to string) string {
		var grant core.Share
		e.must(e.root, "", "share", claim, "--to", to).into(t, &grant)
		return grant.ID
	}
	base := e.captureIDs(e.alpha, contract.ClaimInput{Kind: "decision", Title: "Time zone is UTC", ExpiresAt: futureExpiry()})[0]
	grant := share(base, beta)
	middle := derive(e.alpha, "Logs use UTC", base)
	share(middle, beta)
	remote := derive(e.beta, "Gateway logs use UTC", middle)
	share(remote, alpha)
	last := derive(e.alpha, "Reports use UTC", remote, base)
	db, err := sql.Open("ichnora_sqlite3", "file:"+filepath.Join(e.state, service.DatabaseName)+"?mode=ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	expect := func(claim string, want ...string) {
		t.Helper()
		var got string
		if err := db.QueryRow(`SELECT group_concat(action, ' ' ORDER BY revision) FROM claim_changes WHERE claim_id = ?`, claim).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != strings.Join(want, " ") {
			t.Errorf("recorded %q, want %q", got, want)
		}
	}
	e.must(e.root, "", "revoke", grant)
	expect(remote, "created", "support_lost")
	expect(last, "created", "support_lost")
	share(base, beta)
	expect(remote, "created", "support_lost", "support_restored")
	expect(last, "created", "support_lost", "support_restored")
}
