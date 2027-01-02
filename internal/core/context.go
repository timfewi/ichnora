package core

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/timfewi/ichnora/internal/contract"
)

var errObjective = contract.Errf(contract.CodeInvalid, "objective needs searchable terms")

// Context previews currently useful memory without reading or changing the session binding.
func (c *Core) Context(ctx context.Context, caller Caller, req contract.ContextRequest) (*contract.ContextResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	if req.MaxBytes == 0 {
		req.MaxBytes = contract.DefaultContextBudget
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	selection := contextSearch{}
	if req.Objective != "" {
		if req.Mode != "" || req.Query != "" || req.Question != "" {
			return nil, 0, contract.Errf(contract.CodeInvalid, "objective is for previews only and replaces query and question")
		}
		if len(req.Objective) > 2048 {
			return nil, 0, contract.Errf(contract.CodeInvalid, "objective exceeds 2048 bytes")
		}
		req.Query, _ = objectiveQuery(hideSpans(req.Objective, claimSpans(req.Objective)))
		if req.Query == "" {
			return nil, 0, errObjective
		}
		req.Question = req.Objective
	}
	if err := validateContextRequest(req); err != nil {
		return nil, 0, err
	}
	if req.Mode != "" {
		return c.workingContext(ctx, caller, req, budget)
	}
	var jobs []contract.Line
	var scope Scope
	if req.TaskID != "" {
		scope, err = c.scope(ctx, caller)
		if err != nil {
			return nil, 0, err
		}
		jobs, err = c.taskJobs(ctx, caller, scope, req.TaskID)
		if err != nil {
			return nil, 0, err
		}
	}
	db, err := c.beginScopedRead(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	defer db.Rollback()
	s, ev, err := c.lookupScope(ctx, db, caller)
	if err != nil {
		return nil, 0, err
	}
	if req.Objective != "" {
		// Hidden IDs must neither select nor rank claims.
		if req.Question, err = visibleText(ctx, db, s, req.Objective); err != nil {
			return nil, 0, err
		}
		if req.Query, selection.goal = objectiveQuery(req.Question); req.Query == "" {
			return nil, 0, errObjective
		}
	}
	res := &contract.ContextResult{Scope: s.info()}
	block := &contract.ContextBlock{Notice: Notice}
	limit := 3
	if req.TaskID != "" {
		block.Task, selection.checkpointIDs, err = c.contextTask(ctx, db, s, req.TaskID)
		if err != nil {
			return nil, 0, err
		}
		if s != scope {
			return nil, 0, errNoScope
		}
		block.Task.Jobs = jobs[:min(len(jobs), 3)]
		block.Omitted = len(jobs) > 3
		res.Context = block
		selection.taskIndex = true
		limit = 2
	}
	var items []contract.ContextItem
	var partial bool
	if block.Task == nil || !closed(block.Task.State) {
		search := contract.SearchRequest{Query: req.Query, Question: req.Question, TaskID: req.TaskID, Files: req.Files, View: "working", Limit: 50}
		if search.Question == "" {
			search.Question = search.Query
		}
		found, err := c.searchLookup(ctx, db, s, ev, search, budget, "", "", &selection)
		if err != nil {
			return nil, 0, err
		}
		items, partial = contextItems(found, req.Brief)
		res.Stale = found.Omitted.Stale
		partial = partial || !found.Complete || found.Followup != nil && !found.Followup.Complete
		block.Omitted = block.Omitted || partial || len(items) > limit
		block.Items = items[:min(len(items), limit)]
		if len(block.Items) > 0 {
			res.Context = block
		}
	}
	if req.Explain {
		err = explainContext(res, budget, jobs, items, partial)
	}
	return res, budget, err
}

// Fit the ordinary envelope first. Reporting selection must neither displace
// a warning nor rerun an observation against a different filesystem state.
func explainContext(res *contract.ContextResult, budget int, jobs []contract.Line, items []contract.ContextItem, partial bool) error {
	counts := func() (int, int) {
		if res.Context == nil {
			return 0, 0
		}
		if res.Context.Task == nil {
			return 0, len(res.Context.Items)
		}
		return len(res.Context.Task.Jobs), len(res.Context.Items)
	}
	jobLimit, itemLimit := counts()
	raw, err := contract.FitResponse("context", res, budget)
	if err != nil {
		return err
	}
	keptJobs, keptItems := counts()
	e := &contract.ContextExplanation{Notice: Notice, PreviewBytes: len(raw), PartialLookup: partial, Choices: []contract.ContextChoice{}}
	if res.Context != nil && res.Context.Task != nil {
		t := res.Context.Task
		e.TaskID, e.Constraints, e.Blockers, e.TaskTruncated = t.ID, len(t.Constraints), len(t.Blockers), t.Truncated
	}
	add := func(ref, priority string, index, kept, limit int) {
		reason := "included"
		if index >= limit {
			reason = "preview_limit"
		} else if index >= kept {
			reason = "byte_budget"
		}
		e.Choices = append(e.Choices, contract.ContextChoice{Ref: ref, Priority: priority, Reason: reason})
	}
	for i, job := range jobs {
		priority := job.Outcome
		if job.State == ApStale || job.Outcome == "passed" {
			priority = job.State
		}
		add(job.Ref, priority, i, keptJobs, jobLimit)
	}
	for i, item := range items {
		priority := item.Group
		if item.FromFollowup && item.Group != "conflict" {
			priority = "followup"
		}
		add(item.ID, priority, i, keptItems, itemLimit)
	}
	res.Context, res.Explanation = nil, e
	return nil
}

func validateContextRequest(req contract.ContextRequest) error {
	if req.Mode != "working_set" && (req.Proposal != nil || len(req.Observations) > 0) || len(req.Observations) > 12 {
		return contract.Errf(contract.CodeInvalid, "only working_set accepts a proposal and up to 12 observations")
	}
	switch req.Mode {
	case "working_set", "shortlist":
		if req.TaskID == "" || req.Query != "" || req.Question != "" || len(req.Files) > 0 || req.Explain || req.Brief {
			return contract.Errf(contract.CodeInvalid, "working_set and shortlist require an explicit task and no preview options")
		}
	case "":
	default:
		return contract.Errf(contract.CodeInvalid, "unknown context mode")
	}
	if len(req.Query) > 512 || len(req.Question) > 2048 || len(req.TaskID) > 64 || len(req.Files) > 20 {
		return contract.Errf(contract.CodeInvalid, "query, question, task_id and files are bounded")
	}
	if req.Query == "" && req.TaskID == "" {
		return contract.Errf(contract.CodeInvalid, "provide a focused query, objective or explicit task ID")
	}
	for _, path := range req.Files {
		if len(path) > 1024 || !filepath.IsLocal(path) || path == "." || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
			return contract.Errf(contract.CodeInvalid, "files must be clean project-relative paths")
		}
	}
	return nil
}

func (c *Core) contextTask(ctx context.Context, db querier, s Scope, id string) (*contract.ContextTask, []string, error) {
	t, ok, err := c.loadTask(ctx, db, s, id)
	if err != nil {
		return nil, nil, err
	}
	if !ok || t.Worktree != s.Worktree {
		return nil, nil, contract.Errf(contract.CodeNotFound, "no such task in the caller's scope")
	}
	cp, err := latestCheckpoint(ctx, db, id)
	if err != nil {
		return nil, nil, err
	}
	if err := projectCheckpoint(ctx, db, s, cp); err != nil {
		return nil, nil, err
	}
	objective := cp.Objective
	if objective == "" {
		objective = t.Title
	}
	next := cp.NextAction
	if closed(t.State) {
		next = ""
	}
	objective, objectiveCut := contract.Truncate(contextText(objective), 160)
	next, nextCut := contract.Truncate(contextText(next), 160)
	truncated := objectiveCut || nextCut
	preview := func(values []string) []string {
		var out []string
		for _, v := range values[:min(2, len(values))] {
			text, cut := contract.Truncate(contextText(v), 120)
			out = append(out, text)
			truncated = truncated || cut
		}
		truncated = truncated || len(values) > 2
		return out
	}
	constraints, blockers := preview(cp.Constraints), preview(cp.Blockers)
	return &contract.ContextTask{
		ID: id, State: t.State, Objective: objective, NextAction: next,
		Constraints: constraints, Blockers: blockers, Truncated: truncated,
		ProgressFileAuthoritative: t.ProgressRef != "",
	}, cp.Decisions, nil
}

func contextText(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	return strings.Join(strings.Fields(s), " ")
}

// contextItems orders the compact items and reports whether a named lookup
// found claims that it does not emit.
func contextItems(found *contract.SearchResult, brief bool) ([]contract.ContextItem, bool) {
	var out []contract.ContextItem
	dropped := false
	for _, item := range found.Items {
		if item.Group == "conflict" {
			out = append(out, compactClaim(item))
		}
	}
	extra := found.Followup
	referringID := ""
	if extra != nil && extra.ReferringClaimID != "" {
		targets := namedContextTargets(extra)
		i := slices.IndexFunc(found.Items, func(item contract.Item) bool { return item.ID == extra.ReferringClaimID })
		if len(targets) > 0 && i >= 0 {
			referringID = found.Items[i].ID
			out = append(out, compactClaim(found.Items[i]))
			for _, target := range targets {
				out = append(out, followupClaim(target, referringID))
			}
		}
		dropped = referringID == "" || len(targets) < len(extra.Items)
	}
	if extra != nil && extra.ReferringClaimID == "" {
		out = append(out, followupClaim(extra.Items[0], ""))
	}
	for _, item := range found.Items {
		if item.Group != "conflict" && item.ID != referringID {
			preview := compactClaim(item)
			if brief && item.Group == "working" {
				// Keep short answers when a truncation flag would cost more.
				title := contextText(item.Title)
				if title != "" && len(title)+len(`,"truncated":true`) < len(preview.Text) {
					preview.Text, preview.Truncated = title, true
				}
			}
			out = append(out, preview)
		}
	}
	if extra != nil && extra.ReferringClaimID == "" {
		for _, item := range extra.Items[1:] {
			out = append(out, followupClaim(item, ""))
		}
	}
	return out, dropped
}

// namedContextTargets returns the claim with the named title. If a claim with
// that title is in unresolved conflict, it returns the claims with that title
// and their conflict partners from the same lookup. Several unconflicted
// matches are ambiguous and return none.
func namedContextTargets(extra *contract.SearchFollowup) []contract.Item {
	if !extra.Complete {
		return nil
	}
	named, partners := map[string]bool{}, map[string]bool{}
	conflict := false
	for _, item := range extra.Items {
		if !strings.EqualFold(item.Title, extra.Query) {
			continue
		}
		named[item.ID] = true
		if item.Group == "conflict" {
			conflict = true
			for _, id := range item.ConflictsWith {
				partners[id] = true
			}
		}
	}
	if len(named) != 1 && !conflict {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(extra.Items), func(item contract.Item) bool { return !named[item.ID] && !partners[item.ID] })
}

func followupClaim(item contract.Item, referring string) contract.ContextItem {
	out := compactClaim(item)
	out.FromFollowup = true
	out.ReferringClaimID = referring
	return out
}

func compactClaim(item contract.Item) contract.ContextItem {
	out := contract.ContextItem{ID: item.ID, Group: item.Group, ReasonCode: item.ReasonCode}
	verified := item.Applicability == ApCurrent || item.Applicability == ApDurable
	if item.Group == "working" {
		out.Applicability = item.Applicability
	}
	if item.Group == "conflict" && !verified {
		out.Text = "Unresolved conflict; applicability not established. Inspect the claim and evidence."
		return out
	}
	title, body := contextText(item.Title), contextText(item.Preview)
	text := title
	if body != "" {
		if repeatsTitle(body, title) {
			text = body
		} else {
			text = title + ": " + body
		}
	}
	if item.Group == "conflict" {
		text = "Unresolved conflict: " + text
	}
	out.Text, out.Truncated = contract.Truncate(text, 220)
	out.Truncated = out.Truncated || item.Truncated
	return out
}

func repeatsTitle(body, title string) bool {
	suffix, found := strings.CutPrefix(strings.ToLower(body), strings.ToLower(title))
	return found && (suffix == "" || strings.ContainsRune(" :;,.!?", rune(suffix[0])))
}

// contextReferenceMatch scores a claim about a requested file or about a symbol
// that the query names among its accepted terms.
func contextReferenceMatch(req contract.SearchRequest, terms searchTerms, refs []refRow) float64 {
	best := 0.0
	for _, ref := range refs {
		score := 0.0
		if ref.Detail.Path != "" && (ref.Detail.Path == terms.path || slices.Contains(req.Files, ref.Detail.Path)) {
			score += 6
		}
		if ref.Detail.Symbol != "" && terms.words[ref.Detail.Symbol] {
			score += 6
		}
		best = max(best, score)
	}
	return best
}
