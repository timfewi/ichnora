package core

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/timfewi/ichnora/internal/contract"
)

// classify places a claim into a retrieval group.
func classify(status, applicability string, conflicts int) string {
	switch {
	case applicability == ApFuture || applicability == ApExpired:
		return "history"
	case status == "disputed" || (conflicts > 0 && active(status)):
		return "conflict"
	case status == "superseded" || status == "invalidated":
		return "history"
	case applicability == ApStale:
		return "history"
	case active(status) && (applicability == ApCurrent || applicability == ApDurable):
		return "working"
	}
	return "lead"
}

// needsReview reports an active claim whose checks no longer pass. A lead that
// never declared a check is not one of them.
func needsReview(status, applicability string) bool {
	return active(status) && (applicability == ApStale || applicability == ApExpired || applicability == ApUnknown)
}

func (c *Core) rankClaim(ctx context.Context, q querier, ev *evaluator, s Scope, cl claimRow, evidence candidateEvidence, req contract.SearchRequest, terms searchTerms, supportMemo map[string][]string, now time.Time, compact bool) (ranked, error) {
	refs, conflicts := evidence.refs, evidence.conflicts
	v, err := ev.effective(q, s, cl, refs, 0)
	if err != nil {
		return ranked{}, err
	}
	visible, err := projectRefs(ctx, q, s, refs, cl.Project != s.ProjectID)
	if err != nil {
		return ranked{}, err
	}
	graph := supportGraph{project: s.ProjectID, memo: supportMemo}
	roots, err := graph.fromRefs(ctx, q, cl.ID, cl.Kind, visible, 0)
	if err != nil {
		return ranked{}, err
	}
	if err := projectClaim(ctx, q, s, &cl); err != nil {
		return ranked{}, err
	}
	cl.Lineage = lineageOf(cl.ID, roots)
	if !compact {
		return rankEvaluatedClaim(cl, req, terms, s, visible, v, conflicts, len(roots), now), nil
	}
	base := req
	base.Files = nil
	rank := rankEvaluatedClaim(cl, base, terms, s, visible, v, conflicts, len(roots), now)
	if rank.identifier && (rank.group == "working" || rank.group == "conflict") {
		rank.match, rank.item.WeakMatch = matchFull, false
	}
	if reference := contextReferenceMatch(req, terms, visible); reference > 0 {
		rank.score += reference
		rank.referenced = true
		rank.match, rank.item.WeakMatch = matchFull, false
	}
	return rank, nil
}

// rankEvaluatedClaim scores already-evaluated data without database, filesystem
// or external-tool calls. Validation and ranking have independent responsibilities.
func rankEvaluatedClaim(cl claimRow, req contract.SearchRequest, terms searchTerms, s Scope, refs []refRow, v verdict, conflicts []string, support int, now time.Time) ranked {
	group := classify(cl.Status, v.state, len(conflicts))
	lost := 0
	for _, r := range refs {
		if r.Role == "support" && r.State == "lost" {
			lost++
		}
	}
	// A claim without a body is fully described by its title.
	pv, trunc := preview(cl.Body)
	origin, _ := originLabel(cl.Origin)
	item := contract.Item{ID: cl.ID, Group: group, Kind: cl.Kind, Title: cl.Title, Preview: pv, Truncated: trunc,
		ValidFrom: cl.ValidFrom, ExpiresAt: cl.Expires, ReviewDueAt: cl.ReviewDueAt,
		ReviewDue: cl.ReviewDueAt != "" && cl.ReviewDueAt <= now.UTC().Format(contract.TimeFormat),
		Revision:  cl.Revision, Status: cl.Status, Applicability: v.state, ReasonCode: v.code,
		Reasons: []string{}, TaskID: cl.Task, ReplacedBy: cl.SupersededBy,
		ConflictsWith: conflicts,
		Provenance: contract.Provenance{Origin: origin, CreatedAt: contract.Seconds(cl.Created),
			EventTime: contract.Seconds(cl.EventTime), ValidatedAt: contract.Seconds(cl.Validated), Support: support,
			LostSupport: lost, Derivation: cl.Transform}}
	if cl.Project != s.ProjectID {
		item.Provenance.SharedFrom = "shared claim from another project"
	} else if cl.Worktree != s.Worktree {
		item.Provenance.SourceWorktree = cl.Worktree
	}
	score := 0.0
	titleHits, hits, first, named := terms.countHits(cl.Title, cl.Body, cl.Rationale)
	match := terms.level(hits, titleHits)
	incidental := false
	if hits == 1 && len(terms.list) > 1 && !named {
		incidental = strings.IndexFunc(first, func(r rune) bool { return !unicode.IsNumber(r) }) < 0
		if terms.path != "" {
			incidental = !slices.ContainsFunc(refs, func(r refRow) bool { return r.Detail.Path == terms.path })
		}
	}
	item.WeakMatch = (weakMatch(hits, titleHits) || incidental) && req.FileFilter == ""
	if req.TaskID != "" && cl.Task == req.TaskID {
		score += 8
		item.Reasons = append(item.Reasons, "task match")
	}
	for _, f := range req.Files {
		for _, r := range refs {
			if (r.Kind == "file" || r.Kind == "ast" || r.Kind == "json_field") && r.Detail.Path == f {
				score += 6
				match, item.WeakMatch = matchFull, false
				item.Reasons = appendOnce(item.Reasons, "file match: "+f)
			}
		}
	}
	if all := len(terms.list); hits > 0 {
		score += 4 * float64(hits) / float64(all)
		if hits < all {
			// A full match is the expected case; only a partial one explains a rank.
			item.Reasons = append(item.Reasons, "terms matched: "+strconv.Itoa(hits)+"/"+strconv.Itoa(all))
		}
		if titleHits > 0 {
			score++
		}
	}
	switch v.state {
	case ApCurrent:
		score += 2
	case ApDurable:
		score += 1.5
	}
	// applicability is its own field; reasons carry only what explains it.
	item.Reasons = append(item.Reasons, firstN(v.reasons, 3)...)
	if t, err := time.Parse(contract.TimeFormat, cl.Created); err == nil {
		days := now.Sub(t).Hours() / 24
		score += 1 / (1 + math.Max(days, 0)/30)
	}
	var duplicateKey string
	if (group == "working" || group == "lead") && !strings.HasPrefix(cl.Lineage, "self:") {
		type identity struct {
			Role, Kind, Ref string
			Detail          contract.Ref
		}
		evidence := make([]identity, 0, len(refs))
		for _, r := range refs {
			evidence = append(evidence, identity{r.Role, r.Kind, r.Ref, r.Detail})
		}
		statement := []string{cl.Lineage, cl.Project, cl.Worktree, cl.Kind, cl.Title, cl.Body, cl.Rationale, cl.Task, cl.ValidFrom, cl.ReviewDueAt, cl.Expires, cl.EventTime, cl.Status, v.state, mustJSON(evidence)}
		duplicateKey = digestBytes([]byte(mustJSON(statement)))
	}
	return ranked{item: item, group: group, score: score, hits: hits, identifier: named, incidental: incidental, match: match, created: cl.Created, duplicateKey: duplicateKey, shared: cl.Project != s.ProjectID,
		unknown: v.state == ApUnknown || v.state == ApUnchecked}
}
