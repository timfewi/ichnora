package core

import (
	"context"
	"math"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/ingest"
)

// classify places a claim into a retrieval group.
func classify(status, applicability string, conflicts int) string {
	switch {
	case status == "disputed" || (conflicts > 0 && active(status)):
		return "conflict"
	case status == "superseded" || status == "invalidated":
		return "history"
	case applicability == ApStale || applicability == ApExpired:
		return "history"
	case active(status) && (applicability == ApCurrent || applicability == ApDurable):
		return "working"
	}
	return "lead"
}

func (c *Core) rankClaim(ctx context.Context, q querier, ev *evaluator, s Scope, cl claimRow, req contract.SearchRequest, terms []string, supportMemo map[string][]string, now time.Time, compact bool) (ranked, error) {
	refs, err := loadRefs(ctx, q, cl.ID)
	if err != nil {
		return ranked{}, err
	}
	v, err := ev.effective(q, s, cl, refs, 0)
	if err != nil {
		return ranked{}, err
	}
	conflicts, err := conflictsOf(ctx, q, s, cl.ID)
	if err != nil {
		return ranked{}, err
	}
	roots, err := claimSupportRoots(ctx, q, s.ProjectID, cl.ID, 0, supportMemo)
	if err != nil {
		return ranked{}, err
	}
	visible, err := projectRefs(ctx, q, s, refs)
	if err != nil {
		return ranked{}, err
	}
	cl.Lineage = lineageOf(cl.ID, roots)
	if !compact {
		return rankEvaluatedClaim(cl, req, terms, s, visible, v, conflicts, len(roots), now), nil
	}
	base := req
	base.Files = nil
	rank := rankEvaluatedClaim(cl, base, nil, s, visible, v, conflicts, len(roots), now)
	rank.score += contextRelevance(req, cl, visible, terms)
	return rank, nil
}

// rankEvaluatedClaim scores already-evaluated data without database, filesystem
// or external-tool calls. Validation and ranking have independent responsibilities.
func rankEvaluatedClaim(cl claimRow, req contract.SearchRequest, terms []string, s Scope, refs []refRow, v verdict, conflicts []string, support int, now time.Time) ranked {
	group := classify(cl.Status, v.state, len(conflicts))
	lost := 0
	for _, r := range refs {
		if r.Role == "support" && r.State == "lost" {
			lost++
		}
	}
	text := cl.Title + " " + cl.Body
	// A claim without a body is fully described by its title.
	pv, trunc := preview(cl.Body)
	item := contract.Item{ID: cl.ID, Group: group, Kind: cl.Kind, Title: cl.Title, Preview: pv, Truncated: trunc,
		Status: cl.Status, Applicability: v.state, Reasons: []string{}, TaskID: cl.Task, ReplacedBy: cl.SupersededBy,
		ConflictsWith: conflicts,
		Provenance: contract.Provenance{Origin: originLabel(cl.Origin), CreatedAt: contract.Seconds(cl.Created),
			EventTime: contract.Seconds(cl.EventTime), ValidatedAt: contract.Seconds(cl.Validated), Support: support,
			LostSupport: lost, Derivation: cl.Transform}}
	if cl.Project != s.ProjectID {
		item.Provenance.SharedFrom = "shared claim from another project"
	} else if cl.Worktree != s.Worktree {
		item.Provenance.SourceWorktree = cl.Worktree
	}
	score := 0.0
	if req.TaskID != "" && cl.Task == req.TaskID {
		score += 8
		item.Reasons = append(item.Reasons, "task match")
	}
	for _, f := range req.Files {
		for _, r := range refs {
			if (r.Kind == "file" || r.Kind == "ast" || r.Kind == "json_field") && r.Detail.Path == f {
				score += 6
				item.Reasons = appendOnce(item.Reasons, "file match: "+f)
			}
		}
	}
	if n, ok := coverage(terms, text); ok {
		score += 4 * float64(n) / float64(len(terms))
		if n < len(terms) {
			// A full match is the expected case; only a partial one explains a rank.
			item.Reasons = append(item.Reasons, "terms matched: "+itoa(n)+"/"+itoa(len(terms)))
		}
		if hit, _ := coverage(terms, cl.Title); hit > 0 {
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
		statement := []string{cl.Lineage, cl.Project, cl.Worktree, cl.Kind, cl.Title, cl.Body, cl.Rationale, cl.Task, cl.Expires, cl.EventTime, cl.Status, v.state, mustJSON(evidence)}
		duplicateKey = ingest.Digest([]byte(mustJSON(statement)))
	}
	return ranked{item: item, group: group, score: score, created: cl.Created, duplicateKey: duplicateKey,
		unknown: v.state == ApUnknown || v.state == ApUnchecked}
}
