package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

var claimKinds = map[string]bool{"observation": true, "decision": true, "summary": true, "note": true}

// Sticky statuses are set by explicit actions and survive recomputation.
var sticky = map[string]bool{"superseded": true, "invalidated": true, "disputed": true}

func active(status string) bool { return status == "observed" || status == "inferred" }

type preparedRef struct {
	role, kind, ref, root string
	detail                contract.Ref
	state, lost           string
}

type preparedClaim struct {
	in                   contract.ClaimInput
	refs                 []preparedRef
	expires              string
	validFrom, reviewDue string
	evtTime              string
}

func boundedText(field, s string, limit int, required bool) error {
	if required && strings.TrimSpace(s) == "" {
		return contract.Errf(contract.CodeInvalid, "%s is required", field)
	}
	if len(s) > limit {
		return contract.Errf(contract.CodeInvalid, "%s exceeds %d bytes", field, limit)
	}
	return nil
}

func parseTime(field, s string) (string, error) {
	if s == "" {
		return "", nil
	}
	t, err := time.Parse(time.RFC3339Nano, s)
	if err != nil {
		return "", contract.Errf(contract.CodeInvalid, "%s must be RFC 3339", field)
	}
	t = t.UTC()
	if t.Year() < 0 || t.Year() > 9999 {
		return "", contract.Errf(contract.CodeInvalid, "%s is outside the RFC 3339 UTC range", field)
	}
	return t.Format(contract.TimeFormat), nil
}

// prepare validates a claim and resolves file digests outside any transaction.
func (c *Core) prepare(s Scope, in contract.ClaimInput, cache *sourceCache) (preparedClaim, error) {
	p := preparedClaim{in: in}
	if !claimKinds[in.Kind] {
		return p, contract.Errf(contract.CodeInvalid, "kind must be observation, decision, summary or note")
	}
	if err := boundedText("title", in.Title, 200, true); err != nil {
		return p, err
	}
	if err := boundedText("body", in.Body, 8192, false); err != nil {
		return p, err
	}
	if err := boundedText("rationale", in.Rationale, 4096, false); err != nil {
		return p, err
	}
	if len(in.Consequences) > 10 || len(in.Alternatives) > 10 || len(in.Support) > 20 || len(in.Depends) > 20 ||
		len(in.Supersedes) > 10 || len(in.Contradicts) > 10 || len(in.DerivedFrom) > 20 {
		return p, contract.Errf(contract.CodeInvalid, "too many alternatives or references")
	}
	for _, a := range in.Alternatives {
		if err := boundedText("alternative", a, 500, false); err != nil {
			return p, err
		}
	}
	for _, item := range in.Consequences {
		if err := boundedText("consequence", item, 500, true); err != nil {
			return p, err
		}
	}
	switch in.Status {
	case "":
		p.in.Status = "observed"
		if in.Kind == "summary" {
			p.in.Status = "inferred"
		}
	case "observed", "inferred":
	default:
		return p, contract.Errf(contract.CodeInvalid, "captured status must be observed or inferred")
	}
	if in.Kind == "summary" && p.in.Transform == "" {
		p.in.Transform = "agent-summary/1"
	}
	if len(p.in.Transform) > 64 {
		return p, contract.Errf(contract.CodeInvalid, "transform exceeds 64 bytes")
	}
	var err error
	if p.expires, err = parseTime("expires_at", in.ExpiresAt); err != nil {
		return p, err
	}
	if p.validFrom, err = parseTime("valid_from", in.ValidFrom); err != nil {
		return p, err
	}
	if p.reviewDue, err = parseTime("review_due_at", in.ReviewDueAt); err != nil {
		return p, err
	}
	if p.expires != "" && p.validFrom >= p.expires {
		return p, contract.Errf(contract.CodeInvalid, "valid_from must precede expires_at")
	}
	if p.evtTime, err = parseTime("event_time", in.EventTime); err != nil {
		return p, err
	}
	for _, r := range in.Support {
		pr, err := c.prepareRef(s, "support", r, cache)
		if err != nil {
			return p, err
		}
		p.refs = append(p.refs, pr)
	}
	for _, r := range in.Depends {
		pr, err := c.prepareRef(s, "depends", r, cache)
		if err != nil {
			return p, err
		}
		p.refs = append(p.refs, pr)
	}
	for _, id := range in.DerivedFrom {
		p.refs = append(p.refs, preparedRef{role: "support", kind: "claim", ref: id, detail: contract.Ref{Kind: "claim", Ref: id}, state: "ok"})
	}
	// The SQLite key omits details such as a section's fingerprint.
	// Collapse identical inputs only. Conflicting inputs must fail the batch
	// regardless of their order, before a write or receipt can be committed.
	type key struct{ role, kind, ref string }
	seen := make(map[key]int, len(p.refs))
	unique := p.refs[:0]
	for _, r := range p.refs {
		k := key{r.role, r.kind, r.ref}
		if i, ok := seen[k]; ok {
			if unique[i] != r {
				return p, contract.Errf(contract.CodeInvalid, "conflicting %s references for %s", r.kind, r.role)
			}
			continue
		}
		seen[k] = len(unique)
		unique = append(unique, r)
	}
	p.refs = unique
	return p, nil
}

