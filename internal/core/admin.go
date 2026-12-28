package core

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
	"github.com/timfewi/ichnora/internal/store"
)

// Project is an enrolled or withdrawn project.
type Project struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Enrolled bool   `json:"enrolled"`
	Roots    []Root `json:"roots"`
	// Quarantine is temporary and independent of withdrawal.
	Quarantined      bool   `json:"quarantined,omitempty"`
	QuarantinedSince string `json:"quarantined_since,omitempty"`
	ReviewAt         string `json:"review_at,omitempty"`
	ReviewDue        bool   `json:"review_due,omitempty"`
}

// Root maps a path to a project worktree.
type Root struct {
	Path         string `json:"path"`
	Worktree     string `json:"worktree"`
	Kind         string `json:"kind"`
	MissingSince string `json:"missing_since,omitempty"`
	// Condition is sampled for this response. A present root omits it.
	Condition string `json:"condition,omitempty"`

	identity string
}

func (c *Core) admin(caller Caller) error {
	if !caller.Has(contract.RoleAdmin) {
		return errForbidden
	}
	return nil
}

func (c *Core) projectByRef(ctx context.Context, q querier, ref string) (string, error) {
	var id string
	var matches int
	if err := q.QueryRowContext(ctx, `SELECT count(*), coalesce(min(id), '') FROM projects WHERE id = ? OR name = ?`, ref, ref).Scan(&matches, &id); err != nil {
		return "", err
	}
	switch matches {
	case 0:
		return "", contract.Errf(contract.CodeNotFound, "unknown project")
	case 1:
		return id, nil
	default:
		return "", contract.Errf(contract.CodeInvalid, "ambiguous project name or ID")
	}
}

func (c *Core) loadProject(ctx context.Context, q querier, id string) (Project, error) {
	found, err := c.listProjects(ctx, q, `WHERE p.id = ?`, id)
	if err != nil {
		return Project{}, err
	}
	if len(found) != 1 {
		return Project{}, sql.ErrNoRows
	}
	return found[0], nil
}

// Read the result before committing the policy change. A later write or an
// exhausted read pool must not alter the acknowledgement of this transaction.
func (c *Core) editProject(ctx context.Context, edit func(*sql.Tx) (id string, changed bool, err error)) (Project, error) {
	var project Project
	err := c.write(ctx, func(tx *sql.Tx) error {
		id, changed, err := edit(tx)
		if err != nil {
			return err
		}
		if changed {
			if err := store.BumpGeneration(ctx, tx); err != nil {
				return err
			}
		}
		project, err = c.loadProject(ctx, tx, id)
		return err
	})
	if err != nil {
		return Project{}, err
	}
	return project, nil
}

func validName(name string) error {
	if name == "" || len(name) > 64 || strings.ContainsAny(name, "/\x00") {
		return contract.Errf(contract.CodeInvalid, "project name must be at most 64 bytes without slashes")
	}
	return nil
}

