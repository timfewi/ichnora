package core

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
	"github.com/timfewi/ichnora/internal/store"
)

// Conditions of a registered root. Only rootMissing is evidence that a
// checkout is gone. Every other failure is inconclusive.
const (
	rootPresent         = "present"
	rootMissing         = "missing"
	rootReplaced        = "replaced"
	rootAlias           = "alias"
	rootNotDirectory    = "not_directory"
	rootInaccessible    = "inaccessible"
	rootWorkspaceAbsent = "workspace_unavailable"
	rootUncertain       = "uncertain"
)

const (
	// ReviewAfter flags old entries for the owner. It never approves deletion.
	ReviewAfter      = 30 * 24 * time.Hour
	maxAffectedRoots = 100
)

// rootCondition requires a root to be absent beneath an available, canonical
// workspace before it reports it missing. It reads metadata, never content.
func (c *Core) rootCondition(path, identity string) string {
	for _, workspace := range c.pol.Workspaces {
		if path == workspace || !policy.Within(workspace, path) {
			continue
		}
		resolved, err := filepath.EvalSymlinks(workspace)
		info, statErr := os.Stat(workspace)
		if err != nil || statErr != nil || resolved != workspace || !info.IsDir() {
			return rootWorkspaceAbsent
		}
		for current := path; current != workspace; current = filepath.Dir(current) {
			info, err := os.Lstat(current)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return rootInaccessible
			}
			resolved, resolveErr := filepath.EvalSymlinks(current)
			canonical := resolveErr == nil && resolved == current
			if current != path {
				if info.IsDir() && canonical {
					return rootMissing
				}
				return rootUncertain
			}
			switch {
			case info.Mode()&os.ModeSymlink != 0 || resolveErr == nil && !canonical:
				return rootAlias
			case !info.IsDir():
				return rootNotDirectory
			case resolveErr != nil:
				return rootInaccessible
			case !c.sameRoot(path, identity):
				return rootReplaced
			}
			return rootPresent
		}
		return rootMissing
	}
	return rootWorkspaceAbsent
}

// sameRoot rejects a directory that replaced a previously observed root. An
// unobserved legacy root has no evidence to compare.
func (c *Core) sameRoot(path, identity string) bool {
	if identity == "" {
		return true
	}
	current, err := c.pol.RootIdentity(path)
	return err == nil && policy.SameIdentity(identity, current)
}

// observeRoot records the first identity seen at a mapped, unsuspended root.
// Later observations never overwrite it. Only a confirmed relocation can.
func (c *Core) observeRoot(ctx context.Context, tx *sql.Tx, path string) error {
	identity, err := c.pol.RootIdentity(path)
	if err != nil {
		return nil
	}
	return recordIdentity(ctx, tx, path, identity)
}

