package core

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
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
	if p.in.Transform == simTransform {
		return p, contract.Errf(contract.CodeInvalid, "the trial result transform is reserved for sim observe")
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

// The grants view decides which foreign claims a project can see. This
// predicate expects the claim alias c and the enrolled caller project twice.
const visibleClaimSQL = `(c.project_id = ? OR c.id IN (SELECT claim_id FROM grants WHERE project_id = ?))`

// For propagation and erasure, test visibility in the surviving claim's
// project. An already revoked edge must not create another change event.
const visiblePremiseSQL = `(child.project_id=source.project_id OR
             EXISTS (SELECT 1 FROM grants g WHERE g.claim_id=source.id AND g.project_id=child.project_id))`

// inScopeClaim consults grants only for a foreign claim. Ownership never changes.
func inScopeClaim(ctx context.Context, q querier, s Scope, id string) (owner string, ok bool, err error) {
	err = q.QueryRowContext(ctx, `SELECT project_id FROM claims WHERE id = ?`, id).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil || owner == s.ProjectID {
		return owner, err == nil, err
	}
	err = q.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM grants WHERE claim_id = ? AND project_id = ?)`, id, s.ProjectID).Scan(&ok)
	if err != nil || !ok {
		return "", false, err
	}
	return owner, true, nil
}

var errRef = contract.Errf(contract.CodeOutOfScope, "a referenced record does not exist in the caller's scope")

// corroboratesSQL tells whether the source of a reference r can corroborate.
// An event, or any event of a turn, must be original and not invalidated.
// Capture and every read of stored references share this rule.
const corroboratesSQL = `CASE r.kind
	WHEN 'event' THEN EXISTS (SELECT 1 FROM events e WHERE e.id = r.ref AND ` + originalEventSQL + `)
	WHEN 'turn' THEN EXISTS (SELECT 1 FROM turns t JOIN events e ON e.turn_id = t.id
		WHERE t.id = r.ref AND t.invalid = '' AND ` + originalEventSQL + `)
	ELSE 1 END`

const originalEventSQL = `e.invalid = '' AND NOT coalesce(json_extract(e.flags, '$.derived'), 0)`

const ineligibleSource = "derived, injected or invalidated context cannot corroborate"

// dropIneligible treats a stored reference like a new capture of its source.
func (r *refRow) dropIneligible(corroborates bool) {
	if r.State == "ok" && !corroborates {
		r.State, r.Lost = "lost", ineligibleSource
	}
}

// bindRef checks a source reference inside the transaction and derives its
// independence root and state.
func bindRef(ctx context.Context, tx *sql.Tx, s Scope, pr *preparedRef) error {
	var project sql.NullString
	var invalid string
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
	case "event", "turn":
		if err := tx.QueryRowContext(ctx, `SELECT project_id, invalid FROM `+pr.kind+`s WHERE id = ?`, pr.ref).Scan(&project, &invalid); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return errRef
			}
			return err
		}
		var corroborates bool
		if err := tx.QueryRowContext(ctx, `SELECT `+corroboratesSQL+` FROM (SELECT ? AS kind, ? AS ref) r`, pr.kind, pr.ref).Scan(&corroborates); err != nil {
			return err
		}
		if !corroborates {
			pr.state, pr.lost = "lost", ineligibleSource
		}
		pr.root = pr.kind + ":" + pr.ref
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
		if err := c.insertClaims(ctx, tx, caller, s, a, prepared); err != nil {
			return err
		}
		out.IDs, out.Revisions = a.IDs, a.Revisions
		return nil
	}
	if err := c.coordinatedWrite(ctx, caller, s, plan); err != nil {
		return contract.CaptureResult{}, err
	}
	out.Durable = true
	return out, nil
}

// Both explicit captures and opted-in SIM observations use the same
// transaction for references, journal entries and support assessment.
func (c *Core) insertClaims(ctx context.Context, tx *sql.Tx, caller Caller, s Scope, a *acknowledgement, prepared []preparedClaim) error {
	origin := caller.origin()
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
		a.IDs = append(a.IDs, id)
		touched = append(touched, id)
	}
	if _, err := a.journal.recompute(touched, ""); err != nil {
		return err
	}
	for _, id := range a.IDs {
		revision, err := claimRevision(ctx, tx, s, id, nil)
		if err != nil {
			return err
		}
		a.Revisions = append(a.Revisions, revision)
	}
	a.include("claim", a.IDs...)
	return nil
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
	// Evidence counts observations by their measured bytes. Other reads
	// keep all visible provenance and evaluate applicability separately.
	observations bool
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
	query := `SELECT c.project_id,c.kind,c.status FROM claims c WHERE c.id = ?`
	args := []any{id}
	if g.project != "" && depth > 0 {
		query += ` AND ` + visibleClaimSQL
		args = append(args, g.project, g.project)
	}
	var owner, kind, status string
	if err := q.QueryRowContext(ctx, query, args...).Scan(&owner, &kind, &status); err != nil {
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
	var refs []refRow
	for row := range eachRow(ctx, q, `SELECT r.kind, r.ref, r.root, r.state, r.detail, `+corroboratesSQL+`
		FROM refs r WHERE r.claim_id = ? AND r.role = 'support'`, id) {
		var r refRow
		r.Role = "support"
		var detail string
		var corroborates bool
		if err := row.Scan(&r.Kind, &r.Ref, &r.Root, &r.State, &detail, &corroborates); err != nil {
			return nil, err
		}
		r.dropIneligible(corroborates)
		if g.project != "" && g.project != owner && privateSupport(r.Kind) {
			continue
		}
		if r.State == "ok" && (r.Kind == "file" || r.Kind == "ast" || r.Kind == "json_field" || r.Kind == "attempt") {
			var err error
			if r.Detail, err = contract.DecodeRef(r.Role, r.Kind, r.Ref, detail, r.Root); err != nil {
				return nil, err
			}
		}
		refs = append(refs, r)
	}
	return g.fromRefs(ctx, q, id, kind, refs, depth)
}

// Provenance keeps distinct source paths. Observation counts collapse
// identical bytes across copies, aliases, AST, JSON and SIM references.
func (g supportGraph) artifactRoot(r refRow) string {
	switch {
	case g.observations && r.asserted():
		return ""
	case g.observations:
		return contract.MeasuredPrefix + r.Detail.SHA256
	case strings.HasPrefix(r.Root, contract.MeasuredPrefix):
		return r.Root
	}
	return measuredRoot(r.Detail.Path, r.Detail.SHA256)
}

func (g supportGraph) fromRefs(ctx context.Context, q querier, id, kind string, refs []refRow, depth int) ([]string, error) {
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
			r.Root = g.artifactRoot(r)
		case "event", "turn":
			r.Root = r.Kind + ":" + r.Ref
		}
		if r.Root != "" {
			set[r.Root] = true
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
	ids, err := texts(ctx, tx, `SELECT DISTINCT claim_id FROM refs WHERE kind = ? AND ref = ?`, kind, ref)
	if err != nil {
		return nil, err
	}
	_, err = tx.ExecContext(ctx, `UPDATE refs SET state = 'lost', lost_reason = ? WHERE kind = ? AND ref = ?`, reason, kind, ref)
	return ids, err
}
