package core

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

// Space is a named group of projects. A claim shared with it is visible to
// every member. Membership is a rule, so new checkouts join without a grant.
type Space struct {
	Name string `json:"name"`
	// Path limits the space to projects at or below a directory.
	Path     string   `json:"path,omitempty"`
	Projects []string `json:"projects"`
	Claims   int      `json:"claims"`
}

// SpacesResult lists spaces with their current members.
type SpacesResult struct {
	Spaces []Space `json:"spaces"`
}

func listSpaces(ctx context.Context, q querier) (SpacesResult, error) {
	out := SpacesResult{Spaces: []Space{}}
	rows, err := q.QueryContext(ctx, `SELECT sp.name, sp.path,
		(SELECT count(DISTINCT claim_id) FROM shares WHERE to_space = sp.id AND revoked_at IS NULL),
		(SELECT json_group_array(name) FROM (SELECT p.name FROM space_members m JOIN projects p ON p.id = m.project_id
			WHERE m.space_id = sp.id AND p.enrolled = 1 ORDER BY p.name))
		FROM spaces sp ORDER BY sp.name`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var sp Space
		var members string
		if err := rows.Scan(&sp.Name, &sp.Path, &sp.Claims, &members); err != nil {
			return out, err
		}
		if sp.Projects, err = contract.StoredList(members); err != nil {
			return out, err
		}
		out.Spaces = append(out.Spaces, sp)
	}
	return out, rows.Err()
}

// Spaces lists every space.
func (c *Core) Spaces(ctx context.Context, caller Caller) (SpacesResult, error) {
	if err := c.admin(caller); err != nil {
		return SpacesResult{}, err
	}
	return listSpaces(ctx, c.store.Read())
}