// Enroll adds a project root or a worktree mapping.
func (c *Core) Enroll(ctx context.Context, caller Caller, req contract.AdminRequest) (Project, error) {
	if err := c.admin(caller); err != nil {
		return Project{}, err
	}
	root, err := c.pol.EnrollRoot(req.Path)
	if err != nil {
		return Project{}, err
	}
	name := req.Name
	if name == "" {
		name = filepath.Base(root)
	}
	if err := validName(name); err != nil {
		return Project{}, err
	}
	return c.editProject(ctx, func(tx *sql.Tx) (string, bool, error) {
		if outer, _, err := c.enclosingRoot(ctx, tx, root); err != nil {
			return "", false, err
		} else if outer.Root != "" && outer.Root != root && !policy.IsRepository(root) {
			return "", false, contract.Errf(contract.CodeInvalid, "path is already covered by an enrolled project; only nested repositories enroll separately")
		}
		var id string
		err := tx.QueryRowContext(ctx, `SELECT project_id FROM roots WHERE path = ?`, root).Scan(&id)
		switch {
		case err == nil:
			// Re-enrollment keeps identity and history.
			if req.WorktreeOf != "" {
				return "", false, contract.Errf(contract.CodeInvalid, "path is already mapped")
			}
			var suspended bool
			var identity string
			if err := tx.QueryRowContext(ctx, `SELECT s.missing_since IS NOT NULL OR EXISTS (SELECT 1 FROM quarantines WHERE project_id = r.project_id),
				coalesce(s.identity, '') FROM roots r LEFT JOIN root_state s USING (worktree_id) WHERE r.path = ?`, root).Scan(&suspended, &identity); err != nil {
				return "", false, err
			}
			if suspended || !c.sameRoot(root, identity) {
				return "", false, contract.Errf(contract.CodeConflict, "the registered checkout is quarantined or was replaced; review it with relocate preview")
			}
			res, err := tx.ExecContext(ctx, `UPDATE projects SET enrolled=1,withdrawn_at=NULL WHERE id=? AND enrolled=0`, id)
			if err != nil {
				return "", false, err
			}
			n, err := res.RowsAffected()
			if err != nil || n == 0 {
				return id, false, err
			}
			return id, true, newJournal(ctx, tx, c.now()).enrollmentChanged(id, true)
		case !errors.Is(err, sql.ErrNoRows):
			return "", false, err
		}
		if req.WorktreeOf != "" {
			if id, err = c.projectByRef(ctx, tx, req.WorktreeOf); err != nil {
				return "", false, err
			}
			return id, true, c.addRoot(ctx, tx, root, id, "worktree")
		}
		id = newID("prj_")
		if err := c.addProject(ctx, tx, id, name, root); err != nil {
			if strings.Contains(err.Error(), "UNIQUE") {
				return "", false, contract.Errf(contract.CodeInvalid, "project name already exists; choose another with name")
			}
			return "", false, err
		}
		return id, true, nil
	})
}

// Withdraw disables access to a project; history is retained.
func (c *Core) Withdraw(ctx context.Context, caller Caller, req contract.AdminRequest) (Project, error) {
	if err := c.admin(caller); err != nil {
		return Project{}, err
	}
	return c.editProject(ctx, func(tx *sql.Tx) (string, bool, error) {
		id, err := c.projectByRef(ctx, tx, req.Project)
		if err != nil {
			return "", false, err
		}
		at := c.now()
		res, err := tx.ExecContext(ctx, `UPDATE projects SET enrolled=0,withdrawn_at=? WHERE id=? AND enrolled=1`, at, id)
		if err != nil {
			return "", false, err
		}
		n, err := res.RowsAffected()
		if err != nil || n == 0 {
			return id, false, err
		}
		return id, true, newJournal(ctx, tx, at).enrollmentChanged(id, false)
	})
}

// Projects lists all projects.
func (c *Core) Projects(ctx context.Context, caller Caller) ([]Project, error) {
	if err := c.admin(caller); err != nil {
		return nil, err
	}
	return c.listProjects(ctx, c.store.Read(), "")
}

