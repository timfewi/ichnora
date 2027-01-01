package core

import (
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

type decided struct {
	group string
	line  contract.Line
	at    string
}

func (ev *evaluator) progressState(db querier, t contract.Task) (string, error) {
	return ev.progressAt(db, t.ID, t.Worktree)
}

func (ev *evaluator) progressAt(db querier, taskID, worktree string) (string, error) {
	var raw string
	if err := db.QueryRowContext(ev.ctx, "SELECT progress_ref FROM tasks WHERE id=?", taskID).Scan(&raw); err != nil {
		return "", err
	}
	progress, err := contract.StoredProgress(raw)
	if err != nil {
		return "", err
	}
	f := ev.file(ev.root(worktree), progress.Path)
	if f.err != nil {
		return "unavailable", nil
	}
	if f.digest != progress.SHA256 {
		return "changed", nil
	}
	return "unchanged", nil
}

// Resume and working sets must see the same linked claims and active conflicts.
// Only explicitly requested working-set statements need their supporting links.
func (ev *evaluator) taskEvidence(db querier, s Scope, task string, decisions []string, requested map[string]contract.Material) ([]decided, error) {
	ctx := ev.ctx
	ids := map[string]bool{}
	for _, d := range decisions {
		ids[d] = true
	}
	for id := range requested {
		ids[id] = true
	}
	for id := range ids {
		if _, ok, err := inScopeClaim(ctx, db, s, id); err != nil {
			return nil, err
		} else if !ok {
			delete(ids, id)
		}
	}
	linked := map[string]claimRow{}
	if err := walkClaims(ctx, db, s, contract.SearchRequest{TaskID: task}, searchTerms{}, "", "", func(cl claimRow) error {
		ids[cl.ID] = true
		linked[cl.ID] = cl
		return nil
	}); err != nil {
		return nil, err
	}
	var claims []decided
	orderedIDs := slices.Sorted(maps.Keys(ids))
	for batch := range slices.Chunk(orderedIDs, candidateBatch) {
		evidence, err := batchEvidence(ctx, db, s, batch, ev.now)
		if err != nil {
			return nil, err
		}
		for _, id := range batch {
			cl, ok := linked[id]
			if !ok {
				cl, err = scanClaim(db.QueryRowContext(ctx, `SELECT `+claimColumns+` FROM claims c WHERE c.id = ?`, id))
				if err != nil {
					return nil, err
				}
			}
			refs := evidence[id].refs
			v, err := ev.effective(db, s, cl, refs, 0)
			if err != nil {
				return nil, err
			}
			if err := projectClaim(ctx, db, s, &cl); err != nil {
				return nil, err
			}
			d := decisionLine(cl, v, evidence[id].conflicts)
			if _, want := requested[id]; want && d.group == "working" {
				visible, err := projectRefs(ctx, db, s, refs, cl.Project != s.ProjectID)
				if err != nil {
					return nil, err
				}
				m := contract.Material{ClaimID: id, Status: cl.Status, Applicability: v.state, Text: d.line.Text}
				for _, r := range visible {
					if r.Role == "support" && r.State == "ok" {
						m.Links = append(m.Links, r.Kind+":"+r.displayRef())
					}
				}
				m.Version = digestBytes([]byte(mustJSON([]any{cl.Revision, m})))
				requested[id] = m
			}
			if _, want := requested[id]; requested == nil || want || d.group == "conflict" {
				claims = append(claims, d)
			}
		}
	}
	sort.Slice(claims, func(i, j int) bool {
		if groupOrder[claims[i].group] != groupOrder[claims[j].group] {
			return groupOrder[claims[i].group] < groupOrder[claims[j].group]
		}
		if claims[i].at != claims[j].at {
			return claims[i].at > claims[j].at
		}
		return claims[i].line.Ref < claims[j].line.Ref
	})
	return claims, nil
}

func decisionLine(cl claimRow, v verdict, conflicts []string) decided {
	group := classify(cl.Status, v.state, len(conflicts))
	text := cl.Title
	if cl.Body != "" {
		text += ": " + cl.Body
	}
	section := map[string]string{"conflict": "conflict", "working": "decision", "lead": "lead", "history": "history"}[group]
	if group == "working" && cl.Kind != "decision" {
		section = "fact"
	}
	var reasons []string
	if cl.Status != "observed" {
		reasons = append(reasons, "status "+cl.Status)
	}
	reasons = append(reasons, firstN(v.reasons, 2)...)
	if cl.SupersededBy != "" {
		reasons = append(reasons, "replaced by "+cl.SupersededBy)
	}
	if len(conflicts) > 0 {
		reasons = append(reasons, "conflicts with "+strings.Join(conflicts, ", "))
	}
	return decided{group, contract.Line{Section: section, Text: text, Ref: cl.ID, Status: cl.Status, ReasonCode: v.code, State: v.state, Reasons: reasons}, cl.Created}
}
