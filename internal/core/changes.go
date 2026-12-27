package core

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/timfewi/ichnora/internal/contract"
)

// Offsets are stable inside this immutable sequence interval. They are never
// reused outside the bound task, policy, projection and retention epoch.
type changeWindow struct {
	After   int64 `json:"a"`
	Through int64 `json:"t"`
	Offset  int   `json:"o"`
}

var errResync = contract.Errf(contract.CodeCursorExpired, "changes require a fresh task snapshot; check scope, resume, then restart without a token")

func (c *Core) changeToken(kind, binding string, w changeWindow) string {
	data := mustJSON(w)
	mac := c.sign("changes/1", kind, binding, data)[:32]
	return base64.RawURLEncoding.EncodeToString([]byte(mac + data))
}

func (c *Core) changeWindow(token, kind, binding string, now int64) (changeWindow, error) {
	var w changeWindow
	if len(token) > 512 {
		return w, errResync
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(raw) <= 32 || json.Unmarshal(raw[32:], &w) != nil {
		return w, errResync
	}
	if !hmac.Equal([]byte(token), []byte(c.changeToken(kind, binding, w))) || w.After < -1 || w.After > w.Through || w.Through > now || w.Offset < 0 {
		return w, errResync
	}
	return w, nil
}

// Changes returns recorded task edits and local claim changes only. A
// synchronization token is issued exclusively at the end of a full window.
func (c *Core) Changes(ctx context.Context, caller Caller, req contract.ChangesRequest) (*contract.ChangesResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	if req.Limit == 0 {
		req.Limit = 20
	}
	if req.TaskID == "" || len(req.TaskID) > 64 || req.Limit < 1 || req.Limit > 50 || req.Kind != "" && req.Kind != "task" && req.Kind != "claim" || req.Projection != "" && req.Projection != "compact" || req.Cursor != "" && req.SyncToken != "" {
		return nil, 0, contract.Errf(contract.CodeInvalid, "changes requires a task, a valid filter and at most one continuation or sync token")
	}
	db, err := c.beginScopedRead(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	defer db.Rollback()
	s, err := c.scopeAt(ctx, db, caller)
	if err != nil {
		return nil, 0, err
	}
	var current, epoch int64
	var baseline bool
	err = db.QueryRowContext(ctx, `SELECT p.change_seq,p.history_epoch,EXISTS(SELECT 1 FROM task_changes j WHERE j.task_id=t.id AND j.seq=0)
   FROM projects p JOIN tasks t ON t.project_id=p.id WHERE p.id=? AND t.id=?`, s.ProjectID, req.TaskID).Scan(&current, &epoch, &baseline)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, 0, contract.Errf(contract.CodeNotFound, "no such task in scope")
	}
	if err != nil {
		return nil, 0, err
	}
	policy, err := c.scopeVersion(ctx, db, s, false)
	if err != nil {
		return nil, 0, err
	}
	binding := c.sign(s.ProjectID, s.Worktree, req.TaskID, req.Kind, req.Projection, policy, strconv.FormatInt(epoch, 10))
	w := changeWindow{After: -1, Through: current}
	if req.Cursor != "" {
		w, err = c.changeWindow(req.Cursor, "page", binding, current)
	}
	if req.SyncToken != "" {
		prev, parseErr := c.changeWindow(req.SyncToken, "sync", binding, current)
		if parseErr != nil {
			return nil, 0, parseErr
		}
		w.After = prev.Through
	}
	if err != nil {
		return nil, 0, err
	}
	r := &contract.ChangesResult{TaskID: req.TaskID, Changes: []contract.Change{}, HistoryComplete: epoch == 0 && !baseline, Notice: "Recorded changes only. Resume to recheck files, expiry and environment."}
	r.Budget = contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}
	r.Start = w.Offset
	r.Cursor = func(n int) string {
		next := w
		next.Offset = n
		return c.changeToken("page", binding, next)
	}
	if err := readChanges(ctx, db, s, req, w, r); err != nil {
		return nil, 0, err
	}
	if r.Start > r.Total {
		return nil, 0, errResync
	}
	r.SetLength(len(r.Changes))
	if r.Complete {
		r.SyncToken = c.changeToken("sync", binding, changeWindow{Through: w.Through})
	}
	return r, budget, nil
}

func readChanges(ctx context.Context, q querier, s Scope, req contract.ChangesRequest, w changeWindow, r *contract.ChangesResult) error {
	// Pin explicit decision membership to the accepted checkpoint at the
	// captured upper bound. New checkpoints cannot remove a pending page.
	var body string
	err := q.QueryRowContext(ctx, `SELECT k.body FROM checkpoints k LEFT JOIN task_changes j
   ON j.task_id=k.task_id AND j.revision=k.revision
   WHERE k.task_id=? AND k.accepted=1 AND coalesce(j.seq,0)<=?
   ORDER BY k.revision DESC LIMIT 1`, req.TaskID, w.Through).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return contract.InvalidStoredData()
	}
	if err != nil {
		return err
	}
	checkpoint, err := contract.StoredCheckpoint(body)
	if err != nil {
		return err
	}
	for _, ref := range checkpoint.WorkingSet.References() {
		if ref.ClaimID != "" {
			checkpoint.Decisions = append(checkpoint.Decisions, ref.ClaimID)
		}
	}
	rows, err := q.QueryContext(ctx, `WITH history(kind,id,revision,seq,position,action,recorded_at,status,checkpoint,incomplete) AS (
   SELECT 'task',j.task_id,j.revision,j.seq,j.position,j.action,j.recorded_at,
    coalesce(x.to_state,''),coalesce(k.id,''),j.seq=0
   FROM task_changes j LEFT JOIN transitions x ON x.task_id=j.task_id AND x.revision=j.revision
   LEFT JOIN checkpoints k ON k.task_id=j.task_id AND k.revision=j.revision AND k.accepted=1
   WHERE j.project_id=? AND j.task_id=? AND j.seq>? AND j.seq<=?
   UNION ALL
   SELECT 'claim',j.claim_id,j.revision,j.seq,j.position,j.action,j.recorded_at,j.status,'',j.incomplete
   FROM claim_changes j JOIN claims c ON c.id=j.claim_id AND c.project_id=j.project_id
   WHERE j.project_id=? AND j.seq>? AND j.seq<=?
     AND (c.task_id=? OR c.id IN (SELECT value FROM json_each(?)))
  ) SELECT kind,id,revision,seq,position,action,recorded_at,status,checkpoint,count(*) OVER(),max(incomplete) OVER()
   FROM history WHERE (?='' OR kind=?) ORDER BY seq,position LIMIT ? OFFSET ?`,
		s.ProjectID, req.TaskID, w.After, w.Through, s.ProjectID, w.After, w.Through, req.TaskID, mustJSON(checkpoint.Decisions), req.Kind, req.Kind, req.Limit, w.Offset)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ch contract.Change
		var incomplete bool
		if err := rows.Scan(&ch.Kind, &ch.ID, &ch.Revision, &ch.Sequence, &ch.Position, &ch.Action, &ch.RecordedAt, &ch.Status, &ch.CheckpointID, &r.Total, &incomplete); err != nil {
			return err
		}
		if incomplete {
			r.HistoryComplete = false
		}
		if req.Projection == "compact" {
			ch.RecordedAt, ch.Status, ch.CheckpointID = "", "", ""
		}
		r.Changes = append(r.Changes, ch)
	}
	return rows.Err()
}
