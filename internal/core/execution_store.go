package core

import (
	"context"
	"database/sql"
	"errors"
	"sync"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
	"github.com/timfewi/ichnora/internal/store"
)

// Only overlapping requests share a room. A wait keeps its subscription,
// never a lock, a database connection or a copy of the authoritative state.
type executionRooms struct {
	mu         sync.Mutex
	byWorktree map[string]*executionRoom
}

type executionRoom struct {
	users    int
	gate     chan struct{}
	changed  chan struct{}
	observed map[watchKey]time.Time
}

func (rooms *executionRooms) join(worktree string) (*executionRoom, func()) {
	rooms.mu.Lock()
	defer rooms.mu.Unlock()
	if rooms.byWorktree == nil {
		rooms.byWorktree = make(map[string]*executionRoom)
	}
	room := rooms.byWorktree[worktree]
	if room == nil {
		room = &executionRoom{gate: make(chan struct{}, 1), changed: make(chan struct{}), observed: make(map[watchKey]time.Time)}
		rooms.byWorktree[worktree] = room
	}
	room.users++
	return room, func() {
		rooms.mu.Lock()
		defer rooms.mu.Unlock()
		room.users--
		if room.users == 0 {
			delete(rooms.byWorktree, worktree)
		}
	}
}

// Call under the worktree gate only after a successful authority check and
// commit. A lease-only renewal is invisible to readers.
func (room *executionRoom) publish(b *board, changed bool) {
	if len(room.observed)+len(b.readings) > 4*contract.MaxWatches {
		clear(room.observed)
	}
	for key := range b.readings {
		room.observed[key] = b.scanStart
	}
	if changed {
		close(room.changed)
		room.changed = make(chan struct{})
	}
}

func (c *Core) loadBoard(ctx context.Context, s Scope) (*board, error) {
	db := c.store.Read()
	var b board
	var raw string
	err := db.QueryRowContext(ctx, `SELECT p.history_epoch,coalesce(e.body,'')
 FROM projects p JOIN roots r ON p.id=r.project_id
 LEFT JOIN execution_state e ON e.worktree_id=r.worktree_id
 WHERE p.id=? AND p.enrolled=1 AND r.worktree_id=?`, s.ProjectID, s.Worktree).Scan(&b.history, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNoScope
	}
	if err != nil {
		return nil, err
	}
	if raw != "" {
		b.ExecutionState, err = contract.StoredExecutions(raw)
		if err != nil {
			return nil, err
		}
	}
	b.epoch, err = store.RestoreEpoch(ctx, db)
	return &b, err
}

// Project erasure can run during a scan. Never write back a pre-erasure
// snapshot or issue a valid cursor for a different scope.
func (c *Core) recheckBoard(ctx context.Context, q querier, caller Caller, s Scope, b *board) error {
	current, err := c.scopeAt(ctx, q, caller)
	if err != nil {
		return err
	}
	if current != s {
		return errNoScope
	}
	var history string
	if err := q.QueryRowContext(ctx, "SELECT history_epoch FROM projects WHERE id=?", s.ProjectID).Scan(&history); err != nil {
		return err
	}
	if history != b.history {
		return contract.Errf(contract.CodeConflict, "project history changed during observation")
	}
	return nil
}

func (c *Core) saveBoard(ctx context.Context, caller Caller, s Scope, b *board) error {
	body := mustJSON(b.ExecutionState)
	return c.write(ctx, func(tx *sql.Tx) error {
		if err := c.recheckBoard(ctx, tx, caller, s, b); err != nil {
			return err
		}
		if r := b.accepted; r != nil && (r.Action == "start" || r.Action == "watch") {
			if err := c.checkCapacity(); err != nil {
				return err
			}
			if r.Action == "start" && r.TaskID != "" {
				var ok bool
				err := tx.QueryRowContext(ctx, `SELECT EXISTS(
 SELECT 1 FROM tasks WHERE id=? AND project_id=? AND worktree_id=?)`,
					r.TaskID, s.ProjectID, s.Worktree).Scan(&ok)
				if err != nil {
					return err
				}
				if !ok {
					return errTaskWorktree
				}
				if r.Record {
					if err := recordRun(ctx, tx, *r, b.Runs[len(b.Runs)-1].Job); err != nil {
						return err
					}
				}
			}
		}
		if err := closeMarkers(ctx, tx, b.ended); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, "INSERT INTO execution_state VALUES(?,?) ON CONFLICT(worktree_id) DO UPDATE SET body=excluded.body", s.Worktree, body)
		return err
	})
}

// Serialize scans in one worktree, outside the writer. Subscribe to the next
// change before releasing the gate so a completion cannot race a wait.
func (c *Core) withBoard(ctx context.Context, caller Caller, s Scope, room *executionRoom, visit func(*board) error) (<-chan struct{}, error) {
	select {
	case room.gate <- struct{}{}:
		defer func() { <-room.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	b, err := c.loadBoard(ctx, s)
	if err != nil {
		return nil, err
	}
	prev := b.Seq
	b.observations = observations{
		ctx: ctx, policy: c.pol, root: s.Root, scanStart: time.Now(),
		readings: make(map[watchKey]policy.Reading), observed: room.observed,
	}
	b.wrappers = &c.wrappers
	b.recover(c.Now())
	rejected := visit(b)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// A refused request can still have witnessed a changed input or a
	// lost wrapper. Persist that maintenance before returning the refusal.
	if b.Seq != prev || b.accepted != nil && b.accepted.Action == "heartbeat" {
		err = c.saveBoard(ctx, caller, s, b)
	} else {
		err = c.recheckBoard(ctx, c.store.Read(), caller, s, b)
	}
	if err != nil {
		return nil, err
	}
	for _, j := range b.ended {
		c.wrappers.detach(j.ID)
	}
	if r := b.accepted; r != nil && (r.Action == "start" || r.Action == "heartbeat") {
		c.wrappers.attach(r.ID, caller.OpenWrapper)
	}
	room.publish(b, b.Seq != prev)
	return room.changed, rejected
}