func (c *Core) listProjects(ctx context.Context, q querier, where string, args ...any) ([]Project, error) {
	// Read all mappings in a single SQLite snapshot. An unmarked prefix
	// would make an existing project appear absent.
	rows, err := q.QueryContext(ctx, `SELECT p.id, p.name, p.enrolled, coalesce(x.since, ''),
		r.path, r.worktree_id, r.kind, coalesce(s.missing_since, ''), coalesce(s.identity, '')
		FROM projects p LEFT JOIN roots r ON r.project_id=p.id
		LEFT JOIN root_state s ON s.worktree_id=r.worktree_id LEFT JOIN quarantines x ON x.project_id=p.id `+where+`
		ORDER BY p.name, r.kind, r.path`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Project{}
	remaining := contract.MaxSocketResponse
	for rows.Next() {
		var p Project
		var path, worktree, kind sql.NullString
		var missing, identity string
		if err := rows.Scan(&p.ID, &p.Name, &p.Enrolled, &p.QuarantinedSince, &path, &worktree, &kind, &missing, &identity); err != nil {
			return nil, err
		}
		// Stop once the raw fields alone exceed the transport limit.
		// The encoder checks the exact envelope including escapes.
		if len(out) == 0 || out[len(out)-1].ID != p.ID {
			if p.QuarantinedSince != "" {
				since, err := time.Parse(contract.TimeFormat, p.QuarantinedSince)
				if err != nil {
					return nil, contract.InvalidStoredData()
				}
				review := since.Add(ReviewAfter)
				p.Quarantined, p.ReviewAt = true, review.UTC().Format(contract.TimeFormat)
				p.ReviewDue = p.Enrolled && !c.Now().Before(review)
			}
			remaining -= len(p.ID) + len(p.Name) + len(p.QuarantinedSince) + len(p.ReviewAt)
			p.Roots = []Root{}
			out = append(out, p)
		}
		if path.Valid {
			root := Root{Path: path.String, Worktree: worktree.String, Kind: kind.String, MissingSince: missing, identity: identity}
			remaining -= len(root.Path) + len(root.Worktree) + len(root.Kind) + len(root.MissingSince)
			last := &out[len(out)-1]
			last.Roots = append(last.Roots, root)
		}
		if remaining < 0 {
			return nil, contract.Errf(contract.CodeInsufficientBudget, "project inventory exceeds the socket response limit")
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return nil, err
	}
	// A slow filesystem must not hold the cursor's connection.
	for i := range out {
		for j := range out[i].Roots {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
			root := &out[i].Roots[j]
			if condition := c.rootCondition(root.Path, root.identity); condition != rootPresent {
				root.Condition = condition
			}
		}
	}
	return out, nil
}

// Candidate is a discovered repository and its enrollment state.
type Candidate struct {
	Path     string `json:"path"`
	Enrolled bool   `json:"enrolled"`
}

// DiscoverResult lists candidates without reading their contents.
type DiscoverResult struct {
	Candidates []Candidate `json:"candidates"`
	Truncated  bool        `json:"truncated"`
	Note       string      `json:"note"`
}

// Discover offers candidate repositories inside the workspace roots.
func (c *Core) Discover(ctx context.Context, caller Caller) (DiscoverResult, error) {
	if err := c.admin(caller); err != nil {
		return DiscoverResult{}, err
	}
	found, truncated := c.pol.Discover(4, 200)
	out := DiscoverResult{Candidates: []Candidate{}, Truncated: truncated,
		Note: "Candidates were located by .git presence only; nothing was read or enrolled."}
	for _, f := range found {
		s, ok, err := c.resolvePath(ctx, c.store.Read(), f.Path)
		if err != nil {
			return out, err
		}
		out.Candidates = append(out.Candidates, Candidate{Path: f.Path, Enrolled: ok && s.Root == f.Path})
	}
	return out, nil
}

// PolicyResult explains a source-policy decision.
type PolicyResult struct {
	Path     string `json:"path"`
	Allowed  bool   `json:"allowed"`
	Reason   string `json:"reason"`
	Project  string `json:"project,omitempty"`
	Relative string `json:"relative,omitempty"`
}

// Policy inspects the source policy for a project file.
func (c *Core) Policy(ctx context.Context, caller Caller, req contract.AdminRequest) (PolicyResult, error) {
	if err := c.admin(caller); err != nil {
		return PolicyResult{}, err
	}
	out := PolicyResult{Path: req.Path}
	abs, err := filepath.Abs(req.Path)
	if err != nil {
		return out, contract.Errf(contract.CodeInvalid, "invalid path")
	}
	s, _, err := c.enclosingRoot(ctx, c.store.Read(), filepath.Dir(abs))
	if err != nil {
		return out, err
	}
	if s.Root == "" {
		out.Reason = "not inside an enrolled project"
		return out, nil
	}
	rel, _ := filepath.Rel(s.Root, abs)
	out.Project, out.Relative = s.Project, rel
	if _, err := c.pol.Source(s.Root, rel); err != nil {
		out.Reason = policy.Reason(err)
		return out, nil
	}
	out.Allowed, out.Reason = true, "regular source file inside the project root"
	return out, nil
}

// Share is a cross-project sharing grant.
type Share struct {
	ID               string `json:"id"`
	ClaimID          string `json:"claim_id"`
	ToProject        string `json:"to_project"`
	Revoked          bool   `json:"revoked"`
	RemainingGrantID string `json:"remaining_grant_id,omitempty"`
}

// Active grants issued before 0.16.0 can overlap. Return one concrete
// remaining ID so an owner can revoke each legacy grant explicitly.
func activeGrant(ctx context.Context, tx *sql.Tx, claim, recipient string) (string, error) {
	var id string
	err := tx.QueryRowContext(ctx, `SELECT id FROM shares WHERE claim_id=? AND to_project=? AND revoked_at IS NULL
		ORDER BY created_at,id LIMIT 1`, claim, recipient).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	return id, err
}

// ShareClaim explicitly shares one claim into another project.
func (c *Core) ShareClaim(ctx context.Context, caller Caller, req contract.AdminRequest) (Share, error) {
	if err := c.admin(caller); err != nil {
		return Share{}, err
	}
	sh := Share{ClaimID: req.ClaimID}
	err := c.write(ctx, func(tx *sql.Tx) error {
		to, err := c.projectByRef(ctx, tx, req.ToProject)
		if err != nil {
			return err
		}
		sh.ToProject = to
		var owner string
		if err := tx.QueryRowContext(ctx, `SELECT project_id FROM claims WHERE id = ?`, req.ClaimID).Scan(&owner); errors.Is(err, sql.ErrNoRows) {
			return contract.Errf(contract.CodeNotFound, "unknown claim")
		} else if err != nil {
			return err
		}
		if owner == to {
			return contract.Errf(contract.CodeInvalid, "claim already belongs to that project")
		}
		if sh.ID, err = activeGrant(ctx, tx, sh.ClaimID, to); err != nil || sh.ID != "" {
			return err
		}
		sh.ID = newID("shr_")
		at := c.now()
		if _, err := tx.ExecContext(ctx, `INSERT INTO shares (id, claim_id, to_project, origin, created_at) VALUES (?, ?, ?, ?, ?)`,
			sh.ID, req.ClaimID, to, mustJSON(map[string]string{"role": "admin"}), at); err != nil {
			return err
		}
		if err := newJournal(ctx, tx, at).grantChanged(sh.ClaimID, sh.ToProject, !sh.Revoked); err != nil {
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
		res, err := tx.ExecContext(ctx, `UPDATE shares SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL`, at, req.ShareID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		if err != nil {
			return err
		}
		if err := tx.QueryRowContext(ctx, `SELECT id, claim_id, to_project FROM shares WHERE id = ?`, req.ShareID).
			Scan(&sh.ID, &sh.ClaimID, &sh.ToProject); errors.Is(err, sql.ErrNoRows) {
			return contract.Errf(contract.CodeNotFound, "unknown share")
		} else if err != nil {
			return err
		}
		sh.Revoked = true
		if sh.RemainingGrantID, err = activeGrant(ctx, tx, sh.ClaimID, sh.ToProject); err != nil || n == 0 {
			return err
		}
		if err := newJournal(ctx, tx, at).grantChanged(sh.ClaimID, sh.ToProject, !sh.Revoked); err != nil {
			return err
		}
		return store.BumpGeneration(ctx, tx)
	})
	return sh, err
}

// BackupResult reports a written snapshot.
type BackupResult struct {
	Manifest string `json:"manifest"`
	Path     string `json:"path"`
	Bytes    int64  `json:"bytes"`
	Policy   string `json:"policy"`
}

// Backup writes a consistent snapshot outside source trees and the Nix store.
func (c *Core) Backup(ctx context.Context, caller Caller, req contract.AdminRequest) (BackupResult, error) {
	if err := c.admin(caller); err != nil {
		return BackupResult{}, err
	}
	out := filepath.Clean(req.Out)
	if !filepath.IsAbs(out) || strings.HasPrefix(out, "/nix/store") {
		return BackupResult{}, contract.Errf(contract.CodeInvalid, "backup path must be absolute and outside the Nix store")
	}
	dir, err := filepath.EvalSymlinks(filepath.Dir(out))
	if err != nil {
		return BackupResult{}, contract.Errf(contract.CodeInvalid, "backup directory does not exist")
	}
	for _, w := range c.pol.Workspaces {
		if policy.Within(w, dir) {
			return BackupResult{}, contract.Errf(contract.CodePolicyDenied, "backups must stay outside source workspaces")
		}
	}
	n, err := c.store.Backup(ctx, filepath.Join(dir, filepath.Base(out)))
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			return BackupResult{}, contract.Errf(contract.CodeInvalid, "backup target already exists")
		}
		return BackupResult{}, err
	}
	path := filepath.Join(dir, filepath.Base(out))
	return BackupResult{Path: path, Manifest: store.ManifestPath(path), Bytes: n,
		Policy: "Backups contain every retained record, including later-deleted data; deletion does not reach existing backups."}, nil
}

// Environment is the optional host descriptor.
type Environment struct {
	Format          string            `json:"format"`
	SystemIdentity  string            `json:"system_identity,omitempty"`
	PolicyBaseline  string            `json:"policy_baseline,omitempty"`
	HarnessVersions map[string]string `json:"harness_versions,omitempty"`
	ActivationEpoch string            `json:"activation_epoch"`
}

// environment reads the host descriptor; absence is reported, not invented.
func (c *Core) environment() (*Environment, string) {
	if c.cfg.EnvironmentDescriptor == "" {
		return nil, "no environment descriptor configured"
	}
	f, err := os.Open(c.cfg.EnvironmentDescriptor)
	if err != nil {
		return nil, "environment descriptor unavailable"
	}
	defer f.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return nil, "environment descriptor is invalid"
	}
	var e Environment
	if contract.Decode(bytes.NewReader(data), &e) != nil || e.Format != contract.EnvironmentSpec ||
		e.ActivationEpoch == "" || len(e.ActivationEpoch) > 128 {
		return nil, "environment descriptor is invalid"
	}
	return &e, ""
}

// EnvironmentResult reports the current descriptor.
type EnvironmentResult struct {
	Descriptor *Environment `json:"descriptor"`
	Gap        string       `json:"gap,omitempty"`
	Recorded   bool         `json:"recorded"`
}

// EnvironmentStatus records a newly seen epoch for history and reports it.
func (c *Core) EnvironmentStatus(ctx context.Context, caller Caller) (EnvironmentResult, error) {
	if err := c.admin(caller); err != nil {
		return EnvironmentResult{}, err
	}
	env, gap := c.environment()
	out := EnvironmentResult{Descriptor: env, Gap: gap}
	if env == nil {
		return out, nil
	}
	err := c.write(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO environments (epoch, descriptor, first_seen) VALUES (?, ?, ?)`,
			env.ActivationEpoch, mustJSON(env), c.now())
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		out.Recorded = n > 0
		return nil
	})
	return out, err
}

// digestFile hashes a policy-checked file, bounded to 16 MiB.
func digestFile(f *os.File) (string, error) {
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 16<<20+1))
	if err != nil {
		return "", err
	}
	if len(b) > 16<<20 {
		return "", errors.New("file too large to digest")
	}
	return digestBytes(b), nil
}