func (c *Core) prepareRef(s Scope, role string, r contract.Ref, cache *sourceCache) (preparedRef, error) {
	pr := preparedRef{role: role, kind: r.Kind, detail: r, state: "ok"}
	for _, f := range []string{r.Ref, r.Path, r.Locator, r.Value, r.Card, r.Section, r.Symbol, r.Snapshot} {
		if len(f) > 512 {
			return pr, contract.Errf(contract.CodeInvalid, "reference field exceeds 512 bytes")
		}
	}
	switch {
	case role == "support" && r.Kind == "attempt":
		problem, attempt, _ := strings.Cut(r.Ref, "/")
		if !simKey.MatchString(problem) || !simKey.MatchString(attempt) {
			return pr, contract.Errf(contract.CodeInvalid, "attempt support needs problem/attempt")
		}
		pr.ref = r.Ref
	case role == "support" && (r.Kind == "event" || r.Kind == "turn" || r.Kind == "claim" || r.Kind == "checkpoint"):
		if r.Ref == "" {
			return pr, contract.Errf(contract.CodeInvalid, "%s reference needs ref", r.Kind)
		}
		pr.ref = r.Ref
	case r.Kind == "json_field":
		return c.prepareField(s.Root, role, r, cache)
	case r.Kind == "file" || r.Kind == "ast":
		f := cache.file(c, s.Root, r.Path)
		if f.err != nil {
			return pr, f.err
		}
		if r.SHA256 != "" && r.SHA256 != f.digest {
			return pr, contract.Errf(contract.CodeInvalid, "file digest differs from the observed file")
		}
		pr.detail.SHA256 = f.digest
		pr.ref = r.Path
		if r.Kind == "ast" && r.Symbol != "" {
			pr.ref = r.Path + "#" + r.Symbol
		}
		pr.root = measuredRoot(f.resolved, f.digest)
	case role == "depends" && r.Kind == "revision":
		v := r.Value
		if v == "" || v == "current" {
			head, err := c.pol.GitHead(s.Root)
			if err != nil {
				return pr, contract.Errf(contract.CodeInvalid, "current revision is unavailable")
			}
			v = head
		}
		pr.detail.Value, pr.ref = v, v
	case role == "depends" && r.Kind == "environment":
		epoch := r.Epoch
		if epoch == "" || epoch == "current" {
			env, _ := c.environment()
			if env == nil {
				return pr, contract.Errf(contract.CodeInvalid, "no host environment descriptor; the dependency would be unknown")
			}
			epoch = env.ActivationEpoch
		}
		pr.detail.Epoch, pr.ref = epoch, epoch
	case r.Kind == "tabula":
		if r.Card == "" || r.Section == "" || r.Fingerprint == "" {
			return pr, contract.Errf(contract.CodeInvalid, "tabula references need card, section and fingerprint")
		}
		pr.ref = r.Card + "#" + r.Section
		pr.root = "tabula:" + pr.ref + "@" + r.Fingerprint
	case role == "support" && (r.Kind == "check" || r.Kind == "external"):
		key := r.Ref + r.Locator
		if key == "" {
			return pr, contract.Errf(contract.CodeInvalid, "%s reference needs ref or locator", r.Kind)
		}
		pr.ref = key
		pr.root = r.Kind + ":" + key
	default:
		return pr, contract.Errf(contract.CodeInvalid, "unsupported %s reference kind", role)
	}
	return pr, nil
}

