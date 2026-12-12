package core

import (
	"context"
	"path/filepath"
	"slices"
	"strings"
	"unicode"

	"github.com/timfewi/ichnora/internal/contract"
)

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
	if err := validateContextRequest(req); err != nil {
		return nil, 0, err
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
	res := &contract.ContextResult{Scope: s.info()}
	block := &contract.ContextBlock{Notice: Notice}
	selection := contextSearch{}
	limit := 3
	if req.TaskID != "" {
		block.Task, selection.checkpointIDs, err = c.contextTask(ctx, db, s, req.TaskID)
		if err != nil {
			return nil, 0, err
		}
		res.Context = block
		if closed(block.Task.State) {
			return res, budget, nil
		}
		selection.taskIndex = true
		limit = 2
	}
	search := contract.SearchRequest{Query: req.Query, Question: req.Question, TaskID: req.TaskID, Files: req.Files, View: "working", Limit: 50}
	if search.Question == "" {
		search.Question = search.Query
	}
	found, err := c.searchLookup(ctx, db, s, ev, search, budget, "", "", &selection)
	if err != nil {
		return nil, 0, err
	}
	items, droppedFollowup := contextItems(found)
	block.Items = items
	block.Omitted = droppedFollowup || len(block.Items) > limit || !found.Complete || found.Followup != nil && !found.Followup.Complete
	block.Items = block.Items[:min(len(block.Items), limit)]
	if len(block.Items) > 0 {
		res.Context = block
	}
	return res, budget, nil
}

func validateContextRequest(req contract.ContextRequest) error {
	if len(req.Query) > 512 || len(req.Question) > 2048 || len(req.TaskID) > 64 || len(req.Files) > 20 {
		return contract.Errf(contract.CodeInvalid, "query, question, task_id and files are bounded")
	}
	if req.Query == "" && req.TaskID == "" {
		return contract.Errf(contract.CodeInvalid, "provide a focused query or explicit task ID")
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
	return &contract.ContextTask{ID: id, State: t.State, Objective: objective, NextAction: next,
		ProgressFileAuthoritative: t.ProgressRef != "", Truncated: objectiveCut || nextCut}, cp.Decisions, nil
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
func contextItems(found *contract.SearchResult) ([]contract.ContextItem, bool) {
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
			out = append(out, compactClaim(item))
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

func contextRelevance(req contract.SearchRequest, cl claimRow, refs []refRow, terms []string) float64 {
	words := wordRE.FindAllString(strings.ToLower(cl.Title+" "+cl.Body), -1)
	hits := 0
	for _, term := range terms {
		if slices.Contains(words, term) {
			hits++
		}
	}
	score := float64(hits) * 4 / float64(max(len(terms), 1))
	score += contextReferenceMatch(req, refs)
	return score
}

func contextReferenceMatch(req contract.SearchRequest, refs []refRow) float64 {
	symbols := wordRE.FindAllString(req.Query, 32)
	best := 0.0
	for _, ref := range refs {
		score := 0.0
		if ref.Detail.Path != "" && slices.Contains(req.Files, ref.Detail.Path) {
			score += 6
		}
		if ref.Detail.Symbol != "" && slices.Contains(symbols, ref.Detail.Symbol) {
			score += 6
		}
		best = max(best, score)
	}
	return best
}
