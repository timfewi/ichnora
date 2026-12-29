package core

import (
	"context"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
)

// Paths with different fingerprint semantics must never share a reading.
type watchKey struct {
	path, kind string
}

type observations struct {
	ctx       context.Context
	policy    *policy.Policy
	root      string
	scanStart time.Time
	readings  map[watchKey]policy.Reading
	observed  map[watchKey]time.Time
}

// A running wait may share observations committed since its last poll.
// A new query, an execution update or a task handoff always reads afresh.
func (o *observations) sample(path, kind string, since time.Time) {
	key := watchKey{path, kind}
	if _, ok := o.readings[key]; ok {
		return
	}
	if !since.IsZero() && o.observed[key].After(since) {
		return
	}
	if len(o.readings) >= 2*contract.MaxWatches {
		o.readings[key] = policy.Reading{Status: "scan_limit"}
		return
	}
	o.readings[key] = o.policy.Observe(o.ctx, o.root, path, kind)
}

func (o *observations) sampleJob(j contract.Job, since time.Time) {
	if j.InvalidatedBy != "" {
		return
	}
	_, higher := configPriority(j)
	for _, path := range higher {
		o.sample(path, "file", since)
	}
	for _, w := range j.Inputs {
		o.sample(w.Path, w.Kind, since)
	}
}

// Apply a reading to every alias and dependent run in this worktree, even
// when the caller asked about just one task. An unsampled input is unchanged
// in storage and cannot establish applicability for a new query.
func (b *board) refresh() {
	for i := range b.Watches {
		w := &b.Watches[i]
		r, ok := b.readings[watchKey{w.Path, w.Kind}]
		if ok && r != w.Reading {
			w.Reading = r
			w.Seq = b.tick()
		}
	}
	for i := range b.Runs {
		j := &b.Runs[i].Job
		if j.InvalidatedBy != "" {
			continue
		}
		if path := b.shadowedConfig(*j); path != "" {
			j.InvalidatedBy = path
			j.Reason = "changed"
			j.Seq = b.tick()
			continue
		}
		for _, input := range j.Inputs {
			reason := b.difference(input)
			if reason == "" {
				continue
			}
			j.InvalidatedBy = input.Name
			if input.Automatic {
				j.InvalidatedBy = input.Path
			}
			j.Reason = reason
			j.Seq = b.tick()
			break
		}
	}
}

func (b *board) difference(input contract.Watch) string {
	if !input.Automatic {
		w := b.watch(input.Name)
		if w == nil || w.Path != input.Path || w.Kind != input.Kind {
			return "watch_removed"
		}
	}
	r, ok := b.readings[watchKey{input.Path, input.Kind}]
	if !ok {
		return ""
	}
	if r.Status != "ok" {
		return r.Status
	}
	if r.Fingerprint != input.Fingerprint {
		return "changed"
	}
	return ""
}
