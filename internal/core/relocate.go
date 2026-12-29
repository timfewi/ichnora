package core

import (
	"context"
	"crypto/hmac"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
	"github.com/timfewi/ichnora/internal/store"
)

const (
	relocationTTL = 10 * time.Minute
	maxRelocated  = 64
)

// RootMove is one reviewed mapping. The worktree ID never changes.
type RootMove struct {
	Worktree string `json:"worktree"`
	Kind     string `json:"kind"`
	From     string `json:"from"`
	To       string `json:"to"`
	// Action is move, restore for the original path, or keep.
	Action string `json:"action"`
	// Source is the condition of the registered path.
	Source string `json:"source"`
	// Identity is verified, unobserved for roots without a recorded
	// directory, or changed if the destination is a different directory.
	Identity string `json:"identity"`
	Git      string `json:"git"`

	observed string
	recorded string
}

// RelocationConflict blocks the complete request.
type RelocationConflict struct {
	Code     string `json:"code"`
	Worktree string `json:"worktree,omitempty"`
	Path     string `json:"path,omitempty"`
	Project  string `json:"project,omitempty"`
	Message  string `json:"message"`
}

// Relocation previews or reports a remapping of existing worktrees.
type Relocation struct {
	Project      string               `json:"project"`
	Name         string               `json:"name"`
	PreviousName string               `json:"previous_name,omitempty"`
	Enrolled     bool                 `json:"enrolled"`
	Quarantined  bool                 `json:"quarantined"`
	Moves        []RootMove           `json:"moves"`
	Unchanged    []Root               `json:"unchanged"`
	Conflicts    []RelocationConflict `json:"conflicts"`
	Consequences []string             `json:"consequences"`
	Confirm      string               `json:"confirm,omitempty"`
	ExpiresAt    string               `json:"expires_at,omitempty"`
	Applied      bool                 `json:"applied"`
}

func (r *Relocation) conflict(code string, m RootMove, path, project, message string) {
	r.Conflicts = append(r.Conflicts, RelocationConflict{Code: code, Worktree: m.Worktree, Path: path, Project: project, Message: message})
}

// destination accepts only the canonical spelling of an allowed Git checkout.
func (c *Core) destination(path string) (string, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || strings.ContainsRune(path, 0) {
		return "", contract.Errf(contract.CodeInvalid, "map requires WORKTREE_ID=ABSOLUTE_PATH without . or .. components")
	}
	resolved, err := c.pol.EnrollRoot(path)
	if err != nil {
		return "", err
	}
	if resolved != path {
		return "", contract.Errf(contract.CodePolicyDenied, "destination is an alias; use its canonical path")
	}
	if c.pol.Checkout(path) != path {
		return "", contract.Errf(contract.CodePolicyDenied, "destination is not the top of a Git checkout")
	}
	identity, err := c.pol.RootIdentity(path)
	if err != nil {
		return "", contract.Errf(contract.CodePolicyDenied, "destination identity cannot be read")
	}
	return identity, nil
}

