package core

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/timfewi/ichnora/internal/contract"
)

// Applicability states, computed at read time and never stored.
const (
	ApCurrent   = "current"
	ApDurable   = "durable"
	ApUnchecked = "unchecked"
	ApStale     = "stale"
	ApExpired   = "expired"
	ApUnknown   = "unknown"
	ApFuture    = "not_yet_valid"
)

// maxToolCalls bounds external revalidation per request; beyond it the
// result is unknown rather than silently current.
const maxToolCalls = 8

// evaluator validates dependencies against current state for one request.
type evaluator struct {
	c            *Core
	ctx          context.Context
	now          string
	at           time.Time
	env          *Environment
	envGap       string
	roots        map[string]mappedRoot
	heads        map[string]headCheck
	tabula       map[documentKey]sectionSelection
	toolUsed     int
	sources      map[sourceKey]verdict
	files        sourceCache
	fieldResults map[fieldQuery]fieldResult
}

type headCheck struct {
	head string
	err  error
}

func (c *Core) evaluator(ctx context.Context, q querier) (*evaluator, error) {
	return c.evaluatorAt(ctx, q, c.Now().UTC())
}

func (c *Core) evaluatorAt(ctx context.Context, q querier, at time.Time) (*evaluator, error) {
	env, gap := c.environment()
	e := &evaluator{sources: make(map[sourceKey]verdict), c: c, ctx: ctx, at: at, now: at.Format(contract.TimeFormat), env: env, envGap: gap, roots: map[string]mappedRoot{},
		heads: map[string]headCheck{}, tabula: map[documentKey]sectionSelection{}}
	rows, err := q.QueryContext(ctx, `SELECT worktree_id, path, coalesce(s.identity, '')
		FROM roots LEFT JOIN root_state s USING (worktree_id) WHERE s.missing_since IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var wt string
		var r mappedRoot
		if err := rows.Scan(&wt, &r.path, &r.identity); err != nil {
			return nil, err
		}
		e.roots[wt] = r
	}
	return e, rows.Err()
}

type mappedRoot struct {
	path, identity string
	checked        bool
}

// root returns a mapped path only while it holds the observed checkout.
// Files in a replacement are not evidence about the previous one.
func (e *evaluator) root(worktree string) string {
	r, ok := e.roots[worktree]
	if ok && !r.checked {
		if !e.c.sameRoot(r.path, r.identity) {
			r.path = ""
		}
		r.checked = true
		e.roots[worktree] = r
	}
	return r.path
}

func (e *evaluator) file(root, rel string) fileCheck {
	return e.files.file(e.c, root, rel)
}

func (e *evaluator) head(root string) headCheck {
	if h, ok := e.heads[root]; ok {
		return h
	}
	h, err := e.c.pol.GitHead(root)
	e.heads[root] = headCheck{h, err}
	return e.heads[root]
}

type verdict struct {
	state   string
	code    string
	reasons []string
}

func assessed(state, code, text string) verdict {
	return verdict{state: state, code: code, reasons: []string{text}}
}

// A comparison describes the tested predicate. An unexpired decision
// without dependencies provides no comparison, even while it is durable.
func (v verdict) comparison() contract.Comparison {
	outcome := "unknown"
	switch v.state {
	case ApCurrent:
		outcome = "match"
	case ApStale, ApExpired, ApFuture:
		outcome = "mismatch"
	case ApDurable, ApUnchecked:
		outcome = "not_checked"
	}
	return contract.Comparison{Outcome: outcome, ReasonCode: v.code}
}
func (v *verdict) mark(state, code, reason string) {
	rank := map[string]int{ApCurrent: 0, ApUnknown: 1, ApStale: 2, ApExpired: 3, ApFuture: 4}
	if v.code == "" || rank[state] > rank[v.state] {
		v.state, v.code = state, code
		v.reasons = append([]string{reason}, v.reasons...)
		return
	}
	v.reasons = append(v.reasons, reason)
}

// dep validates one stored dependency against the claim's worktree root.
func (e *evaluator) dep(v *verdict, root string, d contract.Ref) {
	switch d.Kind {
	case "json_field":
		e.fieldDependency(v, root, d)
	case "file", "ast":
		if root == "" {
			v.mark(ApUnknown, "worktree_unmapped", "worktree root is no longer mapped")
			return
		}
		f := e.file(root, d.Path)
		switch {
		case f.err != nil:
			v.mark(ApUnknown, "file_unavailable", "file unavailable: "+d.Path)
		case f.digest != d.SHA256:
			v.mark(ApStale, "file_digest_changed", "file changed: "+d.Path)
		default:
			v.mark(ApCurrent, "file_digest_matched", "file unchanged: "+d.Path)
		}
	case "revision":
		if root == "" {
			v.mark(ApUnknown, "worktree_unmapped", "worktree root is no longer mapped")
			return
		}
		h := e.head(root)
		switch {
		case h.err != nil:
			v.mark(ApUnknown, "revision_unavailable", "revision unavailable")
		case h.head != d.Value:
			v.mark(ApStale, "revision_changed", "revision changed")
		default:
			v.mark(ApCurrent, "revision_matched", "revision unchanged")
		}
	case "environment":
		switch {
		case e.env == nil:
			v.mark(ApUnknown, "environment_unavailable", "host applicability unknown: "+e.envGap)
		case e.env.ActivationEpoch != d.Epoch:
			v.mark(ApStale, "environment_changed", "host environment epoch changed")
		default:
			v.mark(ApCurrent, "environment_matched", "host environment epoch unchanged")
		}
	case "tabula":
		e.tabulaDep(v, root, d)
	default:
		v.mark(ApUnknown, "dependency_unsupported", "unsupported dependency kind")
	}
}

// tabulaDep re-reads the card section through Tabula and requires the same
// section id and fingerprint; a renamed or edited section is stale.
func (e *evaluator) tabulaDep(v *verdict, root string, d contract.Ref) {
	if root == "" || d.Path == "" {
		v.mark(ApUnknown, "section_unbound", "tabula reference lacks a source path")
		return
	}
	key := documentKey{root, d.Path}
	result, ok := e.tabula[key]
	if !ok {
		if e.toolUsed >= maxToolCalls {
			v.mark(ApUnknown, "revalidation_limit", "revalidation budget exhausted")
			return
		}
		e.toolUsed++
		res := e.c.tools.TabulaContext(e.ctx, root, []string{d.Path}, 65536)
		if res.Status != "ok" {
			result.unavailable = res.Status
		} else if !contract.UnambiguousObject(res.Output) || json.Unmarshal(res.Output, &result) != nil {
			result = sectionSelection{}
		}
		e.tabula[key] = result
	}
	v.mark(result.compare(d))
}

type tabulaSection struct {
	ID          string `json:"id"`
	Card        string `json:"card"`
	Fingerprint string `json:"section_fingerprint"`
	Freshness   string `json:"freshness"`
}

type sectionSelection struct {
	unavailable  string
	Status       string          `json:"status"`
	Sections     []tabulaSection `json:"sections"`
	UnknownPaths []string        `json:"unknown_paths"`
	Omitted      []struct {
		ID string `json:"id"`
	} `json:"omitted"`
}

// A successful process can still return a partial selection. A positive
// comparison needs the exact card and section with explicit freshness.
// Absence is meaningful only when the adapter reports complete coverage.
func (result sectionSelection) compare(d contract.Ref) (state, code, reason string) {
	if result.unavailable != "" {
		return ApUnknown, "adapter_unavailable", "tabula revalidation: " + result.unavailable
	}
	if result.Status != "ok" || result.Sections == nil ||
		result.UnknownPaths == nil || len(result.UnknownPaths) != 0 || result.Omitted == nil {
		return ApUnknown, "adapter_invalid", "tabula output does not establish source coverage"
	}
	for _, skipped := range result.Omitted {
		if skipped.ID == "" || skipped.ID == d.Section {
			return ApUnknown, "section_incomplete", "tabula selection may omit the section"
		}
	}
	var match *tabulaSection
	for i := range result.Sections {
		s := &result.Sections[i]
		if s.ID == "" || s.Card == "" {
			return ApUnknown, "adapter_invalid", "tabula section identity missing"
		}
		if s.ID != d.Section || s.Card != d.Card {
			continue
		}
		if match != nil {
			return ApUnknown, "section_ambiguous", "tabula section occurs more than once"
		}
		match = s
	}
	if match == nil {
		if len(result.Omitted) > 0 {
			return ApUnknown, "section_incomplete", "tabula selection may omit the section"
		}
		return ApStale, "section_changed", "tabula section no longer returned"
	}
	if match.Fingerprint == "" || match.Freshness != "current" && match.Freshness != "stale" {
		return ApUnknown, "section_unverified", "tabula fingerprint or freshness unavailable"
	}
	if match.Fingerprint != d.Fingerprint {
		return ApStale, "section_changed", "tabula section changed"
	}
	if match.Freshness == "stale" {
		return ApStale, "section_stale", "tabula section is stale"
	}
	return ApCurrent, "section_matched", "tabula section unchanged"
}

// claim computes a claim's applicability from its expiry and dependencies.
// Only an expiry keeps a dependency-free decision durable: without one nothing
// could ever revalidate it, so it stays an unchecked lead.
func (e *evaluator) claim(kind, worktree, expires string, deps []contract.Ref) verdict {
	v := verdict{state: ApCurrent}
	if expires != "" && expires <= e.now {
		v.mark(ApExpired, "expired", "expired")
	}
	if len(deps) == 0 {
		switch {
		case v.state == ApExpired:
			return v
		case kind == "decision" && expires != "":
			return assessed(ApDurable, "decision_with_expiry", "decision without dependencies, bounded by its expiry")
		case kind == "decision":
			return assessed(ApUnchecked, "decision_unchecked", "decision without dependencies or expiry; not validated")
		}
		return assessed(ApUnchecked, "no_dependencies", "no dependencies declared; not validated")
	}
	root := e.root(worktree)
	for _, d := range deps {
		e.dep(&v, root, d)
	}
	return v
}

type sourceKey struct {
	id, project, worktree string
	depth                 int
}

func (e *evaluator) forWorktree(s Scope, project, worktree, kind, expires string, deps []contract.Ref) verdict {
	v := e.claim(kind, worktree, expires, deps)
	if worktree == s.Worktree {
		return v
	}
	for _, dep := range deps {
		if dep.Kind == "environment" {
			continue
		}
		if project != s.ProjectID {
			v.mark(ApUnknown, "foreign_worktree", "source belongs to a different project; target applicability is unknown")
			break
		}
		target := verdict{state: ApCurrent}
		e.dep(&target, s.Root, dep)
		v.mark(target.state, target.code, "calling worktree: "+strings.Join(target.reasons, ", "))
	}
	return v
}

func (r refRow) legacyFileSupport() bool {
	return r.Role == "support" && (r.Kind == "file" || r.Kind == "ast") && !strings.HasPrefix(r.Root, contract.MeasuredPrefix)
}

// Before measured roots, even a caller-supplied digest could have counted
// as a file observation. Reuse the same check for applicability and counts.
func (e *evaluator) unconfirmedLegacySupport(worktree string, r refRow) bool {
	if !r.legacyFileSupport() || r.State != "ok" {
		return false
	}
	root := e.root(worktree)
	if root == "" {
		return true
	}
	f := e.file(root, r.Detail.Path)
	return f.err != nil || f.digest != r.Detail.SHA256
}

func (e *evaluator) effective(q querier, s Scope, cl claimRow, refs []refRow, depth int) (verdict, error) {
	v := e.forWorktree(s, cl.Project, cl.Worktree, cl.Kind, cl.Expires, depsOf(refs))
	if cl.ValidFrom > e.now {
		v.mark(ApFuture, "not_yet_valid", "declared validity has not started")
	}
	for _, r := range refs {
		if e.unconfirmedLegacySupport(cl.Worktree, r) {
			v.mark(ApUnknown, "legacy_digest_unverified", "cannot confirm a historical file digest of unknown origin")
		}
		if r.Role != "support" || r.Kind != "claim" {
			continue
		}
		if r.State == "lost" {
			if _, visible, err := inScopeClaim(e.ctx, q, s, r.Ref); err != nil {
				return verdict{}, err
			} else if !visible && r.Lost != deletedClaimSupport {
				v.mark(ApUnknown, "premise_unknown", "source claim applicability: unknown")
				continue
			}
			v.mark(ApUnknown, "support_lost", "source claim support was lost")
			continue
		}
		source, err := e.premise(q, s, cl, r.Ref, depth+1)
		if err != nil {
			return verdict{}, err
		}
		if source.state != ApCurrent && source.state != ApDurable {
			state := source.state
			if state == ApUnchecked {
				state = ApUnknown
			}
			v.mark(state, "premise_"+source.state, "source claim applicability: "+source.state)
		}
	}
	return v, nil
}

func (e *evaluator) premise(q querier, caller Scope, derivative claimRow, id string, depth int) (verdict, error) {
	target, err := e.source(q, caller, id, depth)
	if err != nil || derivative.Worktree == caller.Worktree {
		return target, err
	}
	// Only inspect the derivation context for a premise visible to the caller.
	if derivative.Project != caller.ProjectID && target.state == ApUnknown {
		return target, nil
	}
	origin := Scope{ProjectID: derivative.Project, Worktree: derivative.Worktree, Root: e.root(derivative.Worktree)}
	atOrigin, err := e.source(q, origin, id, depth)
	if err != nil {
		return verdict{}, err
	}
	if atOrigin.state != ApCurrent && atOrigin.state != ApDurable {
		if atOrigin.state == ApUnchecked {
			atOrigin.state = ApUnknown
		}
		target.mark(atOrigin.state, "derivation_"+atOrigin.state, "derivation worktree: "+atOrigin.state)
	}
	return target, nil
}

func (e *evaluator) source(q querier, s Scope, id string, depth int) (verdict, error) {
	key := sourceKey{id, s.ProjectID, s.Worktree, depth}
	if v, ok := e.sources[key]; ok {
		return v, nil
	}
	if depth > 8 || len(e.sources) >= maxSearchCandidates {
		return assessed(ApUnknown, "premise_limit", "source validation limit reached"), nil
	}
	v := assessed(ApUnknown, "premise_unavailable", "source unavailable in scope")
	e.sources[key] = v
	_, visible, err := inScopeClaim(e.ctx, q, s, id)
	if err != nil || !visible {
		return v, err
	}
	cl, err := scanClaim(q.QueryRowContext(e.ctx, `SELECT `+claimColumns+` FROM claims c WHERE c.id = ?`, id))
	if err != nil {
		return verdict{}, err
	}
	conflicts, err := conflictsOf(e.ctx, q, s, id, e.now)
	if err != nil {
		return verdict{}, err
	}
	if !active(cl.Status) || len(conflicts) > 0 {
		v = assessed(ApUnknown, "premise_inactive", "source inactive or disputed")
		e.sources[key] = v
		return v, nil
	}
	refs, err := loadRefs(e.ctx, q, id)
	if err != nil {
		return verdict{}, err
	}
	v, err = e.effective(q, s, cl, refs, depth)
	if err != nil {
		return verdict{}, err
	}
	e.sources[key] = v
	return v, nil
}

// inputs checks a verification's tested inputs against the task's worktree.
func (e *evaluator) inputs(s Scope, worktree string, in contract.VerificationInput) verdict {
	var deps []contract.Ref
	if in.Revision != "" {
		deps = append(deps, contract.Ref{Kind: "revision", Value: in.Revision})
	}
	for _, path := range slices.Sorted(maps.Keys(in.Files)) {
		sha := in.Files[path]
		deps = append(deps, contract.Ref{Kind: "file", Path: path, SHA256: sha})
	}
	if in.Epoch != "" {
		deps = append(deps, contract.Ref{Kind: "environment", Epoch: in.Epoch})
	}
	if len(deps) == 0 {
		return assessed(ApUnknown, "inputs_missing", "no tested inputs recorded")
	}
	return e.forWorktree(s, s.ProjectID, worktree, "observation", "", deps)
}
