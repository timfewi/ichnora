package core

import (
	"context"
	"crypto/hmac"
	"slices"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

const leaseSeconds = 45

var invalidTracking = contract.Errf(contract.CodeInvalid, "invalid execution request or unavailable input")
var staleUpdate = contract.Errf(contract.CodeConflict, "execution is no longer running or completion differs")

type board struct {
	wrappers *wrapperSet
	ended    []contract.Job
	contract.ExecutionState
	observations
	epoch, history string
	accepted       *contract.TrackRequest
}

func (b *board) tick() int64 {
	b.Seq++
	return b.Seq
}

func (b *board) watch(name string) *contract.Watch {
	for i := range b.Watches {
		if b.Watches[i].Name == name {
			return &b.Watches[i]
		}
	}
	return nil
}

func (b *board) recover(now time.Time) {
	for i := range b.Runs {
		x := &b.Runs[i]
		j := &x.Job
		if j.State != "running" {
			continue
		}
		switch {
		case x.Epoch != b.epoch:
			j.Recovery = "restored"
		case now.Unix() >= x.Lease || x.Lease > now.Unix()+leaseSeconds+5:
			j.Recovery = "lease_expired"
		case b.wrappers.exited(j.ID):
			j.Recovery = "wrapper_exited"
		default:
			continue
		}
		j.State = "interrupted"
		j.Finished = now.UTC().Format(contract.TimeFormat)
		j.Seq = b.tick()
		b.ended = append(b.ended, *j)
	}
}

func (c *Core) Track(ctx context.Context, caller Caller, r contract.TrackRequest) (contract.TrackReceipt, error) {
	var receipt contract.TrackReceipt
	if !caller.Has(contract.RoleCapture) || caller.BoundRoot != "" {
		return receipt, errForbidden
	}
	if len(r.TaskID) > 64 || (r.Action == "start" || r.Action == "watch") && !contract.JobName.MatchString(r.Name) || !validRecording(r) {
		return receipt, invalidTracking
	}
	s, err := c.scope(ctx, caller)
	if err != nil {
		return receipt, err
	}
	if r.Action == "start" && r.TaskID != "" {
		task, ok, err := c.loadTask(ctx, c.store.Read(), s, r.TaskID)
		if err != nil {
			return receipt, err
		}
		if !ok || task.Worktree != s.Worktree {
			return receipt, errTaskWorktree
		}
	}
	room, leave := c.executions.join(s.Worktree)
	defer leave()
	_, err = c.withBoard(ctx, caller, s, room, func(b *board) error {
		var err error
		switch r.Action {
		case "watch", "unwatch":
			err = b.editWatch(r, &receipt)
		case "start":
			if r.Record {
				// Refuse before the start so that observed changes persist.
				if _, _, err := checkRecording(ctx, c.store.Read(), r); err != nil {
					return err
				}
			}
			err = b.start(r, &receipt, caller.Cwd == s.Root, c.Now)
		case "heartbeat", "finish":
			err = b.update(r, c.Now)
			receipt.ID = r.ID
		default:
			return invalidTracking
		}
		if err == nil {
			r.ID = receipt.ID
			b.accepted = &r
		}
		return err
	})
	if err != nil {
		return contract.TrackReceipt{}, err
	}
	return receipt, nil
}

func (b *board) editWatch(r contract.TrackRequest, out *contract.TrackReceipt) error {
	w := b.watch(r.Name)
	if r.Action == "unwatch" {
		if w == nil {
			return contract.Errf(contract.CodeNotFound, "unknown watch")
		}
		b.Watches = slices.DeleteFunc(b.Watches, func(w contract.Watch) bool { return w.Name == r.Name })
		b.Floor = b.tick()
		b.refresh()
		return nil
	}
	if len(mustJSON(r.Path)) > 1026 || (r.Kind != "file" && r.Kind != "tree" && r.Kind != "progress") {
		return invalidTracking
	}
	if w != nil && (w.Path != r.Path || w.Kind != r.Kind) {
		return contract.Errf(contract.CodeConflict, "remove the previous watch before rebinding")
	}
	if w == nil && len(b.Watches) >= contract.MaxWatches {
		return contract.Errf(contract.CodeInvalid, "watch limit reached")
	}
	b.sample(r.Path, r.Kind, time.Time{})
	b.refresh()
	if w == nil {
		reading := b.readings[watchKey{r.Path, r.Kind}]
		if reading.Status == "denied" || reading.Status == "unsupported" {
			return contract.Errf(contract.CodePolicyDenied, "watch path or type rejected")
		}
		w = &contract.Watch{Name: r.Name, Path: r.Path, Kind: r.Kind, Reading: reading, Seq: b.tick()}
		b.Watches = append(b.Watches, *w)
	}
	out.Watch = w
	return nil
}

func (b *board) start(r contract.TrackRequest, out *contract.TrackReceipt, atRoot bool, now func() time.Time) error {
	if len(r.On) > contract.MaxWatches || r.Profile != "" && r.Profile != "fast" && r.Profile != "full" {
		return invalidTracking
	}
	if len(r.On) == 0 {
		for _, w := range b.Watches {
			if w.Kind != "progress" {
				r.On = append(r.On, w.Name)
			}
		}
	}
	j := contract.Job{ID: newID("run_"), Name: r.Name, TaskID: r.TaskID, State: "running", Coverage: "unknown", Profile: r.Profile}
	for i, name := range r.On {
		w := b.watch(name)
		if w == nil || w.Kind == "progress" || slices.Contains(r.On[:i], name) {
			return invalidTracking
		}
		j.Inputs = append(j.Inputs, *w)
		j.Coverage = "declared_only"
	}
	var inputIssue string
	if r.Profile != "" {
		j.Coverage = "unknown"
		inputIssue = "manifest_not_at_root"
		if atRoot {
			inputIssue = b.projectInputs(&j)
		}
	}
	b.sampleJob(j, time.Time{})
	b.refresh()
	for i, name := range r.On {
		w := b.watch(name)
		if w.Status != "ok" {
			return invalidTracking
		}
		j.Inputs[i] = *w
	}
	if len(b.Runs) >= contract.MaxJobs {
		i := slices.IndexFunc(b.Runs, func(x contract.Execution) bool { return x.Job.State != "running" })
		if i < 0 {
			return contract.Errf(contract.CodeBusy, "all execution slots are running")
		}
		b.EvictedStart = max(b.EvictedStart, b.Runs[i].StartSeq)
		b.Runs = slices.Delete(b.Runs, i, i+1)
		b.Floor = b.tick()
	}
	out.ID = j.ID
	out.Token = newID("lease_")
	started := now()
	j.Started = started.UTC().Format(contract.TimeFormat)
	j.Seq = b.tick()
	for i := len(r.On); i < len(j.Inputs); i++ {
		j.Inputs[i].Seq = j.Seq
	}
	b.Runs = append(b.Runs, contract.Execution{
		Job: j, StartSeq: j.Seq, InputIssue: inputIssue,
		TokenHash: digestBytes([]byte(out.Token)), Lease: started.Unix() + leaseSeconds, Epoch: b.epoch,
	})
	return nil
}

func (b *board) update(r contract.TrackRequest, now func() time.Time) error {
	if r.Token == "" || len(r.Token) > 64 {
		return staleUpdate
	}
	tokenHash := digestBytes([]byte(r.Token))
	i := slices.IndexFunc(b.Runs, func(x contract.Execution) bool {
		return x.Job.ID == r.ID && hmac.Equal([]byte(x.TokenHash), []byte(tokenHash))
	})
	if i < 0 {
		return staleUpdate
	}
	x := &b.Runs[i]
	b.sampleJob(x.Job, time.Time{})
	b.refresh()
	at := now()
	b.recover(at)
	if r.Action == "heartbeat" {
		if x.Job.State != "running" {
			return staleUpdate
		}
		x.Lease = at.Unix() + leaseSeconds
		return nil
	}
	if !r.Report.Valid() || r.Duration < 0 || r.Exit != nil && (*r.Exit < 0 || *r.Exit > 255) {
		return invalidTracking
	}
	j := &x.Job
	state := "interrupted"
	if !r.Interrupted && r.Exit != nil {
		state = "failed"
		if *r.Exit == 0 {
			state = "passed"
		}
	}
	if j.State != "running" {
		// Compare the persisted form, in which empty and omitted check
		// lists are equivalent. A recovered run has no reported duration.
		sameExit := j.Exit == nil && r.Exit == nil || j.Exit != nil && r.Exit != nil && *j.Exit == *r.Exit
		if j.Duration != nil && *j.Duration == r.Duration && j.State == state && sameExit && mustJSON(j.Report) == mustJSON(r.Report) {
			return nil
		}
		return staleUpdate
	}
	if state == "interrupted" {
		j.Recovery = "signal"
		if r.Exit == nil {
			j.Recovery = "launch_failed"
		}
	}
	j.Finished = at.UTC().Format(contract.TimeFormat)
	j.Duration = &r.Duration
	j.State, j.Exit, j.Report = state, r.Exit, r.Report
	j.Seq = b.tick()
	b.ended = append(b.ended, *j)
	return nil
}