// planRelocation is shared by preview and apply. It repeats every filesystem
// and database check and never writes.
func (c *Core) planRelocation(ctx context.Context, q querier, caller Caller, req contract.AdminRequest) (*Relocation, error) {
	if len(req.Map) == 0 || len(req.Map) > maxRelocated {
		return nil, contract.Errf(contract.CodeInvalid, "relocate requires 1 to %d mappings", maxRelocated)
	}
	if !filepath.IsAbs(caller.Cwd) {
		return nil, contract.Errf(contract.CodeOutOfScope, "the caller's working directory is unknown; run relocate from an existing directory")
	}
	project, err := c.loadProject(ctx, q, req.Project)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, contract.Errf(contract.CodeNotFound, "unknown project ID")
	} else if err != nil {
		return nil, err
	}
	out := &Relocation{Project: project.ID, Name: project.Name, Enrolled: project.Enrolled, Quarantined: project.Quarantined,
		Moves: []RootMove{}, Unchanged: []Root{}, Conflicts: []RelocationConflict{}, Consequences: []string{}}
	if req.Name != "" && req.Name != project.Name {
		if err := validName(req.Name); err != nil {
			return nil, err
		}
		out.PreviousName, out.Name = project.Name, req.Name
		var taken bool
		if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM projects WHERE id != ? AND (name = ? OR id = ?))`, project.ID, req.Name, req.Name).Scan(&taken); err != nil {
			return nil, err
		}
		if taken {
			out.conflict("name_taken", RootMove{}, "", "", "another project already uses this name or ID")
		}
	}
	roots := map[string]Root{}
	primary := ""
	for _, r := range project.Roots {
		roots[r.Worktree] = r
		if r.Kind == "primary" {
			primary = r.Path
		}
	}
	mapped, targets := map[string]bool{}, map[string]bool{}
	changed := out.PreviousName != "" || project.Quarantined
	for _, m := range req.Map {
		root, ok := roots[m.Worktree]
		if !ok {
			return nil, contract.Errf(contract.CodeNotFound, "worktree does not belong to this project")
		}
		if mapped[m.Worktree] || targets[m.Path] {
			return nil, contract.Errf(contract.CodeInvalid, "each worktree and each destination can be mapped once")
		}
		mapped[m.Worktree], targets[m.Path] = true, true
		observed, err := c.destination(m.Path)
		if err != nil {
			return nil, err
		}
		if policy.Within(root.Path, caller.Cwd) || policy.Within(m.Path, caller.Cwd) {
			return nil, contract.Errf(contract.CodeInvalid, "run relocate from outside the affected checkouts")
		}
		move := RootMove{Worktree: root.Worktree, Kind: root.Kind, From: root.Path, To: m.Path, Action: "move", Source: root.Condition,
			observed: observed, recorded: root.identity}
		if move.Source == "" {
			move.Source = rootPresent
		}
		switch {
		case !policy.StrongIdentity(move.recorded):
			move.Identity = "unobserved"
		case policy.SameIdentity(move.recorded, observed):
			move.Identity = "verified"
		default:
			move.Identity = "changed"
		}
		if move.To == move.From {
			move.Action = "restore"
			if root.MissingSince == "" && !project.Quarantined && move.Identity != "changed" {
				move.Action = "keep"
			}
		}
		changed = changed || move.Action != "keep"
		if move.Kind == "primary" {
			primary = move.To
		}
		out.Moves = append(out.Moves, move)
	}
	if !changed {
		return nil, contract.Errf(contract.CodeInvalid, "nothing to relocate; every mapping is already current")
	}
	for i := range out.Moves {
		if err := c.checkMove(ctx, q, out, &out.Moves[i], primary, req.AcceptIdentityChange); err != nil {
			return nil, err
		}
	}
	if err := c.checkOccupied(ctx, q, out, req.AcceptIdentityChange); err != nil {
		return nil, err
	}
	for _, r := range project.Roots {
		if mapped[r.Worktree] {
			continue
		}
		out.Unchanged = append(out.Unchanged, r)
		switch {
		case r.MissingSince != "" || r.Condition != "":
			out.Consequences = append(out.Consequences, "Worktree "+r.Worktree+" is not part of this request and stays unavailable.")
		case r.Kind == "worktree" && c.pol.PrimaryCheckout(r.Path) != primary:
			out.Consequences = append(out.Consequences, "Worktree "+r.Worktree+" does not link to the primary checkout; check it with git worktree repair.")
		}
	}
	out.Consequences = append(out.Consequences,
		"Project, worktree, claim, task and checkpoint IDs, revisions, history and grants stay unchanged.",
		"Path-bound evidence is measured again at the new location. Existing cursors and previews expire.")
	if !project.Enrolled {
		out.Consequences = append(out.Consequences, "The project stays withdrawn.")
	}
	return out, nil
}

func (c *Core) checkMove(ctx context.Context, q querier, out *Relocation, m *RootMove, primary string, accept bool) error {
	verified := m.Identity == "verified"
	if c.pol.Excluded(m.From) {
		out.conflict("excluded", *m, m.From, "", "the registered path is excluded by host policy; change the policy first")
	}
	if m.Action == "move" {
		_, err := os.Lstat(m.From)
		switch {
		case m.Source == rootMissing, m.Source == rootReplaced && verified:
		// The former workspace may have moved or left the configuration.
		case m.Source == rootWorkspaceAbsent && (verified || accept) && errors.Is(err, os.ErrNotExist):
		case m.Source == rootPresent:
			out.conflict("source_present", *m, m.From, "", "a directory still exists at the registered path; move it aside first")
		default:
			out.conflict("source_uncertain", *m, m.From, "", "the registered path is "+m.Source+"; its absence cannot be established")
		}
	}
	switch m.Identity {
	case "unobserved":
		out.Consequences = append(out.Consequences, "Worktree "+m.Worktree+" has no recorded directory identity. Confirm only if you know that this is the same checkout.")
	case "changed":
		if !accept {
			out.conflict("identity_changed", *m, m.To, "", "the destination is not the directory observed earlier; use --accept-identity-change only for a reviewed copy")
		} else {
			out.Consequences = append(out.Consequences, "Worktree "+m.Worktree+" is assigned to a different directory than the one observed earlier.")
		}
	}

	git := c.pol.PrimaryCheckout(m.To)
	switch {
	case git == "":
		m.Git = "invalid"
	case m.Kind == "primary" && git == m.To:
		m.Git = "primary"
	case m.Kind == "worktree" && git == primary && git != m.To:
		m.Git = "linked"
	case git == m.To:
		m.Git = "independent"
	default:
		m.Git = "linked_elsewhere"
	}
	switch m.Git {
	case "invalid":
		out.conflict("git_relationship", *m, m.To, "", "Git metadata does not link back to this checkout; repair it and map the primary checkout too")
	case "independent":
		if !verified && !accept {
			out.conflict("git_relationship", *m, m.To, "", "the destination is not a linked worktree of the primary checkout")
		}
	case "linked_elsewhere":
		if !accept {
			out.conflict("git_relationship", *m, m.To, "", "the destination links to a different primary checkout; map that primary in the same request")
		}
	}
	if m.Git == "independent" || m.Git == "linked_elsewhere" {
		out.Consequences = append(out.Consequences, "Worktree "+m.Worktree+" keeps a manual mapping that Git does not confirm.")
	}

	if !verified {
		other, err := c.registeredElsewhere(ctx, q, m.observed, "", m.Worktree)
		if err != nil {
			return err
		}
		if other != nil && !accept {
			out.conflict("identity_registered", *m, m.To, other.project, "this directory was observed as a checkout of another registered worktree")
		}
	}
	return c.checkExecutions(ctx, q, out, m)
}

// checkOccupied compares all destinations with one pass over the registry.
func (c *Core) checkOccupied(ctx context.Context, q querier, out *Relocation, accept bool) error {
	rows, err := q.QueryContext(ctx, `SELECT path, project_id, worktree_id FROM roots ORDER BY path`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var path, project, worktree string
		if err := rows.Scan(&path, &project, &worktree); err != nil {
			return err
		}
		for _, m := range out.Moves {
			switch {
			case m.Worktree == worktree:
			case path == m.To:
				out.conflict("destination_registered", m, path, project, "the destination already belongs to a registered worktree; neither history is merged or replaced")
			case project == out.Project:
			case policy.Within(m.To, path):
				// Without its own Git boundary the inner root would resolve
				// to the relocated checkout.
				if _, err := os.Lstat(path); err == nil && !policy.IsRepository(path) {
					out.conflict("nested_scope", m, path, project, "the destination would capture another registered root")
				}
			case policy.Within(path, m.To) && m.Identity != "verified" && !accept:
				out.conflict("nested_scope", m, path, project, "the destination lies inside another registered root")
			}
		}
	}
	return rows.Err()
}

func (c *Core) checkExecutions(ctx context.Context, q querier, out *Relocation, m *RootMove) error {
	var raw string
	err := q.QueryRowContext(ctx, `SELECT body FROM execution_state WHERE worktree_id = ?`, m.Worktree).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	state, err := contract.StoredExecutions(raw)
	if err != nil {
		return err
	}
	epoch, err := store.RestoreEpoch(ctx, q)
	if err != nil {
		return err
	}
	now := c.Now().Unix()
	for _, x := range state.Runs {
		if x.Job.State == "running" && x.Epoch == epoch && now < x.Lease && x.Lease <= now+leaseSeconds+5 && !c.wrappers.exited(x.Job.ID) {
			out.conflict("active_execution", *m, "", "", "a tracked run is still active in this worktree; stop it or wait for its lease to end")
			return nil
		}
	}
	return nil
}

// relocationToken binds the reviewed plan, the policy generation and an
// expiry. The expiry is readable but covered by the signature.
func (c *Core) relocationToken(ctx context.Context, q querier, plan *Relocation, accept bool, expires int64) (string, error) {
	generation, err := store.Generation(ctx, q)
	if err != nil {
		return "", err
	}
	epoch, err := store.RestoreEpoch(ctx, q)
	if err != nil {
		return "", err
	}
	reviewed := *plan
	reviewed.Confirm, reviewed.ExpiresAt, reviewed.Applied = "", "", false
	identities := make([][2]string, len(plan.Moves))
	for i, m := range plan.Moves {
		identities[i] = [2]string{m.recorded, m.observed}
	}
	mac := c.sign("relocate/1", epoch, strconv.FormatInt(generation, 10), strconv.FormatInt(expires, 10),
		strconv.FormatBool(accept), mustJSON(reviewed), mustJSON(identities))
	return fmt.Sprintf("%d.%s", expires, mac[:32]), nil
}

// RelocatePreview reports a remapping without registering the destination.
func (c *Core) RelocatePreview(ctx context.Context, caller Caller, req contract.AdminRequest) (*Relocation, error) {
	if err := c.admin(caller); err != nil {
		return nil, err
	}
	tx, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	plan, err := c.planRelocation(ctx, tx, caller, req)
	if err != nil || len(plan.Conflicts) > 0 {
		return plan, err
	}
	expires := c.Now().UTC().Add(relocationTTL).Truncate(time.Second)
	if plan.Confirm, err = c.relocationToken(ctx, tx, plan, req.AcceptIdentityChange, expires.Unix()); err != nil {
		return nil, err
	}
	plan.ExpiresAt = expires.Format(contract.TimeFormat)
	return plan, nil
}

// RelocateApply repeats the reviewed plan inside the writer transaction and
// changes every mapping or none.
func (c *Core) RelocateApply(ctx context.Context, caller Caller, req contract.AdminRequest) (*Relocation, error) {
	if err := c.admin(caller); err != nil {
		return nil, err
	}
	stale := contract.Errf(contract.CodeConflict, "confirmation is invalid, expired or does not match the current state; preview again")
	stamp, _, _ := strings.Cut(req.Confirm, ".")
	expires, err := strconv.ParseInt(stamp, 10, 64)
	if err != nil {
		return nil, stale
	}
	var plan *Relocation
	err = c.write(ctx, func(tx *sql.Tx) error {
		var err error
		if plan, err = c.planRelocation(ctx, tx, caller, req); err != nil {
			return err
		}
		if len(plan.Conflicts) > 0 {
			return contract.Errf(contract.CodeConflict, "relocation is blocked (%s); preview again for details", plan.Conflicts[0].Code)
		}
		token, err := c.relocationToken(ctx, tx, plan, req.AcceptIdentityChange, expires)
		if err != nil {
			return err
		}
		if !hmac.Equal([]byte(token), []byte(req.Confirm)) || c.Now().Unix() >= expires {
			return stale
		}
		if err := newJournal(ctx, tx, c.now()).visibilityChange(func() error {
			for _, m := range plan.Moves {
				res, err := tx.ExecContext(ctx, `UPDATE roots SET path = ? WHERE worktree_id = ? AND path = ? AND project_id = ?`, m.To, m.Worktree, m.From, plan.Project)
				if err != nil {
					return err
				}
				if n, err := res.RowsAffected(); err != nil || n != 1 {
					return errors.Join(err, stale)
				}
			}
			return nil
		}); err != nil {
			return err
		}
		for _, m := range plan.Moves {
			if _, err := tx.ExecContext(ctx, `INSERT INTO root_state (worktree_id, identity) VALUES (?, ?)
				ON CONFLICT (worktree_id) DO UPDATE SET identity = excluded.identity, missing_since = NULL`, m.Worktree, m.observed); err != nil {
				return err
			}
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM quarantines WHERE project_id = ?`, plan.Project); err != nil {
			return err
		}
		if plan.PreviousName != "" {
			if _, err := tx.ExecContext(ctx, `UPDATE projects SET name = ? WHERE id = ?`, plan.Name, plan.Project); err != nil {
				return err
			}
		}
		return store.BumpGeneration(ctx, tx)
	})
	if err != nil {
		return nil, err
	}
	plan.Quarantined, plan.Applied = false, true
	return plan, nil
}
