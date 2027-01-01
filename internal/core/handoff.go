package core

import (
	"context"

	"github.com/timfewi/ichnora/internal/contract"
)

// CompareHandoff reads one accepted checkpoint in the receiver's scope. It
// does not read execution records or transfer the task to the receiver.
func (c *Core) CompareHandoff(ctx context.Context, caller Caller, req contract.CompareHandoffRequest) (*contract.HandoffComparison, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	entry := req.Entry
	if _, err := contract.NewHandoff([]contract.HandoffEntry{entry}); err != nil {
		return nil, 0, err
	}
	s, err := c.scopeAt(ctx, c.store.Read(), caller)
	if err != nil {
		return nil, 0, err
	}
	if entry.ProjectID != s.ProjectID || entry.WorktreeID == s.Worktree {
		return nil, 0, contract.Errf(contract.CodeOutOfScope, "compare needs another worktree of this project")
	}
	v, err := c.viewTask(ctx, s, entry.TaskID)
	if err != nil {
		return nil, 0, err
	}
	defer v.db.Rollback()
	if v.task.Worktree != entry.WorktreeID || v.ev.root(v.task.Worktree) == "" {
		return nil, 0, errTaskWorktree
	}
	if v.revision < 1 || v.revision > v.task.Revision {
		return nil, 0, contract.InvalidStoredData()
	}
	attention := map[string]bool{}
	resume, set, err := v.checkpointPreview(ctx, budget, nil, attention)
	if err != nil {
		return nil, 0, err
	}
	coverage, err := v.checkCoverage(set, attention)
	if err != nil {
		return nil, 0, err
	}
	if set != nil {
		v.checkSourceFiles(set.Required, attention)
	}
	if v.task.ProgressRef != "" {
		for _, tree := range []string{v.task.Worktree, s.Worktree} {
			state, err := v.ev.progressAt(v.db, v.task.ID, tree)
			if err != nil {
				return nil, 0, err
			}
			if state != "unchanged" {
				attention["progress_"+state] = true
			}
		}
		resume.Authority = "Compare the authoritative progress file in both worktrees before relying on this checkpoint."
	}
	verified := v.noteLines(attention, resume.Lines) || coverage != nil && coverage.Status == "ready"
	evidence, codes := evidenceStatus(attention, verified)
	if evidence == "verified" {
		evidence = "current"
		if attention["check_failed"] || attention["check_skipped"] {
			evidence = "unknown"
		}
	}
	return &contract.HandoffComparison{
		ResumeResult: resume, Role: entry.Role, Exported: entry.Revision, DependsOn: entry.DependsOn,
		Comparison: entry.Compare(v.task), Evidence: evidence, Attention: codes,
		Checkpoint: contract.CheckpointRef{ID: v.checkpointID, Revision: v.revision, CreatedAt: contract.Seconds(v.checkpointAt)},
	}, budget, nil
}

// Working-set coverage checks exact files in the caller's checkout. At a
// handoff the source files must still match their checkpoint digests, too.
func (v *taskView) checkSourceFiles(refs []contract.Requirement, attention map[string]bool) {
	root := v.ev.root(v.task.Worktree)
	for _, ref := range refs {
		if ref.Fidelity != "exact" {
			continue
		}
		f := v.ev.file(root, ref.Path)
		if f.err != nil {
			attention["working_set_missing"] = true
		} else if f.digest != ref.SHA256 {
			attention["working_set_stale"] = true
		}
	}
}
