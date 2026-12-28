package core

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/timfewi/ichnora/internal/config"
	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

type rootFixture struct {
	*Core
	t       testing.TB
	ws      string
	owner   Caller
	project Project
}

// newRootFixture enrolls one checkout with a single reader, so that a nested
// query on an open cursor would block instead of passing unnoticed.
func newRootFixture(t testing.TB) *rootFixture {
	t.Helper()
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f := &rootFixture{t: t, ws: filepath.Join(base, "code"),
		owner: Caller{Roles: map[contract.Role]bool{contract.RoleAdmin: true}, Cwd: base}}
	f.checkout("alpha")
	st, err := store.Open(t.Context(), filepath.Join(base, "db.sqlite"), store.Options{Readers: 1})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	cfg, err := config.Config{StateDir: filepath.Join(base, "state"), AgentSocket: "/a", AdminSocket: "/b",
		WorkspaceRoots: []string{f.ws}, PruneMissingProjects: true}.WithDefaults()
	if err != nil {
		t.Fatal(err)
	}
	f.Core = New(st, cfg, make([]byte, 32), slog.New(slog.NewTextHandler(io.Discard, nil)))
	if f.project, err = f.Enroll(t.Context(), f.owner, contract.AdminRequest{Path: filepath.Join(f.ws, "alpha")}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *rootFixture) checkout(name string) string {
	f.t.Helper()
	path := filepath.Join(f.ws, name)
	if err := os.MkdirAll(filepath.Join(path, ".git"), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0o600); err != nil {
		f.t.Fatal(err)
	}
	return path
}

func (f *rootFixture) rename(from, to string) string {
	f.t.Helper()
	target := filepath.Join(f.ws, to)
	if err := os.Rename(filepath.Join(f.ws, from), target); err != nil {
		f.t.Fatal(err)
	}
	return target
}

func (f *rootFixture) current() Project {
	f.t.Helper()
	all, err := f.Projects(context.Background(), f.owner)
	if err != nil || len(all) != 1 {
		f.t.Fatalf("projects: %+v, %v", all, err)
	}
	return all[0]
}

func TestMaintenanceMinuteAndReviewBoundary(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		f := newRootFixture(t)
		defer f.store.Close()
		ctx, cancel := context.WithCancel(t.Context())
		var scans atomic.Int64
		done := make(chan struct{})
		go func() {
			defer close(done)
			f.MaintainRoots(ctx, time.Minute, func(ctx context.Context) {
				scans.Add(1)
				if _, err := f.QuarantineMissing(ctx); err != nil {
					t.Error(err)
				}
			})
		}()
		f.rename("alpha", "moved")
		time.Sleep(time.Minute - time.Nanosecond)
		synctest.Wait()
		if scans.Load() != 0 || f.current().Quarantined {
			t.Fatal("scan ran before the minute boundary")
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		if scans.Load() != 1 || !f.current().Quarantined {
			t.Fatal("scan missed the minute boundary")
		}
		cancel()
		<-done
		since := f.current().QuarantinedSince
		time.Sleep(ReviewAfter - time.Nanosecond)
		synctest.Wait()
		if f.current().ReviewDue {
			t.Fatal("review flagged early")
		}
		time.Sleep(time.Nanosecond)
		if n, err := f.QuarantineMissing(t.Context()); err != nil || n != 0 {
			t.Fatalf("scan at the review point: %d, %v", n, err)
		}
		p := f.current()
		if !p.ReviewDue || p.QuarantinedSince != since || len(p.Roots) != 1 {
			t.Fatalf("review point must only flag the retained project: %+v", p)
		}
	})
}

// The pause is committed while a scan has already found the missing root and
// waits for the writer. The scan must observe the acknowledged pause.
func TestPauseStopsQueuedQuarantine(t *testing.T) {
	f := newRootFixture(t)
	ctx := t.Context()
	f.rename("alpha", "moved")
	entered, release := make(chan struct{}), make(chan struct{})
	blocked := make(chan error, 1)
	go func() {
		blocked <- f.store.Write(ctx, func(*sql.Tx) error { close(entered); <-release; return nil })
	}()
	<-entered
	queued := func(n int) {
		t.Helper()
		for deadline := time.Now().Add(5 * time.Second); f.store.Queued() != n; time.Sleep(time.Millisecond) {
			if time.Now().After(deadline) {
				t.Fatalf("expected %d queued writes", n)
			}
		}
	}
	paused := make(chan error, 1)
	go func() {
		_, err := f.SetCleanupPaused(ctx, f.owner, true)
		paused <- err
	}()
	queued(1)
	scanned := make(chan int, 1)
	go func() {
		n, err := f.QuarantineMissing(ctx)
		if err != nil {
			t.Error(err)
		}
		scanned <- n
	}()
	queued(2)
	close(release)
	if err := <-blocked; err != nil {
		t.Fatal(err)
	}
	if err := <-paused; err != nil {
		t.Fatal(err)
	}
	if n := <-scanned; n != 0 || f.current().Quarantined || f.current().Roots[0].MissingSince != "" {
		t.Fatalf("maintenance committed after the pause: %d, %+v", n, f.current())
	}
	if _, err := f.SetCleanupPaused(ctx, f.owner, false); err != nil {
		t.Fatal(err)
	}
	if n, err := f.QuarantineMissing(ctx); err != nil || n != 1 {
		t.Fatalf("resume: %d, %v", n, err)
	}
}