func recordIdentity(ctx context.Context, tx *sql.Tx, path, identity string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO root_state (worktree_id, identity)
		SELECT worktree_id, ? FROM roots WHERE path = ?
		ON CONFLICT (worktree_id) DO UPDATE SET identity = excluded.identity
		WHERE identity = '' AND missing_since IS NULL`, identity, path)
	return err
}

// ObserveRoots records a baseline for roots inherited from older releases,
// so that a later replacement is recognized even before the next first use.
// A root that is already missing is marked, because whatever appears at its
// path later has never been verified. This is independent of quarantine.
func (c *Core) ObserveRoots(ctx context.Context) error {
	if c.cfg.ReadOnlyWorktree != "" {
		return nil
	}
	rows, err := c.store.Read().QueryContext(ctx, `SELECT r.path FROM roots r LEFT JOIN root_state s USING (worktree_id)
		WHERE coalesce(s.identity, '') = '' AND s.missing_since IS NULL ORDER BY r.path`)
	if err != nil {
		return err
	}
	defer rows.Close()
	var paths, present, missing []string
	for rows.Next() {
		var path string
		if err := rows.Scan(&path); err != nil {
			return err
		}
		paths = append(paths, path)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	for _, path := range paths {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.pol.Checkout(path) == path {
			present = append(present, path)
		} else if !c.pol.Excluded(path) && c.rootCondition(path, "") == rootMissing {
			missing = append(missing, path)
		}
	}
	if len(present)+len(missing) == 0 {
		return nil
	}
	return c.write(ctx, func(tx *sql.Tx) error {
		for _, path := range present {
			if err := c.observeRoot(ctx, tx, path); err != nil {
				return err
			}
		}
		for _, path := range missing {
			if err := recordIdentity(ctx, tx, path, policy.AbsentIdentity); err != nil {
				return err
			}
		}
		return nil
	})
}

func cleanupPaused(ctx context.Context, q querier) (bool, error) {
	var value string
	if err := q.QueryRowContext(ctx, `SELECT value FROM meta WHERE key = 'cleanup_paused'`).Scan(&value); err != nil {
		return false, err
	}
	if value != "0" && value != "1" {
		return false, contract.InvalidStoredData()
	}
	return value == "1", nil
}

type absence struct {
	project string
	roots   []string
	// whole is set when every registered root of the project is missing.
	whole bool
}

// absences lists changes that the stored state does not record yet. A nil
// selection covers the complete inventory, independent of response limits.
func (c *Core) absences(ctx context.Context, q querier, selected map[string]bool) ([]absence, error) {
	rows, err := q.QueryContext(ctx, `SELECT r.project_id, r.worktree_id, r.path, coalesce(s.identity, ''), s.missing_since IS NOT NULL
		FROM roots r JOIN projects p ON p.id = r.project_id LEFT JOIN root_state s USING (worktree_id)
		WHERE p.enrolled = 1 AND NOT EXISTS (SELECT 1 FROM quarantines WHERE project_id = p.id)
		ORDER BY r.project_id, r.path`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	type mapping struct {
		project, worktree, path, identity string
		recorded                          bool
	}
	var roots []mapping
	for rows.Next() {
		var r mapping
		if err := rows.Scan(&r.project, &r.worktree, &r.path, &r.identity, &r.recorded); err != nil {
			return nil, err
		}
		if selected == nil || selected[r.project] {
			roots = append(roots, r)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// A slow filesystem must not hold the cursor's connection.
	var out []absence
	for len(roots) > 0 {
		n := slices.IndexFunc(roots, func(r mapping) bool { return r.project != roots[0].project })
		if n < 0 {
			n = len(roots)
		}
		group := roots[:n]
		roots = roots[n:]
		if slices.ContainsFunc(group, func(r mapping) bool { return c.pol.Excluded(r.path) }) {
			continue
		}
		a := absence{project: group[0].project, whole: true}
		for _, r := range group {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			if c.rootCondition(r.path, r.identity) != rootMissing {
				a.whole = false
			} else if !r.recorded {
				a.roots = append(a.roots, r.worktree)
			}
		}
		if a.whole || len(a.roots) > 0 {
			out = append(out, a)
		}
	}
	return out, nil
}

// QuarantineMissing records missing roots and suspends projects without any
// remaining root. It deletes nothing. The writer transaction repeats every
// precondition, so a scan awaiting commit cannot outlive an owner's pause.
func (c *Core) QuarantineMissing(ctx context.Context) (int, error) {
	if !c.cfg.PruneMissingProjects {
		return 0, nil
	}
	if paused, err := cleanupPaused(ctx, c.store.Read()); err != nil || paused {
		return 0, err
	}
	found, err := c.absences(ctx, c.store.Read(), nil)
	if err != nil || len(found) == 0 {
		return 0, err
	}
	selected := map[string]bool{}
	for _, a := range found {
		selected[a.project] = true
	}
	quarantined := 0
	err = c.write(ctx, func(tx *sql.Tx) error {
		quarantined = 0
		if paused, err := cleanupPaused(ctx, tx); err != nil || paused {
			return err
		}
		found, err := c.absences(ctx, tx, selected)
		if err != nil || len(found) == 0 {
			return err
		}
		at := c.now()
		for _, a := range found {
			for _, worktree := range a.roots {
				if _, err := tx.ExecContext(ctx, `INSERT INTO root_state (worktree_id, missing_since) VALUES (?, ?)
					ON CONFLICT (worktree_id) DO UPDATE SET missing_since = excluded.missing_since WHERE missing_since IS NULL`,
					worktree, at); err != nil {
					return err
				}
			}
			if a.whole {
				if _, err := tx.ExecContext(ctx, `INSERT INTO quarantines (project_id, since) VALUES (?, ?)`, a.project, at); err != nil {
					return err
				}
				quarantined++
			}
		}
		return store.BumpGeneration(ctx, tx)
	})
	if err != nil {
		return 0, err
	}
	return quarantined, nil
}

// MaintainRoots scans once per interval until ctx ends.
func (c *Core) MaintainRoots(ctx context.Context, every time.Duration, scan func(context.Context)) {
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			scan(ctx)
		}
	}
}

// CleanupResult describes the effective policy and what it affects.
type CleanupResult struct {
	// Configured is the host's ceiling. Paused is the owner's stored choice.
	Configured      bool   `json:"configured"`
	Paused          bool   `json:"paused"`
	Effective       string `json:"effective"`
	ReviewAfterDays int    `json:"review_after_days"`
	// Affected is reported by status only.
	Affected []Project `json:"affected,omitempty"`
	Omitted  int       `json:"omitted,omitempty"`
	Note     string    `json:"note"`
}

func (c *Core) cleanupPolicy(ctx context.Context, q querier) (CleanupResult, error) {
	out := CleanupResult{Configured: c.cfg.PruneMissingProjects, Effective: "off",
		ReviewAfterDays: int(ReviewAfter / (24 * time.Hour)),
		Note:            "Quarantine deletes nothing. A review date is a reminder, not an approval. Use relocate to recover and retention to erase."}
	var err error
	if out.Paused, err = cleanupPaused(ctx, q); err != nil {
		return out, err
	}
	if out.Configured {
		out.Effective = "quarantine"
		if out.Paused {
			out.Effective = "paused"
		}
	}
	return out, nil
}

// CleanupStatus reports the host ceiling, the owner's pause and their effect.
func (c *Core) CleanupStatus(ctx context.Context, caller Caller) (CleanupResult, error) {
	if err := c.admin(caller); err != nil {
		return CleanupResult{}, err
	}
	tx, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return CleanupResult{}, err
	}
	defer tx.Rollback()
	out, err := c.cleanupPolicy(ctx, tx)
	if err != nil {
		return out, err
	}
	// The complete inventory is available from projects.
	projects, err := c.listProjects(ctx, tx, `WHERE p.id IN (SELECT project_id FROM quarantines
		UNION SELECT r.project_id FROM roots r JOIN root_state s USING (worktree_id) WHERE s.missing_since IS NOT NULL)`)
	if err != nil {
		return out, err
	}
	roots := 0
	for i, p := range projects {
		roots += len(p.Roots)
		if i > 0 && roots > maxAffectedRoots {
			out.Omitted = len(projects) - i
			break
		}
		out.Affected = append(out.Affected, p)
	}
	return out, nil
}

// SetCleanupPaused commits the owner's choice through the same writer as
// maintenance. No scan can commit after a pause has been acknowledged. The
// inventory stays out of this transaction, so it can never undo the choice.
func (c *Core) SetCleanupPaused(ctx context.Context, caller Caller, paused bool) (CleanupResult, error) {
	if err := c.admin(caller); err != nil {
		return CleanupResult{}, err
	}
	value := "0"
	if paused {
		value = "1"
	}
	var out CleanupResult
	err := c.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE meta SET value = ? WHERE key = 'cleanup_paused'`, value)
		if err != nil {
			return err
		}
		if n, err := res.RowsAffected(); err != nil || n != 1 {
			return errors.Join(err, contract.InvalidStoredData())
		}
		out, err = c.cleanupPolicy(ctx, tx)
		return err
	})
	if err != nil {
		return CleanupResult{}, err
	}
	return out, nil
}
