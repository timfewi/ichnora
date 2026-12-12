package core

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

var requestID = regexp.MustCompile(`^[a-zA-Z0-9._:-]{1,128}$`)

const (
	receiptTTL  = 24 * time.Hour
	maxReceipts = 4096
	maxSubjects = 2048
)

type subject struct{ kind, id string }

// An acknowledgement contains no titles, reasons, source text or snapshots.
// Immutable task fields are reloaded under the current authority on replay.
type acknowledgement struct {
	ID         string   `json:"id,omitempty"`
	IDs        []string `json:"ids,omitempty"`
	Revision   int64    `json:"revision,omitempty"`
	Revisions  []int64  `json:"revisions,omitempty"`
	Checkpoint string   `json:"checkpoint,omitempty"`
	State      string   `json:"state,omitempty"`
	Updated    string   `json:"updated,omitempty"`

	journal  *journal
	at       string
	subjects map[subject]bool
}

func (a *acknowledgement) include(kind string, ids ...string) {
	for _, id := range ids {
		if id != "" {
			a.subjects[subject{kind, id}] = true
		}
	}
}

type writePlan struct {
	op, key string
	request any
	prepare func() error
	apply   func(*sql.Tx, *acknowledgement) error
	replay  func(querier, acknowledgement) error
}

// coordinatedWrite rechecks the caller on the same connection that grants
// the receipt or makes the change. Preparation may read a file, so an
// already accepted request gets a fast replay before touching that file.
func (c *Core) coordinatedWrite(ctx context.Context, caller Caller, s Scope, p writePlan) error {
	var key, digest string
	if p.key != "" {
		if !requestID.MatchString(p.key) {
			return contract.Errf(contract.CodeInvalid, "invalid request_id")
		}
		key = digestBytes([]byte(p.key))
		digest = digestBytes([]byte("ichnora.write/1\x00" + p.op + "\x00" + mustJSON(p.request)))
	}
	check := func(q querier, at string) (bool, error) {
		current, err := c.scopeAt(ctx, q, caller)
		if err != nil {
			return false, err
		}
		if current.ProjectID != s.ProjectID || current.Worktree != s.Worktree || current.Root != s.Root {
			return false, errNoScope
		}
		if key == "" {
			return false, nil
		}
		var id int64
		var intent, body string
		err = q.QueryRowContext(ctx, `SELECT id,intent_hash,ack FROM write_receipts
   WHERE project_id=? AND worktree_id=? AND operation=? AND request_hash=? AND expires_at>?`, s.ProjectID, s.Worktree, p.op, key, at).Scan(&id, &intent, &body)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		ack, err := contract.DecodeStoredObject[acknowledgement](body)
		if err != nil {
			return false, err
		}
		if err := visibleReceipt(ctx, q, s, id, p.op, ack); err != nil {
			return false, err
		}
		if intent != digest {
			return false, contract.Errf(contract.CodeConflict, "request_id already used for a different write")
		}
		return true, p.replay(q, ack)
	}
	lookup := func() (bool, error) {
		tx, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
		if err != nil {
			return false, err
		}
		defer tx.Rollback()
		return check(tx, c.now())
	}
	if p.prepare != nil {
		if key != "" {
			if done, err := lookup(); done || err != nil {
				return err
			}
		}
		if err := p.prepare(); err != nil {
			if key != "" {
				// A concurrent retry may have committed between lookup and prepare.
				if done, replayErr := lookup(); done || replayErr != nil {
					return replayErr
				}
			}
			return err
		}
	}
	return c.write(ctx, func(tx *sql.Tx) error {
		now := c.Now().UTC()
		ack := acknowledgement{at: now.Format(contract.TimeFormat), subjects: map[subject]bool{}}
		if done, err := check(tx, ack.at); done || err != nil {
			return err
		}
		if err := c.checkCapacity(); err != nil {
			return err
		}
		if key != "" {
			if _, err := tx.ExecContext(ctx, "DELETE FROM write_receipts WHERE expires_at<=?", ack.at); err != nil {
				return err
			}
			var n int
			if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM write_receipts").Scan(&n); err != nil {
				return err
			}
			if n >= maxReceipts {
				return contract.Errf(contract.CodeStorageFull, "retry window full; no write accepted")
			}
		}
		ack.journal = newJournal(ctx, tx, ack.at)
		if err := p.apply(tx, &ack); err != nil {
			return err
		}
		if key != "" {
			body := mustJSON(ack)
			if len(body) > 131072 || len(ack.subjects) > maxSubjects {
				return contract.Errf(contract.CodeInvalid, "write exceeds receipt capacity; use a smaller batch")
			}
			res, err := tx.ExecContext(ctx, `INSERT INTO write_receipts (project_id, worktree_id, operation, request_hash, intent_hash, expires_at, ack)
    VALUES (?,?,?,?,?,?,?)`, s.ProjectID, s.Worktree, p.op, key, digest, now.Add(receiptTTL).Format(contract.TimeFormat), body)
			if err != nil {
				return err
			}
			id, err := res.LastInsertId()
			if err != nil {
				return err
			}
			for ref := range ack.subjects {
				if _, err := tx.ExecContext(ctx, `INSERT INTO receipt_subjects(receipt_id,kind,subject_id) VALUES(?,?,?)`, id, ref.kind, ref.id); err != nil {
					return err
				}
			}
		}
		if ack.journal.sequences[s.ProjectID] == nil {
			return store.BumpProject(ctx, tx, s.ProjectID)
		}
		return nil
	})
}