func TestRelocationConfirmationExpires(t *testing.T) {
	f := newRootFixture(t)
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	f.Now = func() time.Time { return now }
	req := contract.AdminRequest{Project: f.project.ID,
		Map: []contract.RootMapping{{Worktree: f.project.Roots[0].Worktree, Path: f.rename("alpha", "moved")}}}
	for _, late := range []bool{true, false} {
		preview, err := f.RelocatePreview(t.Context(), f.owner, req)
		if err != nil || preview.Confirm == "" {
			t.Fatalf("preview: %+v, %v", preview, err)
		}
		req.Confirm = preview.Confirm
		now = now.Add(relocationTTL)
		if !late {
			now = now.Add(-time.Nanosecond)
		}
		if _, err = f.RelocateApply(t.Context(), f.owner, req); (err != nil) != late {
			t.Fatalf("late=%v: %v", late, err)
		}
	}
}

// Scans, policy changes, enrollments and relocations compete for one writer
// over a registry that exceeds 256 projects. Nothing may be lost.
func TestConcurrentMaintenanceKeepsCompleteRegistry(t *testing.T) {
	const total, relocated = 257, 8
	f := newRootFixture(t)
	ctx := t.Context()
	if err := f.write(ctx, func(tx *sql.Tx) error {
		for i := 1; i < total; i++ {
			name := fmt.Sprintf("project-%03d", i)
			if err := f.addProject(ctx, tx, "prj_"+name, name, f.checkout(name)); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before, err := f.Projects(ctx, f.owner)
	if err != nil || len(before) != total {
		t.Fatalf("%d projects, %v", len(before), err)
	}
	start := time.Now()
	if n, err := f.QuarantineMissing(ctx); err != nil || n != 0 {
		t.Fatalf("scan of present checkouts: %d, %v", n, err)
	}
	scan := time.Since(start)
	for _, p := range before {
		f.rename(p.Name, "moved-"+p.Name)
	}
	var group sync.WaitGroup
	run := func(op func() error) {
		group.Go(func() {
			if err := op(); err != nil {
				t.Error(err)
			}
		})
	}
	for range 3 {
		run(func() error { _, err := f.QuarantineMissing(ctx); return err })
		run(func() error {
			_, err := f.SetCleanupPaused(ctx, f.owner, true)
			_, again := f.SetCleanupPaused(ctx, f.owner, false)
			return errors.Join(err, again)
		})
	}
	for _, p := range before[:relocated] {
		run(func() error {
			req := contract.AdminRequest{Project: p.ID, Map: []contract.RootMapping{{Worktree: p.Roots[0].Worktree, Path: filepath.Join(f.ws, "moved-"+p.Name)}}}
			for {
				// Another policy change invalidates the token, never the plan.
				preview, err := f.RelocatePreview(ctx, f.owner, req)
				if err != nil {
					return err
				}
				req.Confirm = preview.Confirm
				_, err = f.RelocateApply(ctx, f.owner, req)
				var refused *contract.Error
				if !errors.As(err, &refused) || refused.Code != contract.CodeConflict {
					return err
				}
			}
		})
	}
	group.Wait()
	if _, err := f.QuarantineMissing(ctx); err != nil {
		t.Fatal(err)
	}
	after, err := f.Projects(ctx, f.owner)
	if err != nil || len(after) != total {
		t.Fatalf("%d projects, %v", len(after), err)
	}
	for i, p := range after {
		moved := i < relocated
		if p.ID != before[i].ID || p.Roots[0].Worktree != before[i].Roots[0].Worktree || p.Quarantined == moved {
			t.Fatalf("project %d: %+v", i, p)
		}
	}
	status, err := f.CleanupStatus(ctx, f.owner)
	if err != nil || len(status.Affected) != maxAffectedRoots || status.Omitted != total-relocated-maxAffectedRoots {
		t.Fatalf("status: %d listed, %d omitted, %v", len(status.Affected), status.Omitted, err)
	}
	t.Logf("%d projects: scan of present checkouts %s, status %d bytes with %d omitted, database %d bytes",
		total, scan, len(mustJSON(status)), status.Omitted, f.store.Size())
}