// AddSpace creates a space for all projects or for those below a directory.
func (c *Core) AddSpace(ctx context.Context, caller Caller, req contract.AdminRequest) (out SpacesResult, err error) {
	if err := c.admin(caller); err != nil {
		return out, err
	}
	if !contract.JobName.MatchString(req.Name) {
		return out, contract.Errf(contract.CodeInvalid, "a space name needs 1 to 80 letters, digits, dots, dashes or underscores")
	}
	path := req.Path
	if path != "" {
		if !filepath.IsAbs(path) {
			return out, contract.Errf(contract.CodeInvalid, "path must be absolute")
		}
		// Checkout mappings are stored as resolved paths.
		if path, err = filepath.EvalSymlinks(path); err != nil {
			return out, contract.Errf(contract.CodeInvalid, "path does not exist")
		}
		if info, err := os.Stat(path); err != nil || !info.IsDir() {
			return out, contract.Errf(contract.CodeInvalid, "path is not a directory")
		}
		if path == "/" {
			path = "" // every project
		}
	}
	err = c.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO spaces (id, name, path, created_at) VALUES (?, ?, ?, ?) ON CONFLICT (name) DO NOTHING`,
			newID("spc_"), req.Name, path, c.now()); err != nil {
			return err
		}
		var stored string
		if err := tx.QueryRowContext(ctx, `SELECT path FROM spaces WHERE name = ?`, req.Name).Scan(&stored); err != nil {
			return err
		}
		if stored != path {
			return contract.Errf(contract.CodeConflict, "the space already exists with a different path")
		}
		out, err = listSpaces(ctx, tx)
		return err
	})
	return out, err
}

// RemoveSpace deletes a space and every grant to it.
func (c *Core) RemoveSpace(ctx context.Context, caller Caller, req contract.AdminRequest) (out SpacesResult, err error) {
	if err := c.admin(caller); err != nil {
		return out, err
	}
	err = c.write(ctx, func(tx *sql.Tx) error {
		if err := newJournal(ctx, tx, c.now()).visibilityChange(func() error {
			res, err := tx.ExecContext(ctx, `DELETE FROM spaces WHERE name = ?`, req.Name)
			if err != nil {
				return err
			}
			if n, err := res.RowsAffected(); err != nil || n == 0 {
				return errors.Join(err, contract.Errf(contract.CodeNotFound, "unknown space"))
			}
			return nil
		}); err != nil {
			return err
		}
		if out, err = listSpaces(ctx, tx); err != nil {
			return err
		}
		return store.BumpGeneration(ctx, tx)
	})
	return out, err
}

// Share grants one claim to a project or a space.
type Share struct {
	ID               string `json:"id"`
	ClaimID          string `json:"claim_id"`
	ToProject        string `json:"to_project,omitempty"`
	ToSpace          string `json:"to_space,omitempty"`
	Revoked          bool   `json:"revoked"`
	RemainingGrantID string `json:"remaining_grant_id,omitempty"`
}

const shareColumns = `sh.id, sh.claim_id, coalesce(sh.to_project, ''), coalesce(sp.name, '')
	FROM shares sh LEFT JOIN spaces sp ON sp.id = sh.to_space`

// Active grants issued before 0.16.0 can overlap. Return one concrete
// remaining ID so an owner can revoke each legacy grant explicitly.
func activeGrant(ctx context.Context, tx *sql.Tx, sh Share) (string, error) {
	err := tx.QueryRowContext(ctx, `SELECT `+shareColumns+` WHERE sh.claim_id = ? AND coalesce(sh.to_project, '') = ?
		AND coalesce(sp.name, '') = ? AND sh.revoked_at IS NULL ORDER BY sh.created_at, sh.id LIMIT 1`,
		sh.ClaimID, sh.ToProject, sh.ToSpace).Scan(&sh.ID, &sh.ClaimID, &sh.ToProject, &sh.ToSpace)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return sh.ID, err
}

// ShareClaim explicitly shares one claim with another project or a space.
func (c *Core) ShareClaim(ctx context.Context, caller Caller, req contract.AdminRequest) (Share, error) {
	if err := c.admin(caller); err != nil {
		return Share{}, err
	}
	if (req.ToProject == "") == (req.ToSpace == "") {
		return Share{}, contract.Errf(contract.CodeInvalid, "name one recipient: a project or a space")
	}
	sh := Share{ClaimID: req.ClaimID, ToSpace: req.ToSpace}
	err := c.write(ctx, func(tx *sql.Tx) error {
		var space, owner string
		var err error
		if req.ToSpace != "" {
			err = tx.QueryRowContext(ctx, `SELECT id FROM spaces WHERE name = ?`, req.ToSpace).Scan(&space)
			if errors.Is(err, sql.ErrNoRows) {
				return contract.Errf(contract.CodeNotFound, "unknown space")
			}
		} else {
			sh.ToProject, err = c.projectByRef(ctx, tx, req.ToProject)
		}
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT project_id FROM claims WHERE id = ?`, req.ClaimID).Scan(&owner); errors.Is(err, sql.ErrNoRows) {
			return contract.Errf(contract.CodeNotFound, "unknown claim")
		} else if err != nil {
			return err
		}
		if owner == sh.ToProject {
			return contract.Errf(contract.CodeInvalid, "claim already belongs to that project")
		}
		if sh.ID, err = activeGrant(ctx, tx, sh); err != nil || sh.ID != "" {
			return err
		}
		sh.ID = newID("shr_")
		at := c.now()
		if err := newJournal(ctx, tx, at).visibilityChange(func() error {
			_, err := tx.ExecContext(ctx, `INSERT INTO shares (id, claim_id, to_project, to_space, origin, created_at)
				VALUES (?, ?, nullif(?, ''), nullif(?, ''), ?, ?)`,
				sh.ID, sh.ClaimID, sh.ToProject, space, mustJSON(map[string]string{"role": "admin"}), at)
			return err
		}); err != nil {
			return err
		}
		return store.BumpGeneration(ctx, tx)
	})
	return sh, err
}

// Revoke ends only the named grant. Replaying a revoke cannot affect a
// newer grant, even when it covers the same claim and recipient.
func (c *Core) Revoke(ctx context.Context, caller Caller, req contract.AdminRequest) (Share, error) {
	if err := c.admin(caller); err != nil {
		return Share{}, err
	}
	var sh Share
	err := c.write(ctx, func(tx *sql.Tx) error {
		at := c.now()
		var n int64
		if err := newJournal(ctx, tx, at).visibilityChange(func() error {
			res, err := tx.ExecContext(ctx, `UPDATE shares SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, at, req.ShareID)
			if err == nil {
				n, err = res.RowsAffected()
			}
			return err
		}); err != nil {
			return err
		}
		err := tx.QueryRowContext(ctx, `SELECT `+shareColumns+` WHERE sh.id = ?`, req.ShareID).
			Scan(&sh.ID, &sh.ClaimID, &sh.ToProject, &sh.ToSpace)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Errf(contract.CodeNotFound, "unknown share")
		} else if err != nil {
			return err
		}
		sh.Revoked = true
		if sh.RemainingGrantID, err = activeGrant(ctx, tx, sh); err != nil || n == 0 {
			return err
		}
		return store.BumpGeneration(ctx, tx)
	})
	return sh, err
}
