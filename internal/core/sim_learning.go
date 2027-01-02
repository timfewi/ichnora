package core

import (
	"context"
	"path/filepath"

	"github.com/timfewi/ichnora/internal/contract"
)

// Use the persistent attempt reference as the retry key. The transform
// distinguishes this one generated observation from later manual claims.
const simTransform = "sim-outcome/1"

func (c *Core) prepareTrial(s Scope, req contract.SimRequest, cache *sourceCache) (*preparedClaim, error) {
	key := req.Problem + "/" + req.Attempt
	in := contract.ClaimInput{
		Kind: "observation", Title: "Trial " + key, Body: "Reported outcome: " + req.Outcome,
		Support: []contract.Ref{{Kind: "attempt", Ref: key}},
	}
	// The attempt permanently records what was tried. Reuse additionally
	// requires the original result file and every declared input to match.
	seen := map[string]bool{}
	for _, path := range append([]string{req.Evidence}, req.LearnFrom...) {
		if !filepath.IsLocal(path) || filepath.Clean(path) != path || path == "." {
			return nil, contract.Errf(contract.CodeInvalid, "learning requires clean project-relative paths")
		}
		file := cache.file(c, s.Root, path)
		if file.err != nil {
			return nil, file.err
		}
		if seen[file.resolved] {
			return nil, contract.Errf(contract.CodeInvalid, "learning requires distinct inputs and evidence")
		}
		seen[file.resolved] = true
		in.Depends = append(in.Depends, contract.Ref{Kind: "file", Path: path})
	}
	prepared, err := c.prepare(s, in, cache)
	if err != nil {
		return nil, err
	}
	prepared.in.Transform = simTransform
	return &prepared, nil
}

// Replays never promote old history or create a fresh claim for changed
// inputs. Compare paths and digests independently of argument order.
func replayTrial(ctx context.Context, q querier, s Scope, trial *preparedClaim) (string, error) {
	ids, err := texts(ctx, q, `SELECT c.id FROM claims c JOIN refs r ON r.claim_id=c.id
		WHERE c.project_id=? AND c.worktree_id=? AND c.transform=? AND r.role='support'
		AND r.kind='attempt' AND r.ref=? LIMIT 2`, s.ProjectID, s.Worktree, simTransform, trial.in.Support[0].Ref)
	if err != nil {
		return "", err
	}
	conflict := contract.Errf(contract.CodeConflict, "attempt has no matching learned observation")
	if len(ids) != 1 {
		return "", conflict
	}
	refs, err := loadRefs(ctx, q, ids[0])
	if err != nil {
		return "", err
	}
	if len(refs) != len(trial.refs) {
		return "", conflict
	}
	want := map[string]string{}
	for _, r := range trial.refs {
		if r.role == "depends" {
			want[r.ref] = r.detail.SHA256
		}
	}
	for _, r := range refs {
		if r.Role == "depends" && r.Kind == "file" && want[r.Ref] == r.Detail.SHA256 {
			delete(want, r.Ref)
		}
	}
	if len(want) != 0 {
		return "", conflict
	}
	return ids[0], nil
}
