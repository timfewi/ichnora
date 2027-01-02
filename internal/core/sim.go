package core

import (
	"context"
	"database/sql"
	"errors"
	"regexp"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

var simKey = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}$`)

func (c *Core) Sim(ctx context.Context, caller Caller, req contract.SimRequest) (any, int, error) {
	if !simKey.MatchString(req.Problem) {
		return nil, 0, contract.Errf(contract.CodeInvalid, "problem must be a stable identifier of up to 80 characters")
	}
	if req.LearnFrom != nil && (req.Action != "observe" || len(req.LearnFrom) == 0 || len(req.LearnFrom) > 8) {
		return nil, 0, contract.Errf(contract.CodeInvalid, "only observe accepts learn_from with one to eight files")
	}
	if req.Action != "compare" && (req.Left != "" || req.Right != "") {
		return nil, 0, contract.Errf(contract.CodeInvalid, "only compare accepts left and right")
	}
	if req.Action == "history" || req.Action == "compare" {
		if !caller.Has(contract.RoleReader) {
			return nil, 0, errForbidden
		}
		if req.Attempt != "" || req.SimProposal != (contract.SimProposal{}) || req.Outcome != "" || req.Evidence != "" {
			return nil, 0, contract.Errf(contract.CodeInvalid, "SIM reads do not accept write fields")
		}
		if req.Action == "compare" && (!simKey.MatchString(req.Left) || !simKey.MatchString(req.Right) || req.Left == req.Right || req.Offset != 0 || req.Limit != 0) {
			return nil, 0, contract.Errf(contract.CodeInvalid, "compare requires two distinct attempt keys and no paging options")
		}
		return c.simRead(ctx, caller, req)
	}
	if !caller.Has(contract.RoleCapture) {
		return nil, 0, errForbidden
	}
	if !simKey.MatchString(req.Attempt) || req.Offset != 0 || req.Limit != 0 || req.MaxBytes != 0 {
		return nil, 0, contract.Errf(contract.CodeInvalid, "writes require a stable attempt identifier and no paging options")
	}
	s, err := c.scope(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	result := map[string]string{"problem": req.Problem, "attempt": req.Attempt}
	var learned *preparedClaim
	var evidenceSHA string
	switch req.Action {
	case "propose":
		if req.Outcome != "" || req.Evidence != "" {
			return nil, 0, contract.Errf(contract.CodeInvalid, "record the prediction before submitting the observation")
		}
		for _, field := range []struct{ name, value string }{
			{"cause", req.Cause}, {"change", req.Change}, {"prediction", req.Prediction}, {"context", req.Context},
		} {
			if err := boundedText(field.name, field.value, 1200, true); err != nil {
				return nil, 0, err
			}
		}
	case "observe":
		if req.SimProposal != (contract.SimProposal{}) {
			return nil, 0, contract.Errf(contract.CodeInvalid, "observations cannot modify the proposal")
		}
		if err := boundedText("outcome", req.Outcome, 1200, true); err != nil {
			return nil, 0, err
		}
		var cache sourceCache
		ref, err := c.prepareRef(s, "support", contract.Ref{Kind: "file", Path: req.Evidence}, &cache)
		if err != nil {
			return nil, 0, err
		}
		evidenceSHA = ref.detail.SHA256
		if len(req.LearnFrom) > 0 {
			learned, err = c.prepareTrial(s, req, &cache)
			if err != nil {
				return nil, 0, err
			}
		}
	default:
		return nil, 0, contract.Errf(contract.CodeInvalid, "action must be propose, observe, history or compare")
	}
	err = c.write(ctx, func(tx *sql.Tx) error {
		if err := c.checkCapacity(); err != nil {
			return err
		}
		current, ok, err := c.resolvePath(ctx, tx, caller.Cwd)
		if err != nil {
			return err
		}
		if !ok || current != s {
			return errNoScope
		}
		var before contract.SimAttempt
		query := `SELECT cause, intervention, prediction, context, outcome, evidence, evidence_sha256, evidence_worktree FROM sim_attempts
			WHERE project_id = ? AND problem = ? AND attempt = ?`
		err = tx.QueryRowContext(ctx, query, s.ProjectID, req.Problem, req.Attempt).Scan(&before.Cause, &before.Change,
			&before.Prediction, &before.Context, &before.Outcome, &before.Evidence, &before.EvidenceSHA256, &before.EvidenceWorktree)
		missing := errors.Is(err, sql.ErrNoRows)
		if err != nil && !missing {
			return err
		}
		switch {
		case req.Action == "propose" && !missing:
			if before.SimProposal == req.SimProposal {
				return nil
			}
			return contract.Errf(contract.CodeConflict, "attempt already has a different proposal")
		case req.Action == "observe" && missing:
			return contract.Errf(contract.CodeNotFound, "propose this attempt before recording an outcome")
		case req.Action == "observe" && before.Outcome != "":
			if before.Outcome == req.Outcome && before.Evidence == req.Evidence && before.EvidenceSHA256 == evidenceSHA && before.EvidenceWorktree == s.Worktree {
				if learned != nil {
					id, err := replayTrial(ctx, tx, s, learned)
					if err != nil {
						return err
					}
					result["claim_id"] = id
				}
				return nil
			}
			return contract.Errf(contract.CodeConflict, "attempt already has a different observation")
		}
		if err := c.checkCapacity(); err != nil {
			return err
		}
		if req.Action == "propose" {
			_, err = tx.ExecContext(ctx, `INSERT INTO sim_attempts (project_id, problem, attempt, cause, intervention, prediction, context, proposed_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, s.ProjectID, req.Problem, req.Attempt, req.Cause, req.Change, req.Prediction, req.Context, c.now())
		} else {
			_, err = tx.ExecContext(ctx, `UPDATE sim_attempts SET outcome = ?, evidence = ?, evidence_sha256 = ?, evidence_worktree = ?, observed_at = ?
				WHERE project_id = ? AND problem = ? AND attempt = ?`, req.Outcome, req.Evidence, evidenceSHA, s.Worktree, c.now(), s.ProjectID, req.Problem, req.Attempt)
		}
		if err != nil {
			return err
		}
		if learned != nil {
			// The attempted change is immutable and was bounded at proposal.
			learned.in.Body += " Tried: " + before.Change
			at := c.now()
			ack := acknowledgement{at: at, journal: newJournal(ctx, tx, at), subjects: map[subject]bool{}}
			if err := c.insertClaims(ctx, tx, caller, s, &ack, []preparedClaim{*learned}); err != nil {
				return err
			}
			result["claim_id"] = ack.IDs[0]
			return nil
		}
		return store.BumpProject(ctx, tx, s.ProjectID)
	})
	return result, 0, err
}

