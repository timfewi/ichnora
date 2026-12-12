package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
)

func TestExecutionExplanationBudget(t *testing.T) {
	var jobs []contract.Line
	for i := range contract.MaxJobs {
		jobs = append(jobs, contract.Line{Ref: fmt.Sprintf("run_%d", i), Outcome: "failed", State: ApCurrent})
	}
	jobs[0].State = ApStale
	res := &contract.ContextResult{Context: &contract.ContextBlock{
		Task: &contract.ContextTask{ID: "task", Jobs: jobs[:3]}, Notice: Notice, Omitted: true,
	}}
	if err := explainContext(res, contract.MinBudget, jobs, nil, false); err != nil {
		t.Fatal(err)
	}
	raw, err := contract.Encode("context", res, contract.MinBudget)
	if err != nil || len(raw) > contract.MinBudget {
		t.Fatal(string(raw), err)
	}
	var response struct{ Result contract.ContextResult }
	if err := json.Unmarshal(raw, &response); err != nil {
		t.Fatal(err)
	}
	e := response.Result.Explanation
	if e == nil || e.Omitted == 0 || len(e.Choices)+e.Omitted != len(jobs) || len(e.Choices) < 4 ||
		e.Choices[0].Priority != ApStale || e.Choices[1].Priority != "failed" || e.Choices[3].Reason != "preview_limit" {
		t.Fatal(string(raw))
	}
}

func TestExecutionWaitSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		p := jobPoll{started: time.Now(), delay: initialPoll, deadline: time.Now().Add(10 * time.Second)}
		if !p.shareSince(false, false).IsZero() || p.shareSince(true, false) != p.started {
			t.Fatal("ordinary reads or initial waits reused an earlier scan")
		}
		var rooms executionRooms
		a, leave := rooms.join("a")
		b, other := rooms.join("b")
		writer, release := rooms.join("a")
		for _, delay := range []time.Duration{250 * time.Millisecond, 500 * time.Millisecond, time.Second, 2 * time.Second, 2 * time.Second} {
			start := time.Now()
			if ok, err := p.wait(ctx, a.changed); err != nil || !ok || time.Since(start) != delay {
				t.Fatal(ok, err, time.Since(start), delay)
			}
			if p.shareSince(true, false) != start || p.shareSince(true, true) != p.started {
				t.Fatal("completion and intermediate polls need different freshness")
			}
		}

		// Commit between reading and blocking. The waiting reader must still
		// see the change immediately. Lease renewal does not wake readers.
		before := a.changed
		writer.publish(&board{}, false)
		if a.changed != before {
			t.Fatal("renewal published a user-visible change")
		}
		writer.publish(&board{}, true)
		at := time.Now()
		if ok, err := p.wait(ctx, before); err != nil || !ok || p.delay != initialPoll || time.Now() != at {
			t.Fatal("missed notification", ok, err, p.delay)
		}
		select {
		case <-b.changed:
			t.Fatal("cross-worktree notification")
		case <-a.changed:
			t.Fatal("next subscription is already closed")
		default:
		}
		p.deadline = time.Now().Add(20 * time.Millisecond)
		if ok, err := p.wait(ctx, a.changed); !ok || err != nil || time.Now() != p.deadline {
			t.Fatal("final poll must occur at deadline", ok, err)
		}
		if ok, err := p.wait(ctx, a.changed); ok || err != nil {
			t.Fatal("wait did not time out", ok, err)
		}
		cancel()
		p.deadline = time.Now().Add(time.Second)
		if ok, err := p.wait(ctx, a.changed); ok || !errors.Is(err, context.Canceled) {
			t.Fatal("wait cancellation", ok, err)
		}
		leave()
		release()
		other()
		if len(rooms.byWorktree) != 0 {
			t.Fatal("retained a worktree with no active requests")
		}
	})
}

func TestExecutionSharedObservations(t *testing.T) {
	var rooms executionRooms
	room, leave := rooms.join("fixture")
	defer leave()
	key := watchKey{"file", "file"}
	start := time.Now()
	b := &board{observations: observations{
		ctx: t.Context(), policy: policy.New(nil, ""), root: t.TempDir(), scanStart: start,
		readings: map[watchKey]policy.Reading{key: {Status: "missing"}}, observed: room.observed,
	}}
	room.publish(b, false)
	clear(b.readings)
	b.sample("file", "file", start.Add(-time.Millisecond))
	if len(b.readings) != 0 {
		t.Fatal("repeated a concurrent wait's scan")
	}
	b.sample("file", "tree", start.Add(-time.Millisecond))
	if len(b.readings) != 1 {
		t.Fatal("shared an observation across fingerprint types")
	}
	b.sample("file", "file", time.Time{})
	if len(b.readings) != 2 {
		t.Fatal("stale observation reused outside a wait")
	}
}

