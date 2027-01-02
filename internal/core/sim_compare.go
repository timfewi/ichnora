package core

import (
	"context"

	"github.com/timfewi/ichnora/internal/contract"
)

func projectAttempt(ctx context.Context, q querier, s Scope, a *contract.SimAttempt) error {
	return visibleFields(ctx, q, s, &a.Attempt, &a.Cause, &a.Change, &a.Prediction, &a.Context, &a.Outcome, &a.Evidence)
}

func (c *Core) compareAttempts(ctx context.Context, q querier, s Scope, problem string, left, right contract.SimAttempt) (*contract.SimComparison, error) {
	out := &contract.SimComparison{Problem: problem}
	out.Left.SimAttempt, out.Right.SimAttempt = left, right
	var cache sourceCache
	for _, side := range []*contract.SimComparedAttempt{&out.Left, &out.Right} {
		path := side.Evidence
		if err := projectAttempt(ctx, q, s, &side.SimAttempt); err != nil {
			return nil, err
		}
		switch {
		case side.ObservedAt == "":
			side.EvidenceStatus = "pending"
		case side.Evidence != path || side.EvidenceSHA256 == "" || side.EvidenceWorktree == "":
			side.EvidenceStatus = "unavailable"
		case side.EvidenceWorktree != s.Worktree:
			side.EvidenceStatus = "other_worktree"
		default:
			file := cache.file(c, s.Root, path)
			switch {
			case file.err != nil:
				side.EvidenceStatus = "unavailable"
			case file.digest == side.EvidenceSHA256:
				side.EvidenceStatus = "match"
			default:
				side.EvidenceStatus = "changed"
			}
		}
	}
	if left.Change == out.Left.Change && right.Change == out.Right.Change {
		out.SameChange = new(left.Change == right.Change)
	}
	if left.Context == out.Left.Context && right.Context == out.Right.Context {
		out.SameContext = new(left.Context == right.Context)
	}
	return out, nil
}
