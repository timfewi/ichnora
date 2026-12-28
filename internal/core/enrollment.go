package core

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
	"github.com/timfewi/ichnora/internal/store"
)

func (c *Core) activeRoot(ctx context.Context, q querier, root string) (Scope, bool, error) {
	s := Scope{Root: root}
	var active bool
	var primary, identity string
	err := q.QueryRowContext(ctx, `SELECT r.worktree_id, p.id, p.name,
		p.enrolled = 1 AND s.missing_since IS NULL AND NOT EXISTS (SELECT 1 FROM quarantines WHERE project_id = p.id),
		coalesce((SELECT path FROM roots WHERE project_id = p.id AND kind = 'primary'), ''), coalesce(s.identity, '')
		FROM roots r JOIN projects p ON p.id = r.project_id LEFT JOIN root_state s USING (worktree_id) WHERE r.path = ?`, root).
		Scan(&s.Worktree, &s.ProjectID, &s.Project, &active, &primary, &identity)
	// A path is only a mapping. A quarantined root stays suspended when the
	// path reappears, and a replacement never inherits the previous checkout.
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (!active || c.pol.AllowedCheckout(primary) != nil || !c.sameRoot(root, identity))) {
		return Scope{}, false, nil
	}
	return s, err == nil, err
}

func rootMapped(ctx context.Context, q querier, root string) (bool, error) {
	var mapped bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM roots WHERE path = ?)`, root).Scan(&mapped)
	return mapped, err
}

// rootUnobserved reports a usable mapping that has no recorded identity.
func rootUnobserved(ctx context.Context, q querier, root string) (bool, error) {
	var unobserved bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM roots LEFT JOIN root_state s USING (worktree_id)
		WHERE path = ? AND coalesce(s.identity, '') = '' AND s.missing_since IS NULL)`, root).Scan(&unobserved)
	return unobserved, err
}

type registeredIdentity struct{ project, worktree, path string }

// registeredElsewhere finds a mapping whose recorded directory now has this
// identity. Without a creation time the evidence is too weak to compare.
func (c *Core) registeredElsewhere(ctx context.Context, q querier, identity, path, worktree string) (*registeredIdentity, error) {
	if !policy.StrongIdentity(identity) {
		return nil, nil
	}
	root := identity[:strings.LastIndex(identity, ":")+1]
	rows, err := q.QueryContext(ctx, `SELECT r.project_id, r.worktree_id, r.path, s.identity FROM root_state s JOIN roots r USING (worktree_id)
		WHERE substr(s.identity, 1, length(?)) = ? AND r.path != ? AND r.worktree_id != ? ORDER BY r.path`, root, root, path, worktree)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var found registeredIdentity
		var recorded string
		if err := rows.Scan(&found.project, &found.worktree, &found.path, &recorded); err != nil {
			return nil, err
		}
		if policy.SameIdentity(recorded, identity) {
			return &found, nil
		}
	}
	return nil, rows.Err()
}

// movedCheckout stops first use from registering a moved checkout again.
// A second identity would hide the history that the owner can still relocate.
func (c *Core) movedCheckout(ctx context.Context, q querier, path string) (bool, error) {
	identity, err := c.pol.RootIdentity(path)
	if err != nil {
		return false, nil
	}
	found, err := c.registeredElsewhere(ctx, q, identity, path, "")
	if err != nil || found == nil {
		return false, err
	}
	// Two live paths to one directory, such as a bind mount, are not a move.
	return !c.sameRoot(found.path, identity), nil
}

// scopeGap explains a refused checkout without naming another project.
func (c *Core) scopeGap(ctx context.Context, q querier, cwd string) (string, error) {
	const gap = "working directory is not inside an enrolled project"
	root := c.pol.Checkout(cwd)
	if root == "" {
		return gap, nil
	}
	var suspended bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM roots r JOIN projects p ON p.id = r.project_id
		WHERE r.path = ? AND p.enrolled = 1)`, root).Scan(&suspended); err != nil {
		return "", err
	}
	if !suspended {
		moved, err := c.movedCheckout(ctx, q, root)
		if err != nil || !moved {
			return gap, err
		}
	}
	return gap + ": this checkout was moved, replaced or quarantined; the owner can review it with ichnora projects and ichnora relocate", nil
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
	if mapped, err := rootMapped(ctx, c.store.Read(), root); err != nil {
		return err
	} else if mapped {
		if unobserved, err := rootUnobserved(ctx, c.store.Read(), root); err != nil || !unobserved {
			return err
		}
		// The baseline is an additional safeguard. A full disk or a busy
		// writer must not make an otherwise permitted read fail.
		if err := c.write(ctx, func(tx *sql.Tx) error { return c.observeRoot(ctx, tx, root) }); err != nil {
			c.log.Warn("checkout identity not recorded", "error_type", errorType(err))
		}
		return nil
	}
	primary := c.pol.PrimaryCheckout(root)
	if primary == "" {
		return nil
	}
	// Repeated reads from a checkout awaiting relocation must not queue for
	// the writer. The transaction repeats this check before registering.
	if moved, err := c.movedCheckout(ctx, c.store.Read(), root); moved || err != nil {
		return err
	}
	return c.write(ctx, func(tx *sql.Tx) error {
		if mapped, err := rootMapped(ctx, tx, root); mapped || err != nil {
			return err
		}
		if moved, err := c.movedCheckout(ctx, tx, root); moved || err != nil {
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
	if moved, err := c.movedCheckout(ctx, tx, primary); moved || err != nil {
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
	if _, err := tx.ExecContext(ctx, `INSERT INTO roots (path, project_id, worktree_id, kind, added_at) VALUES (?, ?, ?, ?, ?)`,
		root, id, newID("wt_"), kind, c.now()); err != nil {
		return err
	}
	return c.observeRoot(ctx, tx, root)
}
