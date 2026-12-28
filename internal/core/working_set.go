package core

import (
	"context"
	"fmt"
	"slices"
	"strconv"

	"github.com/timfewi/ichnora/internal/contract"
)

func (c *Core) workingContext(ctx context.Context, caller Caller, req contract.ContextRequest, budget int) (*contract.ContextResult, int, error) {
	db, err := c.beginScopedRead(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	defer db.Rollback()
	s, ev, err := c.lookupScope(ctx, db, caller)
	if err != nil {
		return nil, 0, err
	}
	t, ok, err := c.loadTask(ctx, db, s, req.TaskID)
	if err != nil {
		return nil, 0, err
	}
	if !ok || t.Worktree != s.Worktree {
		return nil, 0, contract.Errf(contract.CodeNotFound, "no such task in the caller's worktree")
	}
	cp, rev, err := acceptedCheckpoint(ctx, db, t.ID)
	if err != nil {
		return nil, 0, err
	}
	if rev < 1 || rev > t.Revision {
		return nil, 0, contract.InvalidStoredData()
	}
	w := cp.WorkingSet
	cp.WorkingSet = nil
	if err := projectCheckpoint(ctx, db, s, cp); err != nil {
		return nil, 0, err
	}
	p := newPacket(t, rev, w)
	res := &contract.ContextResult{Scope: s.info(), WorkingSet: p, Selection: "default"}
	if req.Proposal != nil {
		res.Selection = "changed"
	}
	p.Diagnosis, err = diagnose(p, req.Observations)
	if err != nil {
		return nil, 0, err
	}
	if closed(t.State) || w == nil {
		p.Missing = p.Required
		return fitPacket(res, budget)
	}
	p.NextAction, p.Objective = cp.NextAction, cp.Objective
	if p.Objective == "" {
		p.Objective = t.Title
	}
	p.Blockers, p.Constraints = cp.Blockers, cp.Constraints
	e, err := ev.workingEvidence(db, s, cp, w, p)
	if err != nil {
		return nil, 0, err
	}
	if t.ProgressRef != "" {
		p.ProgressFile, err = visibleText(ctx, db, s, t.ProgressRef)
		if err != nil {
			return nil, 0, err
		}
		p.ProgressState, err = ev.progressState(db, t)
		if err != nil {
			return nil, 0, err
		}
		if p.ProgressState == "changed" && slices.ContainsFunc(w.Required, func(r contract.Requirement) bool { return r.Path == t.ProgressRef && e.available[r.ID] }) {
			p.ProgressState = "reverified"
		}
	}
	e.mandatory(p, w)
	if p.Status != "ready" {
		return fitPacket(res, budget)
	}
	order := w.Optional
	if req.Mode == "shortlist" || req.Proposal != nil {
		generation, err := c.scopeGeneration(ctx, db, s)
		if err != nil {
			return nil, 0, err
		}
		list := e.shortlist(res.Scope, p, w, generation)
		if req.Mode == "shortlist" {
			return &contract.ContextResult{Scope: s.info(), Shortlist: list}, budget, nil
		}
		order, res.Selection = optionalOrder(w.Optional, list, req.Proposal)
	}
	return e.fitOptional(res, budget, w.Required, order)
}

func newPacket(t contract.Task, checkpoint int64, w *contract.WorkingSet) *contract.Packet {
	p := &contract.Packet{
		TaskID: t.ID, State: t.State, Revision: t.Revision, CheckpointRevision: checkpoint,
		Required: []string{}, Covered: []string{}, Status: "incomplete", Recommendation: "resume", Notice: Notice,
	}
	if w != nil {
		p.Step = w.Step
		for _, r := range w.Required {
			p.Required = append(p.Required, r.ID)
		}
	}
	return p
}

func (e *workingEvidence) mandatory(p *contract.Packet, w *contract.WorkingSet) {
	var selected []contract.Requirement
	for _, ref := range w.Required {
		if e.available[ref.ID] {
			selected = append(selected, ref)
			p.Covered = append(p.Covered, ref.ID)
		}
	}
	p.Data = e.material(selected)
	switch {
	case len(p.Conflicts) > 0:
		p.Status, p.Recommendation = "conflict", "resolve"
	case len(p.Stale) > 0 || p.ProgressState == "changed":
		p.Status, p.Recommendation = "stale", "refresh"
	case len(p.Missing) > 0 || p.ProgressState == "unavailable":
		p.Recommendation = "refresh"
	default:
		p.Status, p.Recommendation = "ready", ""
		if p.Diagnosis != nil && len(p.Diagnosis.Missing) > 0 {
			p.Recommendation = "restore"
		}
	}
}

func (e *workingEvidence) fitOptional(res *contract.ContextResult, budget int, required, order []contract.Requirement) (*contract.ContextResult, int, error) {
	if _, _, err := fitPacket(res, budget); err != nil || res.WorkingSet.Status != "ready" {
		return res, budget, err
	}
	p := res.WorkingSet
	selected := slices.Clone(required)
	for _, r := range order {
		if !e.available[r.ID] {
			continue
		}
		trial := *p
		trial.Omitted = slices.DeleteFunc(slices.Clone(p.Omitted), func(id string) bool { return id == r.ID })
		trial.Data = e.material(append(selected, r))
		candidate := *res
		candidate.WorkingSet = &trial
		n, err := packetSize(&candidate)
		if err != nil {
			return nil, 0, err
		}
		if n <= budget {
			selected = append(selected, r)
			*p = trial
		}
	}
	return res, budget, nil
}

// Keep the fixed-width selection outcome outside the packet so a rejected
// proposal cannot displace even one byte of the deterministic fallback.
func packetSize(res *contract.ContextResult) (int, error) {
	p := res.WorkingSet
	p.Bytes = 0
	raw, err := contract.FitResponse("context", res, 0)
	if err != nil {
		return 0, err
	}
	base := len(raw) - 1
	for n := len(raw); n != p.Bytes; n = base + len(strconv.Itoa(p.Bytes)) {
		p.Bytes = n
	}
	return p.Bytes, nil
}

func fitPacket(res *contract.ContextResult, budget int) (*contract.ContextResult, int, error) {
	n, err := packetSize(res)
	if err != nil || n <= budget {
		return res, budget, err
	}
	p := res.WorkingSet
	p.MinBytes, p.Gap = n, n-budget
	p.Status, p.Recommendation = "insufficient_budget", "split"
	p.Missing, p.Covered, p.Data = p.Required, []string{}, nil
	p.Constraints, p.Blockers, p.Conflicts = nil, nil, nil
	p.Objective, p.NextAction = "", ""
	if n, err := packetSize(res); err != nil {
		return nil, 0, err
	} else if n > budget {
		return nil, 0, &contract.Error{Code: contract.CodeInsufficientBudget, MinBytes: p.MinBytes, Message: "working set exceeds max_bytes; split the step"}
	}
	return res, budget, nil
}

func (e *workingEvidence) shortlist(s contract.ScopeInfo, p *contract.Packet, w *contract.WorkingSet, generation string) *contract.Shortlist {
	list := &contract.Shortlist{TaskID: p.TaskID, Revision: p.Revision, Step: p.Step, Objective: p.Objective, NextAction: p.NextAction, Notice: Notice, Items: []contract.Candidate{}}
	for _, r := range w.Optional {
		if !e.available[r.ID] {
			continue
		}
		description := fmt.Sprintf("%s:%d-%d", r.Path, r.Start, r.End)
		if r.ClaimID != "" {
			description = e.claims[r.ClaimID].Text
		}
		description, _ = contract.Truncate(contextText(description), 160)
		list.Items = append(list.Items, contract.Candidate{ID: r.ID, Description: description})
	}
	list.Snapshot = digestBytes([]byte(mustJSON([]any{s, generation, w, list, e.claims})))
	return list
}

func optionalOrder(fallback []contract.Requirement, list *contract.Shortlist, proposal *contract.Proposal) ([]contract.Requirement, string) {
	if proposal.Snapshot != list.Snapshot {
		return fallback, "changed"
	}
	if proposal.IDs == nil || len(proposal.IDs) > len(list.Items) {
		return fallback, "invalid"
	}
	remaining := map[string]bool{}
	for _, item := range list.Items {
		remaining[item.ID] = true
	}
	var ordered []contract.Requirement
	for _, id := range proposal.IDs {
		if !remaining[id] {
			return fallback, "invalid"
		}
		delete(remaining, id)
		for _, r := range fallback {
			if r.ID == id {
				ordered = append(ordered, r)
				break
			}
		}
	}
	return ordered, "applied"
}

func diagnose(p *contract.Packet, history []contract.Observation) (*contract.Diagnosis, error) {
	if len(history) == 0 {
		return nil, nil
	}
	bad := contract.Errf(contract.CodeInvalid, "observations must describe this task, step and unique known requirements")
	d := &contract.Diagnosis{State: "observing"}
	seen := map[string]bool{}
	versions := map[string]string{}
	markers := map[string]bool{}
	var last map[string]bool
	lost := false
	for _, o := range history {
		if o.TaskID != p.TaskID || o.Step != p.Step || p.Step == "" || o.Visible == nil || len(o.Visible) > len(p.Required) || len(o.Versions) > len(p.Required) || o.Progress != "" && !contract.ValidWorkingKey(o.Progress) {
			return nil, bad
		}
		advance := last == nil || o.Progress != "" && !markers[o.Progress]
		markers[o.Progress] = true
		for id, v := range o.Versions {
			if !slices.Contains(p.Required, id) || !requestID.MatchString(v) {
				return nil, bad
			}
			advance = advance || versions[id] != v
			versions[id] = v
		}
		now := map[string]bool{}
		for _, id := range o.Visible {
			if !slices.Contains(p.Required, id) || now[id] {
				return nil, bad
			}
			advance = advance || !seen[id]
			now[id], seen[id] = true, true
		}
		if advance || len(now) == len(p.Required) {
			d.StalledRounds, lost = 0, false
		} else {
			d.StalledRounds++
			for id := range last {
				lost = lost || !now[id]
			}
		}
		last = now
	}
	d.Missing = []string{}
	for _, id := range p.Required {
		if !last[id] {
			d.Missing = append(d.Missing, id)
		}
	}
	if len(d.Missing) == 0 {
		d.State = "covered"
	} else if d.StalledRounds >= 3 {
		d.State = "stalled"
		if lost {
			d.State = "repeated_eviction"
		}
	}
	return d, nil
}