// A key is never authority, including for a previously accepted edit which
// used a since-revoked decision. Test visibility before disclosing a conflict.
func visibleReceipt(ctx context.Context, q querier, s Scope, id int64, op string, a acknowledgement) error {
	// Never trust the serialized result to name its own authorized subjects.
	// Check both the write inputs (including inherited decisions) and each
	// identifier that would leave the service in the replay.
	rows, err := q.QueryContext(ctx, `SELECT kind,subject_id,CASE kind
  WHEN 'claim' THEN EXISTS (SELECT 1 FROM claims c WHERE c.id=subject_id AND `+visibleClaimSQL+`)
  WHEN 'task' THEN EXISTS (SELECT 1 FROM tasks WHERE id=subject_id AND project_id=?)
  WHEN 'checkpoint' THEN EXISTS (SELECT 1 FROM checkpoints k JOIN tasks t ON k.task_id=t.id WHERE k.id=subject_id AND t.project_id=?)
  WHEN 'turn' THEN EXISTS (SELECT 1 FROM turns WHERE id=subject_id AND project_id=?)
  WHEN 'event' THEN EXISTS (SELECT 1 FROM events WHERE id=subject_id AND project_id=?)
  END FROM receipt_subjects WHERE receipt_id=?`, s.ProjectID, s.ProjectID, s.ProjectID, s.ProjectID, s.ProjectID, s.ProjectID, id)
	if err != nil {
		return err
	}
	defer rows.Close()
	allowed := map[subject]bool{}
	for rows.Next() {
		var ref subject
		var visible bool
		if err := rows.Scan(&ref.kind, &ref.id, &visible); err != nil {
			return err
		}
		if !visible {
			return errRef
		}
		allowed[ref] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, claim := range a.IDs {
		if !allowed[subject{"claim", claim}] {
			return contract.InvalidStoredData()
		}
	}
	switch op {
	case "capture":
		if len(a.IDs) == 0 || len(a.Revisions) != len(a.IDs) {
			return contract.InvalidStoredData()
		}
		for _, revision := range a.Revisions {
			if revision < 1 {
				return contract.InvalidStoredData()
			}
		}
	case "update":
		prefix, _, _ := strings.Cut(a.ID, "_")
		kind := map[string]string{"evt": "event", "trn": "turn", "clm": "claim"}[prefix]
		if !allowed[subject{kind, a.ID}] || (kind == "claim" && a.Revision < 1) || (kind != "claim" && a.Revision != 0) {
			return contract.InvalidStoredData()
		}
	case "task":
		if !allowed[subject{"task", a.ID}] || a.Checkpoint != "" && !allowed[subject{"checkpoint", a.Checkpoint}] {
			return contract.InvalidStoredData()
		}
	default:
		return contract.InvalidStoredData()
	}
	return nil
}

func claimRevision(ctx context.Context, q querier, s Scope, id string, want *int64) (int64, error) {
	var current int64
	err := q.QueryRowContext(ctx, `SELECT revision FROM claims WHERE id=? AND project_id=?`, id, s.ProjectID).Scan(&current)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, errRef
	}
	if err != nil {
		return 0, err
	}
	if want != nil && *want != current {
		return 0, &contract.Error{Code: contract.CodeConflict, Message: "claim revision changed; review before resubmitting", CurrentRevision: current}
	}
	return current, nil
}
