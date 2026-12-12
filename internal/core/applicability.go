package core

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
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
	c        *Core
	ctx      context.Context
	now      string
	at       time.Time
	env      *Environment
	envGap   string
	roots    map[string]string
	files    map[string]fileCheck
	heads    map[string]headCheck
	tabula   map[string]json.RawMessage
	toolUsed int
	sources  map[sourceKey]verdict
	fields   documentCache
}

type fileCheck struct {
	digest string
	reason string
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
	e := &evaluator{sources: make(map[sourceKey]verdict), c: c, ctx: ctx, at: at, now: at.Format(contract.TimeFormat), env: env, envGap: gap, roots: map[string]string{},
		files: map[string]fileCheck{}, heads: map[string]headCheck{}, tabula: map[string]json.RawMessage{}}
	rows, err := q.QueryContext(ctx, `SELECT worktree_id, path FROM roots`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var wt, path string
		if err := rows.Scan(&wt, &path); err != nil {
			return nil, err
		}
		e.roots[wt] = path
	}
	return e, rows.Err()
}

func (e *evaluator) file(root, rel string) fileCheck {
	key := root + "\x00" + rel
	if f, ok := e.files[key]; ok {
		return f
	}
	var f fileCheck
	file, err := e.c.pol.OpenSource(root, rel)
	switch {
	case err != nil:
		f.reason = "file unavailable: " + rel
	default:
		if d, err := digestFile(file); err != nil {
			f.reason = "file cannot be digested: " + rel
		} else {
			f.digest = d
		}
	}
	e.files[key] = f
	return f
}

func (e *evaluator) head(root string) headCheck {
	if h, ok := e.heads[root]; ok {
		return h
	}
	h, err := gitHead(root)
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
		case f.reason != "":
			v.mark(ApUnknown, "file_unavailable", f.reason)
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
	key := root + "\x00" + d.Path
	out, ok := e.tabula[key]
	if !ok {
		if e.toolUsed >= maxToolCalls {
			v.mark(ApUnknown, "revalidation_limit", "revalidation budget exhausted")
			return
		}
		e.toolUsed++
		res := e.c.tools.TabulaContext(e.ctx, root, []string{d.Path}, 65536)
		if res.Status != "ok" {
			v.mark(ApUnknown, "adapter_unavailable", "tabula revalidation: "+res.Status)
			e.tabula[key] = nil
			return
		}
		out = res.Output
		e.tabula[key] = out
	}
	if out == nil {
		v.mark(ApUnknown, "adapter_unavailable", "tabula revalidation unavailable")
		return
	}
	var ctx struct {
		Sections []struct {
			ID          string `json:"id"`
			Fingerprint string `json:"section_fingerprint"`
			Freshness   string `json:"freshness"`
		} `json:"sections"`
	}
	if json.Unmarshal(out, &ctx) != nil {
		v.mark(ApUnknown, "adapter_invalid", "tabula output not understood")
		return
	}
	for _, s := range ctx.Sections {
		if s.ID == d.Section && s.Fingerprint == d.Fingerprint {
			if s.Freshness != "" && s.Freshness != "current" {
				v.mark(ApStale, "section_stale", "tabula section is "+s.Freshness)
				return
			}
			v.mark(ApCurrent, "section_matched", "tabula section unchanged")
			return
		}
	}
	// No exact match: the heading was renamed, the text changed, or the
	// section is gone. Each needs revalidation before reuse.
	v.mark(ApStale, "section_changed", "tabula section renamed, changed or no longer returned")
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
	root := e.roots[worktree]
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

func (e *evaluator) effective(q querier, s Scope, cl claimRow, refs []refRow, depth int) (verdict, error) {
	v := e.forWorktree(s, cl.Project, cl.Worktree, cl.Kind, cl.Expires, depsOf(refs))
	if cl.ValidFrom > e.now {
		v.mark(ApFuture, "not_yet_valid", "declared validity has not started")
	}
	for _, r := range refs {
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
	origin := Scope{ProjectID: derivative.Project, Worktree: derivative.Worktree, Root: e.roots[derivative.Worktree]}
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

// gitHead reads HEAD without running git: it follows `.git` files of
// worktrees, symbolic refs, the common directory and packed refs.
func gitHead(root string) (string, error) {
	gitdir := filepath.Join(root, ".git")
	st, err := os.Lstat(gitdir)
	if err != nil {
		return "", err
	}
	if !st.IsDir() {
		b, err := os.ReadFile(gitdir)
		if err != nil {
			return "", err
		}
		line := strings.TrimSpace(string(b))
		if !strings.HasPrefix(line, "gitdir: ") {
			return "", errors.New("unrecognized .git file")
		}
		gitdir = strings.TrimPrefix(line, "gitdir: ")
		if !filepath.IsAbs(gitdir) {
			gitdir = filepath.Join(root, gitdir)
		}
	}
	head, err := os.ReadFile(filepath.Join(gitdir, "HEAD"))
	if err != nil {
		return "", err
	}
	h := strings.TrimSpace(string(head))
	if !strings.HasPrefix(h, "ref: ") {
		return h, nil
	}
	ref := strings.TrimPrefix(h, "ref: ")
	common := gitdir
	if b, err := os.ReadFile(filepath.Join(gitdir, "commondir")); err == nil {
		common = strings.TrimSpace(string(b))
		if !filepath.IsAbs(common) {
			common = filepath.Join(gitdir, common)
		}
	}
	for _, dir := range []string{gitdir, common} {
		if b, err := os.ReadFile(filepath.Join(dir, ref)); err == nil {
			return strings.TrimSpace(string(b)), nil
		}
	}
	packed, err := os.ReadFile(filepath.Join(common, "packed-refs"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(packed), "\n") {
		if sha, name, ok := strings.Cut(line, " "); ok && name == ref {
			return sha, nil
		}
	}
	return "", errors.New("ref not found")
}
