package core

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

func (c *Core) activeRoot(ctx context.Context, q querier, root string) (Scope, bool, error) {
	s := Scope{Root: root}
	var enrolled bool
	var primary string
	err := q.QueryRowContext(ctx, `SELECT r.worktree_id, p.id, p.name, p.enrolled,
		coalesce((SELECT path FROM roots WHERE project_id = p.id AND kind = 'primary'), '')
		FROM roots r JOIN projects p ON p.id = r.project_id WHERE r.path = ?`, root).
		Scan(&s.Worktree, &s.ProjectID, &s.Project, &enrolled, &primary)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!enrolled || c.pol.AllowedCheckout(primary) != nil)) {
		return Scope{}, false, nil
	}
	return s, err == nil, err
}

func rootMapped(ctx context.Context, q querier, root string) (bool, error) {
	var mapped bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM roots WHERE path = ?)`, root).Scan(&mapped)
	return mapped, err
}

// ensureCheckout registers missing mappings only. Existing mappings, even
// withdrawn ones, are authoritative. Reads still resolve scope in the snapshot.
func (c *Core) ensureCheckout(ctx context.Context, caller Caller) error {
	if c.cfg.ReadOnlyWorktree != "" || caller.BoundRoot != "" {
		return nil
	}
	root := c.pol.Checkout(caller.Cwd)
	if root == "" {
		return nil
	}
	if mapped, err := rootMapped(ctx, c.store.Read(), root); mapped || err != nil {
		return err
	}
	primary := c.pol.PrimaryCheckout(root)
	if primary == "" {
		return nil
	}
	return c.write(ctx, func(tx *sql.Tx) error {
		if mapped, err := rootMapped(ctx, tx, root); mapped || err != nil {
			return err
		}
		id, err := c.ensurePrimary(ctx, tx, primary)
		if err != nil || id == "" {
			return err
		}
		if root != primary {
			if err := c.checkCapacity(); err != nil {
				return err
			}
			if err := c.addRoot(ctx, tx, root, id, "worktree"); err != nil {
				return err
			}
		}
		return store.BumpGeneration(ctx, tx)
	})
}

func (c *Core) ensurePrimary(ctx context.Context, tx *sql.Tx, primary string) (string, error) {
	s, active, err := c.activeRoot(ctx, tx, primary)
	if err != nil || active {
		return s.ProjectID, err
	}
	if mapped, err := rootMapped(ctx, tx, primary); mapped || err != nil {
		return "", err
	}
	if err := c.checkCapacity(); err != nil {
		return "", err
	}
	id := newID("prj_")
	name, _ := contract.Truncate(filepath.Base(primary), 64)
	var taken bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE name = ? OR id = ?)`, name, name).Scan(&taken); err != nil {
		return "", err
	}
	if taken {
		name = id
	}
	if err := c.addProject(ctx, tx, id, name, primary); err != nil {
		return "", err
	}
	return id, nil
}

func (c *Core) addProject(ctx context.Context, tx *sql.Tx, id, name, root string) error {
	var collision bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id=? OR name=?)`, name, id).Scan(&collision); err != nil {
		return err
	}
	if collision {
		return contract.Errf(contract.CodeInvalid, "project name and ID must not overlap another project's identifiers")
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO projects (id, name, enrolled, created_at) VALUES (?, ?, 1, ?)`,
		id, name, c.now()); err != nil {
		return err
	}
	return c.addRoot(ctx, tx, root, id, "primary")
}

func (c *Core) addRoot(ctx context.Context, tx *sql.Tx, root, id, kind string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO roots (path, project_id, worktree_id, kind, added_at) VALUES (?, ?, ?, ?, ?)`,
		root, id, newID("wt_"), kind, c.now())
	return err
}