type testWrapper struct {
	dead   bool
	closed int
}

func (w *testWrapper) Exited() bool { return w.dead }
func (w *testWrapper) Close() error { w.closed++; return nil }

func TestExecutionWrapperHandles(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		c := new(Core)
		w := new(testWrapper)
		open := func() Wrapper { return w }
		c.wrappers.attach("one", open)
		time.Sleep(30 * time.Second)
		c.wrappers.attach("one", func() Wrapper { t.Fatal("rebound live peer"); return nil })
		time.Sleep(30 * time.Second)
		if w.closed != 0 || c.wrappers.exited("one") {
			t.Fatal("renewed handle released early")
		}
		w.dead = true
		if !c.wrappers.exited("one") {
			t.Fatal("missed process exit")
		}
		time.Sleep(16 * time.Second)
		synctest.Wait()
		if w.closed != 1 || c.wrappers.exited("one") {
			t.Fatal("expired handle still registered")
		}
		c.wrappers.attach("two", open)
		c.wrappers.detach("two")
		c.wrappers.attach("three", open)
		c.CloseWrappers()
		c.CloseWrappers()
		if w.closed != 3 || len(c.wrappers.active) != 0 {
			t.Fatal(w.closed, len(c.wrappers.active))
		}
	})
}

func TestExecutionFirstDifferenceAcrossAliases(t *testing.T) {
	w := contract.Watch{Name: "named", Path: "file", Kind: "file", Reading: policy.Reading{Status: "ok", Fingerprint: "first"}}
	a := w
	a.Automatic, a.Name = true, "manifest"
	other := w
	other.Name, other.Path = "other", "other"
	var b board
	b.Watches = []contract.Watch{w, other}
	for _, inputs := range [][]contract.Watch{{other, w}, {a}, {w}} {
		b.Runs = append(b.Runs, contract.Execution{Job: contract.Job{Inputs: inputs, State: "running"}})
	}
	b.readings = map[watchKey]policy.Reading{
		{"file", "file"}:  {Status: "ok", Fingerprint: "second"},
		{"other", "file"}: {Status: "missing"},
	}
	b.refresh()
	b.readings[watchKey{"file", "file"}] = w.Reading
	b.readings[watchKey{"other", "file"}] = other.Reading
	b.refresh()
	for i, want := range []string{"other", "file", "named"} {
		j := b.Runs[i].Job
		if j.InvalidatedBy != want || executionVerdict(&b.Runs[i]).state != ApStale {
			t.Fatal(i, j)
		}
	}
}

// Retention runs through the normal writer while a read has a private copy
// of the board. It must be possible to erase then, without reviving that copy.
func TestExecutionErasureDuringObservation(t *testing.T) {
	c, caller := syntheticCore(t)
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	scope, err := c.scope(ctx, caller)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Track(ctx, caller, contract.TrackRequest{Action: "watch", Kind: "file", Name: "src", Path: "file"}); err != nil {
		t.Fatal(err)
	}
	req := contract.AdminRequest{Selector: "project", Target: scope.ProjectID}
	preview, err := c.RetentionPreview(ctx, caller, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Confirm = preview.Confirm
	room, leave := c.executions.join(scope.Worktree)
	defer leave()
	before := room.changed
	_, err = c.withBoard(ctx, caller, scope, room, func(b *board) error {
		if err := os.WriteFile(filepath.Join(scope.Root, "file"), []byte("changed"), 0600); err != nil {
			t.Fatal(err)
		}
		b.sample("file", "file", time.Time{})
		b.refresh()
		if b.Watches[0].Status != "ok" {
			t.Fatal("did not stage an observation")
		}
		if _, err := c.RetentionApply(ctx, caller, req); err != nil {
			t.Fatal(err)
		}
		return nil
	})
	var problem *contract.Error
	if !errors.As(err, &problem) || problem.Code != contract.CodeConflict {
		t.Fatal("expected an obsolete write to be refused", err)
	}
	if room.changed != before || len(room.observed) != 0 {
		t.Fatal("uncommitted observation published")
	}
	result, _, err := c.Jobs(ctx, caller, contract.JobsRequest{})
	if err != nil || len(result.Watches) != 0 {
		t.Fatal("watch was revived", result, err)
	}
}
