package core

import (
	"cmp"
	"context"
	"slices"
	"strconv"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

// A verdict describes the tested inputs. Failure and applicability are
// independent, and a process without an outcome cannot verify anything.
func executionVerdict(x *contract.Execution) verdict {
	j := &x.Job
	if j.InvalidatedBy != "" {
		return assessed(ApStale, j.Reason, j.InvalidatedBy+": "+j.Reason)
	}
	if j.Recovery != "" {
		return assessed(ApUnknown, j.Recovery, "execution interrupted")
	}
	if j.Report != nil {
		if j.Report.Status == "unavailable" {
			return assessed(ApUnknown, "report_unavailable", "structured check report unavailable")
		}
		if (j.State == "passed") != (j.Report.Status == "passed") || j.Report.Status == "passed" && !j.Report.SupportsPass() {
			return assessed(ApUnknown, "report_conflict", "inconsistent check report or process outcome")
		}
	}
	if x.InputIssue != "" {
		return assessed(ApUnknown, x.InputIssue, "Checkflow input coverage is unknown")
	}
	if len(j.Inputs) == 0 || j.Coverage != "declared_only" {
		return assessed(ApUnknown, "inputs_missing", "input coverage is unknown")
	}
	if j.State == "running" || j.State == "interrupted" {
		return assessed(ApUnknown, "incomplete", "no completed result")
	}
	return assessed(ApCurrent, "inputs_match", "declared inputs match")
}

func jobRank(j contract.Job) int {
	switch {
	case j.NeedsAttention():
		return 0
	case j.State == "running":
		return 1
	case j.Applicability == ApUnknown:
		return 2
	default:
		return 3
	}
}

// Pick the instances before doing filesystem work. A named wait pins the
// latest start. A next wait pins the first start after the cursor instead.
func (b *board) matching(r contract.JobsRequest, after int64) []*contract.Execution {
	var jobs []*contract.Execution
	for i := range b.Runs {
		x := &b.Runs[i]
		j := &x.Job
		if r.Running && j.State != "running" || r.ID != "" && j.ID != r.ID || r.Name != "" && j.Name != r.Name || r.TaskID != "" && j.TaskID != r.TaskID {
			continue
		}
		if r.Next && x.StartSeq <= after {
			continue
		}
		jobs = append(jobs, x)
		if r.Next {
			break
		}
	}
	if r.Wait && len(jobs) > 0 {
		return jobs[len(jobs)-1:]
	}
	return jobs
}

func projectJobs(selected []*contract.Execution, after int64, details bool) []contract.Job {
	jobs := []contract.Job{}
	for _, source := range selected {
		if source.Job.Seq <= after {
			continue
		}
		j := source.Job
		v := executionVerdict(source)
		j.Applicability, j.Reason = v.state, v.code
		if !details {
			j.Inputs, j.Report = nil, nil
		}
		jobs = append(jobs, j)
	}
	slices.SortStableFunc(jobs, func(a, b contract.Job) int {
		if rank := cmp.Compare(jobRank(a), jobRank(b)); rank != 0 {
			return rank
		}
		return cmp.Compare(b.Seq, a.Seq)
	})
	return jobs
}

type jobQuery struct {
	contract.JobsRequest
	pinned string
}

func (q jobQuery) includesWatches() bool {
	return q.Name == "" && q.ID == "" && !q.Running
}

func (q jobQuery) validate() error {
	badWait := q.Timeout < 0 || q.Timeout > 15 || q.Wait && q.Running || !q.Wait && (q.Timeout != 0 || q.Next)
	badTarget := q.Name != "" && (!contract.JobName.MatchString(q.Name) || q.ID != "") || q.Next && q.Name == ""
	if q.Wait {
		if q.includesWatches() {
			badWait = badWait || q.Cursor == ""
		} else {
			badWait = badWait || !q.Next && q.Cursor != ""
		}
	}
	if badWait || badTarget || len(q.TaskID) > 64 || len(q.ID) > 64 {
		return contract.Errf(contract.CodeInvalid, "wait requires a name, ID or cursor, next requires a name, timeout is 0–15 seconds")
	}
	return nil
}

// Jobs never contain shared claims. Bind the cursor to restore, policy and
// project erasure, without walking foreign project generations. This also
// avoids nested queries on a single-connection reader pool.
func (c *Core) jobCursor(ctx context.Context, s Scope, b *board, q *jobQuery) (string, int64, error) {
	if !q.includesWatches() && !q.Next && q.Cursor == "" {
		return "", 0, nil
	}
	generation, err := store.Generation(ctx, c.store.Read())
	if err != nil {
		return "", 0, err
	}
	version := b.epoch + ":" + strconv.Itoa(int(generation))
	binding := c.sign(s.ProjectID, s.Worktree, q.TaskID, version, b.history)
	if q.Next && q.Cursor == "" {
		q.Cursor = c.changeToken("jobs", binding, changeWindow{Through: b.Seq})
	}
	if q.Cursor == "" {
		return binding, 0, nil
	}
	w, err := c.changeWindow(q.Cursor, "jobs", binding, b.Seq)
	expired := w.Through < b.Floor
	if q.Next {
		// Once pinned, the retained execution ID is sufficient.
		expired = q.pinned == "" && w.Through < b.EvictedStart
	}
	if err != nil || expired {
		return "", 0, contract.Errf(contract.CodeCursorExpired, "check scope and restart jobs without a cursor")
	}
	return binding, w.Through, nil
}

func (q *jobQuery) selectJobs(b *board, after int64) []*contract.Execution {
	selection := q.JobsRequest
	if q.includesWatches() {
		selection.Wait = false // A cursor wait returns every changed item.
	}
	if q.pinned != "" {
		selection.ID, selection.Next = q.pinned, false
	}
	selected := b.matching(selection, after)
	if selection.Wait && len(selected) != 0 {
		q.pinned = selected[0].Job.ID
	}
	return selected
}

func (b *board) watchDelta(after int64) []contract.Watch {
	var watches []contract.Watch
	for _, w := range b.Watches {
		if w.Seq > after {
			watches = append(watches, w)
		}
	}
	slices.SortFunc(watches, func(a, b contract.Watch) int {
		switch {
		case a.Status == "ok" && b.Status != "ok":
			return 1
		case a.Status != "ok" && b.Status == "ok":
			return -1
		default:
			return cmp.Compare(b.Seq, a.Seq)
		}
	})
	return watches
}

func (c *Core) jobsSnapshot(ctx context.Context, s Scope, b *board, q *jobQuery, poll jobPoll) (*contract.JobsResult, bool, error) {
	binding, after, err := c.jobCursor(ctx, s, b, q)
	if err != nil {
		return nil, false, err
	}
	selected := q.selectJobs(b, after)
	single := q.Wait && !q.includesWatches()
	ready := single && len(selected) > 0 && selected[0].Job.State != "running"
	since := poll.shareSince(q.Wait, ready || q.includesWatches() && b.Seq > after)
	if q.includesWatches() {
		for _, w := range b.Watches {
			b.sample(w.Path, w.Kind, since)
		}
	}
	for _, x := range selected {
		b.sampleJob(x.Job, since)
	}
	b.refresh()
	if single {
		after = 0 // The cursor selects a start, not a later edit to that run.
	}
	res := &contract.JobsResult{Scope: s.info(), Notice: Notice, Jobs: projectJobs(selected, after, q.ID != "")}
	if q.includesWatches() {
		res.Cursor = c.changeToken("jobs", binding, changeWindow{Through: b.Seq})
		res.Watches = b.watchDelta(after)
		ready = len(res.Jobs)+len(res.Watches) != 0
	} else if len(res.Jobs) == 0 {
		wantExisting := single && (!q.Next || q.pinned != "") || q.ID != "" && q.Cursor == ""
		if wantExisting {
			return nil, false, contract.Errf(contract.CodeNotFound, "no such execution")
		}
	}
	return res, !q.Wait || ready, nil
}

const (
	initialPoll = 250 * time.Millisecond
	maxPoll     = 2 * time.Second
)

type jobPoll struct {
	deadline, started, previous time.Time
	delay                       time.Duration
}

// Intermediate polls can share another observer's work since the previous
// pass. For the first, final and already-complete passes, only share scans
// that started while this poll was queuing for the worktree gate.
func (p jobPoll) shareSince(wait, ready bool) time.Time {
	if !wait {
		return time.Time{}
	}
	if p.previous.IsZero() || ready || !p.started.Before(p.deadline) {
		return p.started
	}
	return p.previous
}

func (p *jobPoll) wait(ctx context.Context, changed <-chan struct{}) (bool, error) {
	p.previous = time.Now()
	remaining := p.deadline.Sub(p.previous)
	if remaining <= 0 {
		return false, nil
	}
	select {
	case <-ctx.Done():
		return false, ctx.Err()
	case <-changed:
		p.delay = initialPoll
	case <-time.After(min(remaining, p.delay)):
		p.delay = min(2*p.delay, maxPoll)
	}
	p.started = time.Now()
	return true, nil
}

func (c *Core) Jobs(ctx context.Context, caller Caller, r contract.JobsRequest) (*contract.JobsResult, int, error) {
	if !caller.Has(contract.RoleReader) || caller.BoundRoot != "" {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(r.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	q := jobQuery{JobsRequest: r}
	if err := q.validate(); err != nil {
		return nil, 0, err
	}
	poll := jobPoll{started: time.Now(), delay: initialPoll}
	poll.deadline = poll.started.Add(time.Duration(q.Timeout) * time.Second)
	s, err := c.scope(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	room, leave := c.executions.join(s.Worktree)
	defer leave()
	for {
		var res *contract.JobsResult
		var ready bool
		changed, err := c.withBoard(ctx, caller, s, room, func(b *board) error {
			var err error
			res, ready, err = c.jobsSnapshot(ctx, s, b, &q, poll)
			return err
		})
		if err != nil {
			return nil, 0, err
		}
		if ready {
			return res, budget, nil
		}
		more, err := poll.wait(ctx, changed)
		if err != nil {
			return nil, 0, err
		}
		if !more {
			res.TimedOut = true
			return res, budget, nil
		}
		current, err := c.scopeAt(ctx, c.store.Read(), caller)
		if err != nil {
			return nil, 0, err
		}
		if current != s {
			return nil, 0, errNoScope
		}
	}
}

// A handoff needs running instances and the newest completed run per name.
// Walk backwards in start order before sampling to skip superseded inputs.
func (b *board) handoff(task string) []contract.Job {
	seen := map[string]bool{}
	var selected []*contract.Execution
	for i := len(b.Runs) - 1; i >= 0; i-- {
		j := &b.Runs[i].Job
		if j.TaskID != task {
			continue
		}
		if j.State != "running" {
			if seen[j.Name] {
				continue
			}
			seen[j.Name] = true
		}
		b.sampleJob(*j, time.Time{})
		selected = append(selected, &b.Runs[i])
	}
	b.refresh()
	return projectJobs(selected, 0, false)
}

// taskRuns holds the runs that matter for a handoff and the state of every
// retained run of the task. A bound reader has no access and gets no states.
type taskRuns struct {
	latest []contract.Job
	states map[string]string
	readAt string
}

func (c *Core) taskRuns(ctx context.Context, caller Caller, s Scope, task string) (taskRuns, error) {
	if caller.BoundRoot != "" {
		return taskRuns{}, nil
	}
	runs := taskRuns{states: map[string]string{}, readAt: c.now()}
	room, leave := c.executions.join(s.Worktree)
	defer leave()
	_, err := c.withBoard(ctx, caller, s, room, func(b *board) error {
		runs.latest = b.handoff(task)
		for _, x := range b.Runs {
			if x.Job.TaskID == task {
				runs.states[x.Job.ID] = x.Job.State
			}
		}
		return nil
	})
	return runs, err
}

func (c *Core) taskJobs(ctx context.Context, caller Caller, s Scope, task string) ([]contract.Line, error) {
	runs, err := c.taskRuns(ctx, caller, s, task)
	return jobLines(runs.latest), err
}

func jobLines(jobs []contract.Job) []contract.Line {
	var lines []contract.Line
	for _, j := range jobs {
		text := j.Name + " " + j.State
		if j.InvalidatedBy != "" {
			text += " (" + j.InvalidatedBy + ": " + j.Reason + ")"
		}
		lines = append(lines, contract.Line{Section: "execution", Ref: j.ID, Text: text, State: j.Applicability, Outcome: j.State, ReasonCode: j.Reason})
	}
	return lines
}