// A share is effective only while its owner is enrolled. Keep grants and
// revocations intact so re-enrollment restores only unrevoked shares.
const activeSharesFromSQL = ` FROM shares sh JOIN claims shared ON shared.id = sh.claim_id
	JOIN projects owner ON owner.id = shared.project_id
	WHERE sh.to_project = ? AND sh.revoked_at IS NULL AND owner.enrolled = 1`

// This predicate expects the claim alias c and the enrolled caller project twice.
const visibleClaimSQL = `(c.project_id = ? OR c.id IN (SELECT sh.claim_id` + activeSharesFromSQL + `))`

// For propagation and erasure, test visibility in the surviving claim's
// project. An already revoked edge must not create another change event.
const visiblePremiseSQL = `(child.project_id=source.project_id OR
             EXISTS (SELECT 1 FROM shares sh JOIN projects p ON p.id=source.project_id WHERE sh.claim_id=source.id
              AND sh.to_project=child.project_id AND sh.revoked_at IS NULL AND p.enrolled=1))`

func inScopeClaim(ctx context.Context, q querier, s Scope, id string) (owner string, ok bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT c.project_id FROM claims c WHERE c.id = ? AND `+visibleClaimSQL,
		id, s.ProjectID, s.ProjectID).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	return owner, err == nil, err
}

type storedEventFlags struct {
	MessageKey string `json:"message_key,omitempty"`
	Derived    bool   `json:"derived,omitempty"`
}

var errRef = contract.Errf(contract.CodeOutOfScope, "a referenced record does not exist in the caller's scope")

// A captured OpenCode turn snapshots its constituent source identities. Keep
// that internal projection bounded independently of the turn's text budget.
const (
	maxTurnSupportRoots  = contract.MaxTurnRoots
	maxTurnSupportEvents = 1000
)

var errTurnSupportLimit = contract.Errf(contract.CodeInvalid, "turn support exceeds the source limit; reference individual events instead")

func eventSupportRoot(ctx context.Context, q querier, session, id string, flags storedEventFlags) (string, error) {
	if flags.MessageKey != "" {
		// Adapter 1 stored the native part identity directly, except that a
		// top-level text message had no #0 suffix. Preserve an existing event
		// root so upgraded versions agree with already captured references.
		legacyNative := strings.TrimSuffix(flags.MessageKey, "#0")
		var legacyID string
		err := q.QueryRowContext(ctx, `SELECT id FROM events WHERE session_id = ? AND native_id = ?
			AND adapter_version = 'opencode-adapter/1' AND id_basis = 'native'`, session, legacyNative).Scan(&legacyID)
		if err == nil {
			return "event:" + legacyID, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		return "message:" + digestBytes([]byte(session+"\x00"+flags.MessageKey)), nil
	}
	return "event:" + id, nil
}

// turnSupportRoots returns the stable identities present when a turn is
// referenced. Later appended text must not add corroboration to an old claim.
// cutoff reconstructs a legacy reference at its enclosing claim's creation.
func turnSupportRoots(ctx context.Context, q querier, session, turn, cutoff string) ([]string, bool, error) {
	var upgraded bool
	if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE session_id = ?
		AND coalesce(json_extract(flags, '$.message_key'), '') != '')`, session).Scan(&upgraded); err != nil || !upgraded {
		return nil, false, err
	}
	query := `SELECT id, native_id, adapter_version, id_basis, flags, invalid FROM events WHERE session_id = ? AND turn_id = ?`
	args := []any{session, turn}
	if cutoff != "" {
		query += ` AND ingested_at <= ?`
		args = append(args, cutoff)
	}
	rows, err := q.QueryContext(ctx, query+` LIMIT ?`, append(args, maxTurnSupportEvents+1)...)
	if err != nil {
		return nil, false, err
	}
	type source struct{ id, native, adapter, basis, flags, invalid string }
	var sources []source
	for rows.Next() {
		if len(sources) == maxTurnSupportEvents {
			rows.Close()
			return nil, false, errTurnSupportLimit
		}
		var source source
		if err := rows.Scan(&source.id, &source.native, &source.adapter, &source.basis, &source.flags, &source.invalid); err != nil {
			rows.Close()
			return nil, false, err
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, false, err
	}
	rows.Close()
	set := map[string]bool{}
	versioned := false
	for _, source := range sources {
		var flags storedEventFlags
		if err := json.Unmarshal([]byte(source.flags), &flags); err != nil {
			return nil, false, err
		}
		linked := flags.MessageKey != ""
		if !linked && source.adapter == "opencode-adapter/1" && source.basis == "native" {
			if err := q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM events WHERE session_id = ?
				AND coalesce(json_extract(flags, '$.message_key'), '') != ''
				AND json_extract(flags, '$.message_key') IN (?, ?))`, session, source.native, source.native+"#0").Scan(&linked); err != nil {
				return nil, false, err
			}
		}
		versioned = versioned || linked
		if source.invalid != "" || flags.Derived {
			continue
		}
		root, err := eventSupportRoot(ctx, q, session, source.id, flags)
		if err != nil {
			return nil, false, err
		}
		if len(set) <= maxTurnSupportRoots {
			set[root] = true
		}
	}
	if !versioned {
		return nil, false, nil
	}
	if len(set) > maxTurnSupportRoots {
		return nil, true, errTurnSupportLimit
	}
	roots := make([]string, 0, len(set))
	for root := range set {
		roots = append(roots, root)
	}
	sort.Strings(roots)
	return roots, true, nil
}

// bindRef checks a source reference inside the transaction and derives its
// independence root and state.
func bindRef(ctx context.Context, tx *sql.Tx, s Scope, pr *preparedRef) error {
	var project sql.NullString
	var flags, invalid, session, harness string
	switch pr.kind {
	case "attempt":
		problem, attempt, _ := strings.Cut(pr.ref, "/")
		var path, digest string
		err := tx.QueryRowContext(ctx, `SELECT evidence, evidence_sha256 FROM sim_attempts
			WHERE project_id = ? AND problem = ? AND attempt = ? AND observed_at != ''`, s.ProjectID, problem, attempt).Scan(&path, &digest)
		if errors.Is(err, sql.ErrNoRows) {
			return errRef
		}
		if err != nil {
			return err
		}
		pr.detail = contract.Ref{Kind: "attempt", Ref: pr.ref, Path: path, SHA256: digest}
		pr.root = measuredRoot(path, digest)
		return nil
	case "event":
		if err := tx.QueryRowContext(ctx, `SELECT project_id, session_id, flags, invalid FROM events WHERE id = ?`, pr.ref).Scan(&project, &session, &flags, &invalid); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errRef
			}
			return err
		}
		var f storedEventFlags
		if err := json.Unmarshal([]byte(flags), &f); err != nil {
			return contract.InvalidStoredData()
		}
		if f.Derived {
			pr.state, pr.lost = "lost", "derived or injected context cannot corroborate"
		}
		var err error
		if pr.root, err = eventSupportRoot(ctx, tx, session, pr.ref, f); err != nil {
			return err
		}
	case "turn":
		if err := tx.QueryRowContext(ctx, `SELECT t.project_id, t.invalid, t.session_id, s.harness FROM turns t
			JOIN sessions s ON s.id = t.session_id WHERE t.id = ?`, pr.ref).Scan(&project, &invalid, &session, &harness); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errRef
			}
			return err
		}
		pr.root = "turn:" + pr.ref
	case "checkpoint":
		if err := tx.QueryRowContext(ctx, `SELECT t.project_id FROM checkpoints k JOIN tasks t ON t.id = k.task_id WHERE k.id = ?`, pr.ref).Scan(&project); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errRef
			}
			return err
		}
		pr.root = "checkpoint:" + pr.ref
	case "claim":
		if _, ok, err := inScopeClaim(ctx, tx, s, pr.ref); err != nil {
			return err
		} else if !ok {
			return errRef
		}
		var status string
		if err := tx.QueryRowContext(ctx, `SELECT status FROM claims WHERE id = ?`, pr.ref).Scan(&status); err != nil {
			return err
		}
		if !active(status) {
			pr.state, pr.lost = "lost", "source claim is "+status
		}
		return nil
	default:
		return nil
	}
	if !project.Valid || project.String != s.ProjectID {
		return errRef
	}
	if invalid != "" {
		pr.state, pr.lost = "lost", "source invalidated: "+invalid
	}
	if pr.kind == "turn" && harness == "opencode" && pr.state == "ok" {
		roots, stable, err := turnSupportRoots(ctx, tx, session, pr.ref, "")
		if err != nil {
			return err
		}
		if stable {
			switch {
			case len(roots) == 0:
				pr.state, pr.lost, pr.root = "lost", "turn has no independent source support", ""
			default:
				// Legacy roots are plain strings. A JSON array snapshots the
				// stable constituent roots of a versioned OpenCode turn.
				pr.root = mustJSON(roots)
			}
		}
	}
	return nil
}

// Capture records claims with provenance, references and supersession links.
func (c *Core) Capture(ctx context.Context, caller Caller, req contract.CaptureRequest) (contract.CaptureResult, error) {
	out := contract.CaptureResult{IDs: []string{}}
	if !caller.Has(contract.RoleCapture) {
		return out, errForbidden
	}
	s, err := c.scope(ctx, caller)
	if err != nil {
		return out, err
	}
	if len(req.Claims) == 0 || len(req.Claims) > 20 {
		return out, contract.Errf(contract.CodeInvalid, "capture between 1 and 20 claims")
	}
	plan := writePlan{op: "capture", key: req.RequestID, request: req}
	prepared := make([]preparedClaim, len(req.Claims))
	plan.prepare = func() error {
		var cache sourceCache
		for i, in := range req.Claims {
			var err error
			if prepared[i], err = c.prepare(s, in, &cache); err != nil {
				return err
			}
		}
		return nil
	}
	plan.replay = func(_ querier, a acknowledgement) error {
		if len(a.IDs) != len(req.Claims) {
			return contract.InvalidStoredData()
		}
		out.IDs, out.Revisions, out.Replayed = a.IDs, a.Revisions, true
		return nil
	}
	plan.apply = func(tx *sql.Tx, a *acknowledgement) error {
		if err := checkReplacements(ctx, tx, s, req); err != nil {
			return err
		}
		origin := mustJSON(map[string]string{"role": "capture", "via": "service"})
		var touched []string
		for _, p := range prepared {
			if len(p.in.Supersedes) > 0 && p.validFrom > a.at {
				return contract.Errf(contract.CodeInvalid, "a replacement cannot start in the future")
			}
			id := newID("clm_")
			if p.in.TaskID != "" {
				if _, ok, err := c.loadTask(ctx, tx, s, p.in.TaskID); err != nil {
					return err
				} else if !ok {
					return errRef
				}
				a.include("task", p.in.TaskID)
			}
			alts := mustJSON(nonNil(p.in.Alternatives))
			if _, err := tx.ExecContext(ctx, `INSERT INTO claims (id, project_id, worktree_id, task_id, kind, title, body, rationale,
				consequences, alternatives, asserted, status, origin, lineage, transform, created_at, event_time, expires_at,valid_from,review_due_at)
				VALUES (?, ?, ?, NULLIF(?, ''), ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULLIF(?, ''), NULLIF(?, ''),NULLIF(?, ''),NULLIF(?, ''))`,
				id, s.ProjectID, s.Worktree, p.in.TaskID, p.in.Kind, p.in.Title, p.in.Body, p.in.Rationale, mustJSON(nonNil(p.in.Consequences)), alts,
				p.in.Status, p.in.Status, origin, "self:"+id, p.in.Transform, a.at, p.evtTime, p.expires, p.validFrom, p.reviewDue); err != nil {
				return err
			}
			if err := a.journal.record(id, "created", "", "", ""); err != nil {
				return err
			}
			for i := range p.refs {
				pr := &p.refs[i]
				switch pr.kind {
				case "claim", "checkpoint", "turn", "event":
					a.include(pr.kind, pr.ref)
				}
				if err := bindRef(ctx, tx, s, pr); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO refs (claim_id, role, kind, ref, detail, root, state, lost_reason)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, id, pr.role, pr.kind, pr.ref, mustJSON(pr.detail), pr.root, pr.state, pr.lost); err != nil {
					return err
				}
				if pr.kind == "claim" && pr.role == "support" {
					if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO links (from_id, to_id, relation) VALUES (?, ?, 'derived_from')`, id, pr.ref); err != nil {
						return err
					}
				}
			}
			for _, old := range p.in.Supersedes {
				a.include("claim", old)
				if err := a.journal.setStatus(old, "superseded", "replaced by another claim", id); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO links (from_id, to_id, relation) VALUES (?, ?, 'supersedes')`, id, old); err != nil {
					return err
				}
				touched = append(touched, old)
			}
			for _, other := range p.in.Contradicts {
				a.include("claim", other)
				owner, ok, err := inScopeClaim(ctx, tx, s, other)
				if err != nil {
					return err
				} else if !ok {
					return errRef
				}
				added, err := tx.ExecContext(ctx, `INSERT OR IGNORE INTO links (from_id,to_id,relation) VALUES(?,?,'contradicts')`, id, other)
				if err != nil {
					return err
				}
				if n, err := added.RowsAffected(); err != nil {
					return err
				} else if n > 0 && owner != s.ProjectID {
					a.journal.localConflicts = append(a.journal.localConflicts, id)
				} else if n > 0 {
					if err := a.journal.record(other, "contradicted", "", "", id); err != nil {
						return err
					}
					touched = append(touched, other)
				}
			}
			out.IDs = append(out.IDs, id)
			touched = append(touched, id)
		}
		if _, err := a.journal.recompute(touched, ""); err != nil {
			return err
		}
		for _, id := range out.IDs {
			revision, err := claimRevision(ctx, tx, s, id, nil)
			if err != nil {
				return err
			}
			out.Revisions = append(out.Revisions, revision)
		}
		a.include("claim", out.IDs...)
		a.IDs, a.Revisions = out.IDs, out.Revisions
		return nil
	}
	if err := c.coordinatedWrite(ctx, caller, s, plan); err != nil {
		return contract.CaptureResult{}, err
	}
	out.Durable = true
	return out, nil
}

// Check all targets against the same snapshot before writing any member.
func checkReplacements(ctx context.Context, q querier, s Scope, req contract.CaptureRequest) error {
	targets := map[string]bool{}
	for _, in := range req.Claims {
		for _, id := range in.Supersedes {
			var want *int64
			if req.ExpectedRevisions != nil {
				value, ok := req.ExpectedRevisions[id]
				if !ok || value < 1 || targets[id] {
					return contract.Errf(contract.CodeInvalid, "supply one positive expected revision per replacement target")
				}
				want = &value
			}
			if _, err := claimRevision(ctx, q, s, id, want); err != nil {
				return err
			}
			targets[id] = true
		}
	}
	if req.ExpectedRevisions != nil && len(targets) != len(req.ExpectedRevisions) {
		return contract.Errf(contract.CodeInvalid, "unexpected replacement precondition")
	}
	return nil
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

// A measured root records the resolved source and the actual bytes at
// capture. Older file: and ast: roots could carry a caller-supplied digest.
func measuredRoot(path, digest string) string {
	return contract.MeasuredPrefix + filepath.Clean(path) + "@" + digest
}

type supportGraph struct {
	project string
	memo    map[string][]string
	// Evidence counts independently confirmed observations. Other reads
	// keep all visible provenance and evaluate applicability separately.
	observations *evaluator
}

// supportRoots returns the independent support roots of a claim. Summaries
// inherit their active sources' roots, so repetition never adds corroboration.
// A top-level claim is still evaluated for history and status recomputation;
// inactive claims never supply support to another claim.
func supportRoots(ctx context.Context, q querier, id string, depth int, memo map[string][]string) ([]string, error) {
	return claimSupportRoots(ctx, q, "", id, depth, memo)
}

// Scoped reads and recomputation count only visible premises. An empty
// project is reserved for inspecting the underlying provenance graph.
func claimSupportRoots(ctx context.Context, q querier, project, id string, depth int, memo map[string][]string) ([]string, error) {
	return supportGraph{project: project, memo: memo}.roots(ctx, q, id, depth)
}

func (g supportGraph) roots(ctx context.Context, q querier, id string, depth int) ([]string, error) {
	if depth > 8 {
		return nil, nil
	}
	// A request may reuse this memo across claims and their shared ancestors.
	key := id + ":" + strconv.Itoa(depth)
	if r, ok := g.memo[key]; ok {
		return r, nil
	}
	query := `SELECT c.project_id,c.kind,c.status,c.created_at,coalesce(c.worktree_id,'') FROM claims c WHERE c.id = ?`
	args := []any{id}
	if g.project != "" && depth > 0 {
		query += ` AND ` + visibleClaimSQL
		args = append(args, g.project, g.project)
	}
	var owner, kind, status, created, worktree string
	if err := q.QueryRowContext(ctx, query, args...).Scan(&owner, &kind, &status, &created, &worktree); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			g.memo[key] = nil
			return nil, nil
		}
		return nil, err
	}
	if depth > 0 && !active(status) {
		g.memo[key] = nil
		return nil, nil
	}
	rows, err := q.QueryContext(ctx, `SELECT kind, ref, root, state, detail FROM refs WHERE claim_id = ? AND role = 'support'`, id)
	if err != nil {
		return nil, err
	}
	var refs []refRow
	for rows.Next() {
		var r refRow
		r.Role = "support"
		var detail string
		if err := rows.Scan(&r.Kind, &r.Ref, &r.Root, &r.State, &detail); err != nil {
			rows.Close()
			return nil, err
		}
		if g.project != "" && g.project != owner && privateSupport(r.Kind) {
			continue
		}
		if r.State == "ok" && (r.Kind == "file" || r.Kind == "ast" || r.Kind == "json_field" || r.Kind == "attempt") {
			r.Detail, err = contract.DecodeRef(r.Role, r.Kind, r.Ref, detail, r.Root)
			if err != nil {
				rows.Close()
				return nil, err
			}
		}
		refs = append(refs, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	return g.fromRefs(ctx, q, id, kind, created, worktree, refs, depth)
}

// Provenance keeps distinct source paths. Observation counts collapse
// identical bytes across copies, aliases, AST, JSON and SIM references.
func (g supportGraph) artifactRoot(worktree string, r refRow) string {
	measured := strings.HasPrefix(r.Root, contract.MeasuredPrefix)
	if g.observations == nil {
		if measured {
			return r.Root
		}
		return measuredRoot(r.Detail.Path, r.Detail.SHA256)
	}
	if g.observations.unconfirmedLegacySupport(worktree, r) {
		return ""
	}
	return contract.MeasuredPrefix + r.Detail.SHA256
}

func (g supportGraph) fromRefs(ctx context.Context, q querier, id, kind, created, worktree string, refs []refRow, depth int) ([]string, error) {
	set := map[string]bool{}
	if kind == "decision" {
		// A recorded decision is its own observation of having been decided.
		set["self:"+id] = true
	}
	for _, r := range refs {
		if r.Role != "support" || r.State != "ok" {
			continue
		}
		if r.Kind == "claim" {
			sub, err := g.roots(ctx, q, r.Ref, depth+1)
			if err != nil {
				return nil, err
			}
			for _, s := range sub {
				set[s] = true
			}
			continue
		}
		switch r.Kind {
		case "file", "ast", "json_field", "attempt":
			r.Root = g.artifactRoot(worktree, r)
		}
		if r.Root != "" {
			if r.Kind == "turn" && strings.HasPrefix(r.Root, "[") {
				roots, err := contract.TurnRoots(r.Root)
				if err != nil {
					return nil, err
				}
				for _, root := range roots {
					set[root] = true
				}
			} else if r.Kind == "turn" && strings.HasPrefix(r.Root, "turn:") {
				var session, harness string
				err := q.QueryRowContext(ctx, `SELECT t.session_id, s.harness FROM turns t JOIN sessions s ON s.id = t.session_id
					WHERE t.id = ?`, r.Ref).Scan(&session, &harness)
				if errors.Is(err, sql.ErrNoRows) {
					continue
				}
				if err != nil {
					return nil, err
				}
				if harness == "opencode" {
					roots, stable, err := turnSupportRoots(ctx, q, session, r.Ref, created)
					if err != nil {
						return nil, err
					}
					if stable {
						for _, root := range roots {
							set[root] = true
						}
						continue
					}
				}
				set[r.Root] = true
			} else {
				set[r.Root] = true
			}
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	g.memo[id+":"+strconv.Itoa(depth)] = out
	return out, nil
}

func lineageOf(id string, roots []string) string {
	if len(roots) == 0 {
		return "self:" + id
	}
	h := sha256.Sum256([]byte(strings.Join(roots, "\n")))
	return hex.EncodeToString(h[:16])
}

// Update disputes or invalidates a claim, or invalidates a source record,
// and recomputes everything that depended on it.
func (c *Core) Update(ctx context.Context, caller Caller, req contract.UpdateRequest) (contract.UpdateResult, error) {
	out := contract.UpdateResult{ID: req.ID, Recomputed: []string{}}
	if !caller.Has(contract.RoleCapture) {
		return out, errForbidden
	}
	s, err := c.scope(ctx, caller)
	if err != nil {
		return out, err
	}
	if req.Status != "disputed" && req.Status != "invalidated" {
		return out, contract.Errf(contract.CodeInvalid, "status must be disputed or invalidated")
	}
	if err := boundedText("reason", req.Reason, 500, true); err != nil {
		return out, err
	}
	plan := writePlan{op: "update", key: req.RequestID, request: req}
	plan.replay = func(_ querier, a acknowledgement) error {
		if a.ID != req.ID || a.State != req.Status {
			return contract.InvalidStoredData()
		}
		out.Recomputed, out.Status, out.Revision, out.Replayed = nonNil(a.IDs), a.State, a.Revision, true
		return nil
	}
	plan.apply = func(tx *sql.Tx, a *acknowledgement) error {
		var affected []string
		isClaim := strings.HasPrefix(req.ID, "clm_")
		switch {
		case isClaim:
			if req.ExpectedRevision != nil && *req.ExpectedRevision < 1 {
				return contract.Errf(contract.CodeInvalid, "expected_revision must be positive")
			}
			if _, err := claimRevision(ctx, tx, s, req.ID, req.ExpectedRevision); err != nil {
				return err
			}
			if err := a.journal.setStatus(req.ID, req.Status, req.Reason, ""); err != nil {
				return err
			}
			a.include("claim", req.ID)
			affected = []string{req.ID}
			out.Status = req.Status
		case strings.HasPrefix(req.ID, "evt_") || strings.HasPrefix(req.ID, "trn_"):
			if req.ExpectedRevision != nil {
				return contract.Errf(contract.CodeInvalid, "only claims have revision preconditions")
			}
			if req.Status != "invalidated" {
				return contract.Errf(contract.CodeInvalid, "source records can only be invalidated")
			}
			table, kind := "events", "event"
			var turnID sql.NullString
			if strings.HasPrefix(req.ID, "trn_") {
				table, kind = "turns", "turn"
			} else {
				err := tx.QueryRowContext(ctx, `SELECT turn_id FROM events WHERE id = ? AND project_id = ?`, req.ID, s.ProjectID).Scan(&turnID)
				if errors.Is(err, sql.ErrNoRows) {
					return errRef
				}
				if err != nil {
					return err
				}
			}
			a.include(kind, req.ID)
			res, err := tx.ExecContext(ctx, `UPDATE `+table+` SET invalid = ? WHERE id = ? AND project_id = ?`, req.Reason, req.ID, s.ProjectID)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return errRef
			}
			if affected, err = loseSupport(ctx, tx, kind, req.ID, "source invalidated: "+req.Reason); err != nil {
				return err
			}
			if kind == "event" && turnID.Valid {
				if _, err := tx.ExecContext(ctx, `UPDATE turns SET invalid = CASE WHEN invalid = '' THEN ? ELSE invalid END
					WHERE id = ? AND project_id = ?`, req.Reason, turnID.String, s.ProjectID); err != nil {
					return err
				}
				turnAffected, err := loseSupport(ctx, tx, "turn", turnID.String, "source event invalidated: "+req.Reason)
				if err != nil {
					return err
				}
				affected = append(affected, turnAffected...)
			}
			out.Status = "invalidated"
		default:
			return contract.Errf(contract.CodeInvalid, "id must name a claim, event or turn")
		}
		cause := "support_lost"
		if isClaim {
			cause = ""
		}
		changed, err := a.journal.recompute(affected, cause)
		if err != nil {
			return err
		}
		if isClaim {
			// Resolving an indirect conflict can advance this same
			// subject again within the transaction.
			out.Revision, err = claimRevision(ctx, tx, s, req.ID, nil)
			if err != nil {
				return err
			}
		}
		for _, id := range changed {
			if _, ok, err := inScopeClaim(ctx, tx, s, id); err != nil {
				return err
			} else if ok {
				out.Recomputed = append(out.Recomputed, id)
			}
		}
		a.include("claim", out.Recomputed...)
		a.ID, a.IDs, a.Revision, a.State = req.ID, out.Recomputed, out.Revision, out.Status
		return nil
	}
	if err := c.coordinatedWrite(ctx, caller, s, plan); err != nil {
		return contract.UpdateResult{}, err
	}
	return out, nil
}

// loseSupport marks every reference to a source as lost and returns the claims affected.
func loseSupport(ctx context.Context, tx *sql.Tx, kind, ref, reason string) ([]string, error) {
	rows, err := tx.QueryContext(ctx, `SELECT DISTINCT claim_id FROM refs WHERE kind = ? AND ref = ?`, kind, ref)
	if err != nil {
		return nil, err
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	_, err = tx.ExecContext(ctx, `UPDATE refs SET state = 'lost', lost_reason = ? WHERE kind = ? AND ref = ?`, reason, kind, ref)
	return ids, err
}