func (c *Core) simRead(ctx context.Context, caller Caller, req contract.SimRequest) (any, int, error) {
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	if req.Offset < 0 || req.Limit < 0 || req.Limit > 50 {
		return nil, 0, contract.Errf(contract.CodeInvalid, "offset must be nonnegative and limit at most 50")
	}
	if req.Limit == 0 {
		req.Limit = 10
	}
	tx, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback()
	s, err := c.scopeAt(ctx, tx, caller)
	if err != nil {
		return nil, 0, err
	}
	problem, err := visibleText(ctx, tx, s, req.Problem)
	if err != nil {
		return nil, 0, err
	}
	query := `SELECT attempt, cause, intervention, prediction, context, proposed_at, outcome, evidence,
		evidence_sha256, evidence_worktree, observed_at FROM sim_attempts WHERE project_id = ? AND problem = ?`
	args := []any{s.ProjectID, req.Problem}
	if req.Action == "compare" {
		query += " AND attempt IN (?, ?) ORDER BY attempt = ? DESC"
		args = append(args, req.Left, req.Right, req.Left)
	} else {
		query += " ORDER BY id LIMIT ? OFFSET ?"
		args = append(args, req.Limit+1, req.Offset)
	}
	out := &contract.SimHistory{Problem: problem, Offset: req.Offset, Attempts: []contract.SimAttempt{}}
	for row := range eachRow(ctx, tx, query, args...) {
		var a contract.SimAttempt
		if err := row.Scan(&a.Attempt, &a.Cause, &a.Change, &a.Prediction, &a.Context, &a.ProposedAt, &a.Outcome,
			&a.Evidence, &a.EvidenceSHA256, &a.EvidenceWorktree, &a.ObservedAt); err != nil {
			return nil, 0, err
		}
		if len(out.Attempts) == req.Limit {
			out.NextOffset = req.Offset + req.Limit
			continue // read to the end, so a late error still surfaces
		}
		out.Attempts = append(out.Attempts, a)
	}
	if req.Action == "compare" {
		if len(out.Attempts) != 2 {
			return nil, 0, contract.Errf(contract.CodeNotFound, "one or both attempts are missing")
		}
		comparison, err := c.compareAttempts(ctx, tx, s, problem, out.Attempts[0], out.Attempts[1])
		return comparison, budget, err
	}
	for i := range out.Attempts {
		if err := projectAttempt(ctx, tx, s, &out.Attempts[i]); err != nil {
			return nil, 0, err
		}
	}
	return out, budget, nil
}
