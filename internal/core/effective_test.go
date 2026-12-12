package core

import (
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

func syntheticCore(t testing.TB) (*Core, Caller) {
	t.Helper()
	root := t.TempDir()
	workspace := filepath.Join(root, "workspace")
	project := filepath.Join(workspace, "fixture")
	if err := os.MkdirAll(filepath.Join(project, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	st, err := store.Open(t.Context(), filepath.Join(root, "fixture.db"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, err := (config.Config{WorkspaceRoots: []string{workspace}, StateDir: filepath.Join(root, "state"), AgentSocket: filepath.Join(root, "a.sock"), AdminSocket: filepath.Join(root, "b.sock")}).WithDefaults()
	if err != nil {
		t.Fatal(err)
	}
	c := New(st, cfg, make([]byte, 32), slog.New(slog.NewTextHandler(io.Discard, nil)))
	caller := Caller{Cwd: project, Roles: map[contract.Role]bool{contract.RoleReader: true, contract.RoleCapture: true, contract.RoleAdmin: true}}
	if _, err := c.Enroll(t.Context(), caller, contract.AdminRequest{Path: project}); err != nil {
		t.Fatal(err)
	}
	return c, caller
}

func TestRetroactiveDecisionKnowledge(t *testing.T) {
	c, user := syntheticCore(t)
	ctx := t.Context()
	date := func(day int) time.Time { return time.Date(2026, time.March, day, 0, 0, 0, 0, time.UTC) }
	stamp := func(day int) string { return date(day).Format(time.RFC3339) }
	now := date(1)
	c.Now = func() time.Time { return now }
	write := func(contents string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(user.Cwd, "deploy"), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write("8080")
	capture := func(title string, day int, prior, conflicts []string) string {
		t.Helper()
		result, err := c.Capture(ctx, user, contract.CaptureRequest{Claims: []contract.ClaimInput{{Kind: "decision", Title: title, ValidFrom: stamp(day), Supersedes: prior, Contradicts: conflicts, Depends: []contract.Ref{{Kind: "file", Path: "deploy"}}}}})
		if err != nil {
			t.Fatal(err)
		}
		return result.IDs[0]
	}
	a := capture("Port 8080", 1, nil, nil)
	now = date(10)
	b := capture("Port 9090", 5, []string{a}, nil)
	now = date(11)
	check := func(day, known int, want string) *contract.TimelineResult {
		t.Helper()
		r, _, err := c.Timeline(ctx, user, contract.TimelineRequest{ID: a, KnownAt: stamp(known), ValidAt: stamp(day)})
		if err != nil || len(r.Assertions) != 1 || r.Assertions[0].ID != want || r.Assertions[0].Validity != "declared" || r.Verification != "unknown" {
			t.Fatalf("day=%d known=%d: %+v %v", day, known, r, err)
		}
		if known < 10 && (strings.Contains(mustJSON(r), b) || strings.Contains(mustJSON(r), "9090")) {
			t.Fatal("future replacement leaked into earlier view")
		}
		return r
	}
	check(6, 7, a)
	check(6, 11, b)
	check(4, 11, a)
	check(5, 10, b)
	write("9999")
	check(6, 7, a)
	if r, _, err := c.Evidence(ctx, user, contract.EvidenceRequest{ID: b}); err != nil || r.Applicability != "stale" {
		t.Fatalf("expected current digest mismatch: %+v %v", r, err)
	}
	if _, _, err := c.Timeline(ctx, user, contract.TimelineRequest{ID: b, KnownAt: stamp(7), ValidAt: stamp(6)}); err == nil {
		t.Fatal("future subject visible")
	}
	conflict := capture("Port 7070", 5, nil, []string{b})
	if r := check(6, 10, b); r.Assertions[0].Conflict || strings.Contains(mustJSON(r), conflict) {
		t.Fatal("future conflict leaked")
	}
	if r := check(6, 11, b); !r.Assertions[0].Conflict {
		t.Fatal("known conflict hidden")
	}
	// A second transaction at the same clock reading still has a later sequence.
	if _, err := c.Update(ctx, user, contract.UpdateRequest{ID: b, Status: "disputed", Reason: "disagreement"}); err != nil {
		t.Fatal(err)
	}
	r := check(6, 11, b)
	if r.Assertions[0].Status != "disputed" || r.Entries[len(r.Entries)-1].Sequence <= r.Entries[len(r.Entries)-2].Sequence {
		t.Fatal("equal timestamps lost order")
	}
}

func TestValidityBoundariesAndAdvisoryReview(t *testing.T) {
	c, user := syntheticCore(t)
	ctx := t.Context()
	start := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	now := start.Add(-time.Nanosecond)
	calls := 0
	c.Now = func() time.Time { calls++; return now }
	from := "2026-03-01T01:00:00+01:00"
	end := "2026-03-02T00:00:00Z"
	input := contract.ClaimInput{Kind: "decision", Title: "Provisional", ValidFrom: from, ReviewDueAt: from, ExpiresAt: end}
	captured, err := c.Capture(ctx, user, contract.CaptureRequest{Claims: []contract.ClaimInput{input}})
	if err != nil {
		t.Fatal(err)
	}
	id := captured.IDs[0]
	for _, invalid := range []contract.ClaimInput{
		{Kind: "decision", Title: "empty", ValidFrom: from, ExpiresAt: from},
		{Kind: "decision", Title: "backwards", ValidFrom: end, ExpiresAt: from},
		{Kind: "decision", Title: "premature", ValidFrom: from, Supersedes: []string{id}},
		{Kind: "decision", Title: "invalid", ReviewDueAt: "soon"},
		{Kind: "decision", Title: "out of range after UTC conversion", ValidFrom: "9999-12-31T23:59:59-05:00"},
	} {
		_, err := c.Capture(ctx, user, contract.CaptureRequest{Claims: []contract.ClaimInput{invalid}})
		var e *contract.Error
		if !errors.As(err, &e) || e.Code != contract.CodeInvalid {
			t.Fatalf("bad interval: %+v %v", invalid, err)
		}
	}
	for _, tc := range []struct {
		at      time.Time
		state   string
		due     bool
		working int
	}{
		{now, ApFuture, false, 0}, {start, ApDurable, true, 1},
		{start.Add(24*time.Hour - time.Nanosecond), ApDurable, true, 1}, {start.Add(24 * time.Hour), ApExpired, true, 0},
	} {
		now, calls = tc.at, 0
		r, _, err := c.Evidence(ctx, user, contract.EvidenceRequest{ID: id})
		if err != nil || r.Applicability != tc.state || r.ReviewDue != tc.due || calls != 1 {
			t.Fatalf("boundary %+v: %+v %v calls=%d", tc, r, err, calls)
		}
		calls = 0
		page, _, err := c.Search(ctx, user, contract.SearchRequest{})
		if err != nil || len(page.Items) != tc.working || calls != 1 {
			t.Fatalf("working: %+v %v calls=%d", page, err, calls)
		}
		page, _, err = c.Search(ctx, user, contract.SearchRequest{View: "review"})
		if err != nil || len(page.Items) != 1 {
			t.Fatalf("review: %+v %v", page, err)
		}
	}
	bare, err := c.Capture(ctx, user, contract.CaptureRequest{Claims: []contract.ClaimInput{{Kind: "decision", Title: "No start"}}})
	if err != nil {
		t.Fatal(err)
	}
	r, _, err := c.Timeline(ctx, user, contract.TimelineRequest{ID: bare.IDs[0], ValidAt: from})
	if err != nil || len(r.Assertions) != 1 || r.Assertions[0].Validity != "unknown" {
		t.Fatalf("assumed early validity: %+v %v", r, err)
	}
}

func TestFutureConflictAndExpiry(t *testing.T) {
	c, user := syntheticCore(t)
	ctx := t.Context()
	date := func(day int) string { return time.Date(2026, 3, day, 0, 0, 0, 0, time.UTC).Format(time.RFC3339) }
	day := 1
	c.Now = func() time.Time { return time.Date(2026, 3, day, 0, 0, 0, 0, time.UTC) }
	record := func(input contract.ClaimInput) string {
		r, err := c.Capture(ctx, user, contract.CaptureRequest{Claims: []contract.ClaimInput{input}})
		if err != nil {
			t.Fatal(err)
		}
		return r.IDs[0]
	}
	a := record(contract.ClaimInput{Kind: "decision", Title: "blue", ExpiresAt: date(8)})
	b := record(contract.ClaimInput{Kind: "decision", Title: "red", ValidFrom: date(3), ExpiresAt: date(5), Contradicts: []string{a}})
	for _, day = range []int{1, 3, 5} {
		page, _, err := c.Search(ctx, user, contract.SearchRequest{})
		ev, _, evErr := c.Evidence(ctx, user, contract.EvidenceRequest{ID: a})
		if err != nil || evErr != nil {
			t.Fatal(err, evErr)
		}
		if day == 3 {
			if page.Totals.Conflicts != 2 || ev.ConflictCount != 1 {
				t.Errorf("active conflict missing")
			}
		} else if page.Totals.Working != 1 || len(page.Items) != 1 || ev.ConflictCount != 0 || strings.Contains(mustJSON(page), b) {
			t.Errorf("inactive conflict affects day %d", day)
		}
	}
	day = 6
	record(contract.ClaimInput{Kind: "decision", Title: "replacement", ValidFrom: date(4), Supersedes: []string{b}})
	// The conflicting decision has its own correction timeline. Its
	// present status must not erase the earlier conflict.
	for _, tc := range []struct {
		valid, known int
		conflict     bool
	}{
		{3, 6, true}, {4, 5, true}, {4, 6, false}, {2, 6, false},
	} {
		r, _, err := c.Timeline(ctx, user, contract.TimelineRequest{ID: a, KnownAt: date(tc.known), ValidAt: date(tc.valid)})
		if err != nil || len(r.Assertions) != 1 || r.Assertions[0].Conflict != tc.conflict {
			t.Errorf("opponent at %+v: %+v %v", tc, r, err)
		}
	}
}
