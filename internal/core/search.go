package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

// Groups in priority order: conflicts must survive small budgets first.
var groupOrder = map[string]int{"conflict": 0, "working": 1, "lead": 2, "source": 3, "history": 4}

type claimRow struct {
	RowID, Revision                                                                                                int64
	ID, Project, Worktree, Task, Kind, Title, Body, Rationale, Status, Reason, Origin, Lineage, Transform, Created string
	EventTime, Validated, Expires, SupersededBy, ValidFrom, ReviewDueAt                                            string
}

const claimColumns = `c.rowid, c.revision, c.id, c.project_id, coalesce(c.worktree_id, ''), coalesce(c.task_id, ''), c.kind, c.title, c.body,
	c.rationale, c.status, c.status_reason, c.origin, c.lineage, c.transform, c.created_at, coalesce(c.event_time, ''),
	coalesce(c.validated_at, ''), coalesce(c.expires_at, ''), coalesce(c.superseded_by, ''),coalesce(c.valid_from,''),coalesce(c.review_due_at,'')`

func scanClaim(rows interface{ Scan(...any) error }) (claimRow, error) {
	var r claimRow
	err := rows.Scan(&r.RowID, &r.Revision, &r.ID, &r.Project, &r.Worktree, &r.Task, &r.Kind, &r.Title, &r.Body, &r.Rationale, &r.Status,
		&r.Reason, &r.Origin, &r.Lineage, &r.Transform, &r.Created, &r.EventTime, &r.Validated, &r.Expires, &r.SupersededBy, &r.ValidFrom, &r.ReviewDueAt)
	if err == nil {
		err = contract.StoredValidity(r.ValidFrom, r.Expires, r.ReviewDueAt)
	}
	return r, err
}

type refRow struct {
	Role, Kind, Ref, Root, State, Lost string
	Detail                             contract.Ref
}

// asserted reports file support with a digest that the service did not measure
// itself. It always measures JSON fields and SIM results.
func (r refRow) asserted() bool {
	return r.Role == "support" && (r.Kind == "file" || r.Kind == "ast") && !strings.HasPrefix(r.Root, contract.MeasuredPrefix)
}

// Keep the original SIM key for lookups, even when its displayed ID is hidden.
func (r refRow) displayRef() string {
	if r.Kind == "attempt" {
		return r.Detail.Ref
	}
	return r.Ref
}

// storedRef is the response projection, separate from the capture input.
type storedRef struct {
	contract.Ref
	EvidenceWorktree string `json:"evidence_worktree,omitempty"`
}

func (r refRow) stored(ctx context.Context, q querier, owner string, shared bool) (storedRef, error) {
	out := storedRef{Ref: r.Detail}
	if shared && r.Kind == "json_field" {
		out.Value = ""
	}
	if !shared && r.Kind == "attempt" {
		problem, attempt, _ := strings.Cut(r.Ref, "/")
		err := q.QueryRowContext(ctx, `SELECT evidence_worktree FROM sim_attempts
			WHERE project_id = ? AND problem = ? AND attempt = ?`, owner, problem, attempt).Scan(&out.EvidenceWorktree)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return out, err
		}
	}
	return out, nil
}

const deletedClaimSupport = "source claim deleted"

func privateSupport(kind string) bool {
	switch kind {
	case "checkpoint", "attempt", "event", "turn":
		return true
	}
	return false
}

// projectRefs omits hidden premises and preserves the deletion reason without
// the lost premise's ID or details.
func projectRefs(ctx context.Context, q querier, s Scope, refs []refRow, shared bool) ([]refRow, error) {
	var out []refRow
	for _, r := range refs {
		if shared && privateSupport(r.Kind) {
			continue
		}
		if r.State == "lost" && r.Lost == "source deleted" {
			out = append(out, refRow{Role: r.Role, Kind: r.Kind, State: r.State, Lost: r.Lost})
			continue
		}
		if r.Kind == "claim" {
			_, visible, err := inScopeClaim(ctx, q, s, r.Ref)
			if err != nil {
				return nil, err
			}
			if !visible {
				if r.State == "lost" && r.Lost == deletedClaimSupport {
					out = append(out, refRow{Role: r.Role, Kind: r.Kind, State: r.State, Lost: r.Lost})
				}
				continue
			}
		}
		if err := visibleFields(ctx, q, s, &r.Lost, &r.Detail.Locator, &r.Detail.Ref, &r.Detail.Digest); err != nil {
			return nil, err
		}
		if r.Kind == "attempt" {
			if err := visibleFields(ctx, q, s, &r.Detail.Path); err != nil {
				return nil, err
			}
		}
		if r.Kind == "external" || r.Kind == "check" {
			r.Ref = r.Detail.Ref + r.Detail.Locator
		}
		out = append(out, r)
	}
	return out, nil
}

func filterDecisions(ctx context.Context, q querier, s Scope, cp *contract.Checkpoint) error {
	visible := cp.Decisions[:0]
	for _, id := range cp.Decisions {
		_, ok, err := inScopeClaim(ctx, q, s, id)
		if err != nil {
			return err
		}
		if ok {
			visible = append(visible, id)
		}
	}
	cp.Decisions = visible
	return nil
}

// projectCheckpoint filters only the decoded response, not the stored history.
func projectCheckpoint(ctx context.Context, q querier, s Scope, cp *contract.Checkpoint) error {
	for _, ref := range cp.WorkingSet.References() {
		if ref.ClaimID != "" {
			if _, ok, err := inScopeClaim(ctx, q, s, ref.ClaimID); err != nil {
				return err
			} else if !ok {
				cp.WorkingSet = nil
				break
			}
		}
	}
	if err := filterDecisions(ctx, q, s, cp); err != nil {
		return err
	}
	for _, list := range [][]string{cp.Constraints, cp.Remaining, cp.Completed, cp.Blockers} {
		for i, text := range list {
			v, err := visibleText(ctx, q, s, text)
			if err != nil {
				return err
			}
			list[i] = v
		}
	}
	fields := []*string{&cp.Objective, &cp.NextAction}
	for i := range cp.Verification {
		v := &cp.Verification[i]
		fields = append(fields, &v.Check, &v.At, &v.Inputs.Epoch, &v.Inputs.Revision)
		for path, digest := range v.Inputs.Files {
			visiblePath, err := visibleText(ctx, q, s, path)
			if err != nil {
				return err
			}
			visibleDigest, err := visibleText(ctx, q, s, digest)
			if err != nil {
				return err
			}
			if visiblePath != path || visibleDigest != digest {
				// A withheld input must not yield a successful partial check.
				delete(v.Inputs.Files, path)
				v.Inputs.Files["[unavailable]"] = ""
			}
		}
	}
	return visibleFields(ctx, q, s, fields...)
}

func depsOf(refs []refRow) []contract.Ref {
	var deps []contract.Ref
	for _, r := range refs {
		if r.Role == "depends" {
			deps = append(deps, r.Detail)
		}
	}
	return deps
}

type ranked struct {
	item         contract.Item
	group        string
	score        float64
	hits         int
	created      string
	duplicateKey string
	unknown      bool
	identifier   bool
	incidental   bool
	referenced   bool
	match        matchLevel
	shared       bool
}

func preview(s string) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	return contract.Truncate(s, contract.PreviewBytes)
}

func originLabel(origin string) (label, author string) {
	var o map[string]string
	if json.Unmarshal([]byte(origin), &o) != nil {
		return "unknown", ""
	}
	label = o["role"]
	if o["harness"] != "" {
		label += ":" + o["harness"]
	}
	if o["session"] != "" {
		label += " " + o["session"]
	}
	return label, o["author"]
}

// Search runs scoped, deterministic lexical retrieval. Scope is applied in
// SQL before ranking, previews, counts and pagination; FTS5 is used only as a
// membership filter, so ranking never uses statistics from other projects.
func (c *Core) Search(ctx context.Context, caller Caller, req contract.SearchRequest) (*contract.SearchResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	switch req.View {
	case "":
		req.View = "working"
	case "working", "history", "all", "review":
	default:
		return nil, 0, contract.Errf(contract.CodeInvalid, "view must be working, history, all or review")
	}
	if req.Projection != "" && req.Projection != "compact" {
		return nil, 0, contract.Errf(contract.CodeInvalid, "projection must be compact or omitted")
	}
	if f := req.FileFilter; f != "" && (len(f) > 512 || !filepath.IsLocal(f) || f == "." || filepath.Clean(f) != f || strings.ContainsRune(f, 0)) {
		return nil, 0, contract.Errf(contract.CodeInvalid, "file_filter must be a clean project-relative path")
	}
	if len(req.Question) > 2048 {
		return nil, 0, contract.Errf(contract.CodeInvalid, "question must be at most 2048 UTF-8 bytes")
	}
	if req.Limit == 0 {
		req.Limit = 10
	}
	if req.Limit < 1 || req.Limit > 50 || len(req.Query) > 512 || len(req.Files) > 20 || len(req.Kinds) > 4 {
		return nil, 0, contract.Errf(contract.CodeInvalid, "limit must be 1-50; query, files and kinds are bounded")
	}
	for _, k := range req.Kinds {
		if !claimKinds[k] && k != "source" {
			return nil, 0, contract.Errf(contract.CodeInvalid, "unknown kind filter")
		}
	}
	since, err := parseTime("since", req.Since)
	if err != nil {
		return nil, 0, err
	}
	until, err := parseTime("until", req.Until)
	if err != nil {
		return nil, 0, err
	}
	// One read snapshot keeps every candidate batch and the cursor generation
	// consistent while concurrent writers continue through WAL.
	snapshot, err := c.beginScopedRead(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	defer snapshot.Rollback()
	s, ev, err := c.lookupScope(ctx, snapshot, caller)
	if err != nil {
		return nil, 0, err
	}
	res, err := c.searchLookup(ctx, snapshot, s, ev, req, budget, since, until, nil)
	if err == nil && req.Projection == "compact" {
		compactItems(res.Items)
		if res.Followup != nil {
			compactItems(res.Followup.Items)
		}
	}
	return res, budget, err
}

func compactItems(items []contract.Item) {
	for i, it := range items {
		items[i] = contract.Item{ID: it.ID, Group: it.Group, Kind: it.Kind, Status: it.Status, Revision: it.Revision, Applicability: it.Applicability, ReasonCode: it.ReasonCode, ReviewDue: it.ReviewDue, WeakMatch: it.WeakMatch, ConflictCount: len(it.ConflictsWith)}
	}
}

type contextSearch struct {
	goal          searchTerms
	checkpointIDs []string
	taskIndex     bool
}

// lookupScope prepares applicability, then resolves enrollment in the same read snapshot as the claims.
func (c *Core) lookupScope(ctx context.Context, db querier, caller Caller) (Scope, *evaluator, error) {
	ev, err := c.evaluator(ctx, db)
	if err != nil {
		return Scope{}, nil, err
	}
	s, err := c.scopeAt(ctx, db, caller)
	if err != nil {
		return Scope{}, nil, err
	}
	return s, ev, nil
}

func (c *Core) searchPage(ctx context.Context, snapshot querier, s Scope, ev *evaluator, req contract.SearchRequest, budget int, since, until string, compact *contextSearch) (*contract.SearchResult, error) {
	if req.DerivedFrom != "" {
		if _, visible, err := inScopeClaim(ctx, snapshot, s, req.DerivedFrom); err != nil {
			return nil, err
		} else if !visible {
			return nil, errRef
		}
	}
	// Any ID that the caller may not see leaves the query, so a guess tells nothing.
	var err error
	if req.Query, err = visibleText(ctx, snapshot, s, req.Query); err != nil {
		return nil, err
	}
	terms, hidden := parseTerms(req.Query), strings.Contains(req.Query, hiddenClaim)
	match := terms.match()
	if req.Query != "" && match == "" && !terms.common && !hidden {
		return nil, errNoWords
	}
	res := &contract.SearchResult{Scope: s.info(), View: req.View, Items: []contract.Item{}, Complete: true,
		Notice: Notice, Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}}
	// A selected task, session, file or derivation already defines relevance.
	selected := req.TaskID != "" || req.SessionID != "" || req.FileFilter != "" || req.DerivedFrom != ""
	// A hidden ID is a topic that no claim can match.
	nothing := req.Query != "" && match == "" && (!selected || hidden)

	wantKind := func(k string) bool {
		if len(req.Kinds) == 0 {
			return true
		}
		for _, w := range req.Kinds {
			if w == k {
				return true
			}
		}
		return false
	}
	var all []*ranked
	supportMemo := map[string][]string{}
	rankNow := ev.at
	var checkpointIDs []string
	candidates, main := terms, terms
	if compact != nil {
		checkpointIDs = compact.checkpointIDs
		// The whole objective ranks the claims that its shorter query selects.
		if len(compact.goal.list) > 0 {
			terms = compact.goal
		}
		if compact.taskIndex {
			match, candidates = "", searchTerms{}
		}
	}
	if match == "" || selected || req.View == "all" || req.View == "review" {
		terms.need = 0
	}
	collect := func(batch []claimRow) error {
		ids := make([]string, len(batch))
		for i, cl := range batch {
			ids[i] = cl.ID
		}
		evidence, err := batchEvidence(ctx, snapshot, s, ids, ev.now)
		if err != nil {
			return err
		}
		// Keep the large results in stable storage. Only their pointers
		// move when the sort order changes or the slice grows.
		all = slices.Grow(all, len(batch))
		for _, cl := range batch {
			r, err := c.rankClaim(ctx, snapshot, ev, s, cl, evidence[cl.ID], req, terms, supportMemo, rankNow, compact != nil)
			if err != nil {
				return err
			}
			if match != "" && r.hits == 0 {
				continue
			}
			if compact == nil || r.group == "working" || r.group == "conflict" || (r.group == "history" && req.View == "history") {
				all = append(all, &r)
			} else if r.hits > 0 && (!r.item.WeakMatch || r.identifier && len(compact.goal.list) == 0) &&
				cl.Project == s.ProjectID && needsReview(cl.Status, r.item.Applicability) {
				// Explicit queries treat a body identifier as precise even
				// after a change. Objectives still weigh the entire goal.
				// A selected task also ranks claims that only share words with the objective.
				if err := visibleFields(ctx, snapshot, s, &cl.Title, &cl.Body, &cl.Rationale); err != nil {
					return err
				}
				if _, hits := main.hits(cl.Title, cl.Body, cl.Rationale); hits > 0 {
					res.Omitted.Stale++
				}
			}
		}
		return nil
	}
	if !nothing {
		if err := walkClaimBatches(ctx, snapshot, s, req, candidates, since, until, collect, checkpointIDs...); err != nil {
			return nil, err
		}
	}
	if compact == nil && req.FileFilter == "" && match != "" && wantKind("source") && req.View != "history" && req.View != "review" && req.DerivedFrom == "" {
		turns, err := turnCandidates(ctx, snapshot, s, req, terms, since, until)
		if err != nil {
			return nil, err
		}
		if len(all)+len(turns) > maxSearchCandidates {
			return nil, errSearchTooBroad
		}
		for i := range turns {
			all = append(all, &turns[i])
		}
	}

	// Conflicts take priority even under a small response budget.
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if groupOrder[a.group] != groupOrder[b.group] {
			return groupOrder[a.group] < groupOrder[b.group]
		}
		if a.item.WeakMatch != b.item.WeakMatch {
			return b.item.WeakMatch
		}
		if a.shared != b.shared {
			return b.shared
		}
		if a.score != b.score {
			return a.score > b.score
		}
		if a.created != b.created {
			return a.created > b.created
		}
		return a.item.ID < b.item.ID
	})
	seenStatements := map[string]int{}
	// Filtering only writes to the current or an earlier slot.
	visible := all[:0]
	for _, r := range all {
		if req.View == "review" && ((r.group == "working" && !r.item.ReviewDue) || r.item.Status == "invalidated" || r.item.Status == "superseded") {
			continue
		}

		switch r.group {
		case "history":
			if r.item.Status == "superseded" || r.item.Status == "invalidated" {
				if req.View == "working" {
					res.Omitted.Replaced++
					continue
				}
			} else if req.View == "working" {
				res.Omitted.Stale++
				continue
			}
		case "working", "lead", "source":
			if req.View == "history" {
				continue
			}
		}
		if r.duplicateKey != "" && req.View != "review" {
			if idx, dup := seenStatements[r.duplicateKey]; dup {
				res.Omitted.Duplicates++
				visible[idx].item.Reasons = appendOnce(visible[idx].item.Reasons, "duplicate statement with the same evidence")
				continue
			}
			seenStatements[r.duplicateKey] = len(visible)
		}
		visible = append(visible, r)
	}
	shown := len(visible)
	if compact != nil && !selected && req.View == "working" && len(terms.list) > 1 {
		// A lone body word can be the only lead in a natural-language
		// question. Prefer a named identifier or a stronger match, including
		// the stale signal, over an incidental word elsewhere.
		focused := res.Omitted.Stale > 0 || terms.hasIdentifier ||
			slices.ContainsFunc(visible, func(r *ranked) bool { return !r.shared && !r.item.WeakMatch })
		named := terms.hasIdentifier && slices.ContainsFunc(visible, func(r *ranked) bool {
			return !r.shared && r.identifier && r.group == "working"
		})
		visible = slices.DeleteFunc(visible, func(r *ranked) bool {
			if r.group != "working" || r.referenced || r.identifier {
				return false
			}
			return named && r.hits == 1 || r.item.WeakMatch && (focused || r.incidental)
		})
	}
	visible = relevantMatches(visible)
	res.Omitted.Weak = shown - len(visible)
	if compact != nil {
		for _, r := range visible[:min(len(visible), req.Limit)] {
			res.Items = append(res.Items, r.item)
		}
		res.Complete = len(visible) <= req.Limit
		return res, nameSpaces(ctx, snapshot, s, res.Items)
	}
	gen, err := c.scopeGeneration(ctx, snapshot, s)
	if err != nil {
		return nil, err
	}
	scopeKey := c.sign("scope", s.ProjectID, s.Worktree)[:16]
	norm := req
	norm.Cursor, norm.MaxBytes = "", 0
	queryKey := c.sign("query", mustJSON(norm))[:16]
	for _, r := range visible {
		switch r.group {
		case "conflict":
			res.Totals.Conflicts++
		case "working":
			res.Totals.Working++
		case "lead":
			res.Totals.Leads++
		case "source":
			res.Totals.Sources++
		case "history":
			res.Totals.History++
		}
		if r.unknown {
			res.Totals.Unknown++
		}
	}
	if err := snapshot.QueryRowContext(ctx, `SELECT count(*) FROM events e JOIN sessions x ON x.id = e.session_id
		WHERE x.project_id = ? AND e.project_id IS NULL`, s.ProjectID).Scan(&res.Omitted.Unattributed); err != nil {
		return nil, err
	}
	// Files, environment epochs and expiry can change eligibility or ordering
	// without writing the database. Bind offset cursors to the evaluated order
	// as well as the persisted generation so such changes cannot skip records.
	visibleIDs := make([]string, len(visible))
	for i, r := range visible {
		visibleIDs[i] = r.item.ID
	}
	gen = c.sign("results", gen, strings.Join(visibleIDs, "\x00"))
	offset := 0
	if req.Cursor != "" {
		if offset, err = c.decodeCursor(req.Cursor, gen, scopeKey, queryKey); err != nil {
			return nil, err
		}
	}
	if offset > len(visible) {
		return nil, errCursor
	}
	end := offset + req.Limit
	if end > len(visible) {
		end = len(visible)
	}
	for _, r := range visible[offset:end] {
		res.Items = append(res.Items, r.item)
	}
	if err := nameSpaces(ctx, snapshot, s, res.Items); err != nil {
		return nil, err
	}
	res.Omitted.Page = len(visible) - (end - offset)
	res.Start = offset
	res.Cursor = func(next int) string { return c.encodeCursor(next, gen, scopeKey, queryKey) }
	if end < len(visible) {
		res.Complete = false
		res.NextCursor = res.Cursor(end)
	}
	return res, nil
}

// relevantMatches keeps weaker matches only when no better one exists, and both
// sides of a conflict when either one answers the query. A shared claim must
// match at least as well as the project's own claims and never hides them.
func relevantMatches(all []*ranked) []*ranked {
	own, shared := matchWord, matchWord
	full := true
	for _, r := range all {
		full = full && r.match == matchFull
		if r.shared {
			shared = min(shared, r.match)
		} else {
			own = min(own, r.match)
		}
	}
	if full {
		return all
	}
	shared = min(shared, own)
	keep := map[string]bool{}
	for _, r := range all {
		if r.match <= shared || r.match <= own && !r.shared {
			for _, id := range append(r.item.ConflictsWith, r.item.ID) {
				keep[id] = true
			}
		}
	}
	return slices.DeleteFunc(all, func(r *ranked) bool { return !keep[r.item.ID] })
}

// sharedFrom names the space that makes a foreign claim visible.
func sharedFrom(ctx context.Context, q querier, s Scope, id string) (string, error) {
	var space string
	err := q.QueryRowContext(ctx, `SELECT coalesce(max(space), '') FROM grants WHERE claim_id = ? AND project_id = ?`, id, s.ProjectID).Scan(&space)
	if err != nil || space == "" {
		return "another project", err
	}
	return "space " + space, nil
}

func nameSpaces(ctx context.Context, q querier, s Scope, items []contract.Item) error {
	for i := range items {
		if p := &items[i].Provenance; p.SharedFrom != "" {
			from, err := sharedFrom(ctx, q, s, items[i].ID)
			if err != nil {
				return err
			}
			p.SharedFrom = "shared claim from " + from
		}
	}
	return nil
}

func appendOnce(list []string, s string) []string {
	for _, v := range list {
		if v == s {
			return list
		}
	}
	return append(list, s)
}

// conflictsOf lists unresolved contradictions with other active, visible claims.
func conflictsOf(ctx context.Context, q querier, s Scope, id, now string) ([]string, error) {
	return texts(ctx, q, `SELECT c.id FROM links l JOIN claims c ON c.id = CASE WHEN l.from_id = ? THEN l.to_id ELSE l.from_id END
		WHERE l.relation = 'contradicts' AND (l.from_id = ? OR l.to_id = ?) AND `+activeConflictSQL+`
		AND `+visibleClaimSQL+` ORDER BY c.id`, id, id, id, now, now, s.ProjectID, s.ProjectID)
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// Read returns full records for up to 20 IDs. Each ID is re-checked against
// the caller's current scope; foreign and unknown IDs are indistinguishable.
func (c *Core) Read(ctx context.Context, caller Caller, req contract.ReadRequest) (*contract.ReadResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	if req.Chunked && len(req.IDs) != 1 || !req.Chunked && req.Cursor != "" {
		return nil, 0, contract.Errf(contract.CodeInvalid, "chunked reads require one ID and read cursors require chunked mode")
	}
	if len(req.IDs) == 0 || len(req.IDs) > 20 {
		return nil, 0, contract.Errf(contract.CodeInvalid, "read between 1 and 20 ids")
	}
	db, err := c.beginScopedRead(ctx, caller)
	if err != nil {
		return nil, 0, err
	}
	defer db.Rollback()
	s, err := c.scopeAt(ctx, db, caller)
	if err != nil {
		return nil, 0, err
	}
	ev, err := c.evaluator(ctx, db)
	if err != nil {
		return nil, 0, err
	}
	res := &contract.ReadResult{Records: []contract.Record{}, Missing: []string{}, Complete: true, Notice: Notice,
		Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}}
	for _, id := range req.IDs {
		rec, ok, err := c.readOne(ctx, db, ev, s, id)
		if err != nil {
			return nil, 0, err
		}
		if !ok {
			res.Missing = append(res.Missing, id)
			continue
		}
		res.Records = append(res.Records, rec)
	}
	if req.Chunked && len(res.Records) == 1 {
		if err := c.recordChunk(ctx, db, s, req.Cursor, res); err != nil {
			return nil, 0, err
		}
	} else if req.Cursor != "" {
		return nil, 0, errCursor
	}
	return res, budget, nil
}

func (c *Core) readOne(ctx context.Context, db querier, ev *evaluator, s Scope, id string) (contract.Record, bool, error) {
	if len(id) > 64 {
		return contract.Record{}, false, nil
	}
	switch {
	case strings.HasPrefix(id, "clm_"):
		if _, ok, err := inScopeClaim(ctx, db, s, id); err != nil || !ok {
			return contract.Record{}, false, err
		}
		cl, err := scanClaim(db.QueryRowContext(ctx, `SELECT `+claimColumns+` FROM claims c WHERE c.id = ?`, id))
		if err != nil {
			return contract.Record{}, false, err
		}
		refs, err := loadRefs(ctx, db, id)
		if err != nil {
			return contract.Record{}, false, err
		}
		v, err := ev.effective(db, s, cl, refs, 0)
		if err != nil {
			return contract.Record{}, false, err
		}
		conflicts, err := conflictsOf(ctx, db, s, id, ev.now)
		if err != nil {
			return contract.Record{}, false, err
		}
		roots, err := claimSupportRoots(ctx, db, s.ProjectID, id, 0, map[string][]string{})
		if err != nil {
			return contract.Record{}, false, err
		}
		refs, err = projectRefs(ctx, db, s, refs, cl.Project != s.ProjectID)
		if err != nil {
			return contract.Record{}, false, err
		}
		type refOut struct {
			Role   string    `json:"role"`
			Kind   string    `json:"kind"`
			Ref    string    `json:"ref"`
			State  string    `json:"state"`
			Lost   string    `json:"lost_reason,omitempty"`
			Detail storedRef `json:"detail"`
		}
		var outRefs []refOut
		for _, r := range refs {
			detail, err := r.stored(ctx, db, cl.Project, cl.Project != s.ProjectID)
			if err != nil {
				return contract.Record{}, false, err
			}
			outRefs = append(outRefs, refOut{r.Role, r.Kind, r.displayRef(), r.State, r.Lost, detail})
		}
		var alternatives, consequences string
		if err := db.QueryRowContext(ctx, `SELECT alternatives,consequences FROM claims WHERE id = ?`, id).Scan(&alternatives, &consequences); err != nil {
			return contract.Record{}, false, err
		}
		alts, err := contract.StoredList(alternatives)
		if err != nil {
			return contract.Record{}, false, err
		}
		effects, err := contract.StoredList(consequences)
		if err != nil {
			return contract.Record{}, false, err
		}
		if err := projectClaim(ctx, db, s, &cl); err != nil {
			return contract.Record{}, false, err
		}
		for _, list := range [][]string{alts, effects} {
			for i, text := range list {
				list[i], err = visibleText(ctx, db, s, text)
				if err != nil {
					return contract.Record{}, false, err
				}
			}
		}
		origin, author := originLabel(cl.Origin)
		data := withoutEmpty(map[string]any{"kind": cl.Kind, "title": cl.Title, "body": cl.Body, "rationale": cl.Rationale,
			"alternatives": alts, "consequences": effects, "task_id": cl.Task, "status_reason": cl.Reason, "replaced_by": cl.SupersededBy,
			"conflicts_with": conflicts, "refs": outRefs, "independent_support": len(roots), "derivation": cl.Transform,
			"provenance": withoutEmpty(map[string]any{"origin": origin, "author": author, "created_at": contract.Seconds(cl.Created),
				"event_time": contract.Seconds(cl.EventTime), "validated_at": contract.Seconds(cl.Validated), "expires_at": cl.Expires, "valid_from": cl.ValidFrom, "review_due_at": cl.ReviewDueAt})})
		if cl.ReviewDueAt != "" && cl.ReviewDueAt <= ev.now {
			data["review_due"] = true
		}
		if cl.Project != s.ProjectID {
			if data["shared_from"], err = sharedFrom(ctx, db, s, id); err != nil {
				return contract.Record{}, false, err
			}
		} else if cl.Worktree != s.Worktree {
			data["source_worktree"] = cl.Worktree
		}
		return contract.Record{ID: id, Revision: cl.Revision, Type: "claim", Data: raw(data), Status: cl.Status, Applicability: v.state,
			ReasonCode: v.code, Reasons: firstN(v.reasons, 8)}, true, nil
	case strings.HasPrefix(id, "tsk_"):
		t, ok, err := c.loadTask(ctx, db, s, id)
		if err != nil || !ok {
			return contract.Record{}, false, err
		}
		cp, err := latestCheckpoint(ctx, db, id)
		if err != nil {
			return contract.Record{}, false, err
		}
		if err := projectCheckpoint(ctx, db, s, cp); err != nil {
			return contract.Record{}, false, err
		}
		var children int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM checkpoints WHERE task_id = ? AND accepted = 0`, id).Scan(&children); err != nil {
			return contract.Record{}, false, err
		}
		return contract.Record{ID: id, Type: "task", Data: raw(map[string]any{"task": t, "checkpoint": cp,
			"unaccepted_child_conclusions": children}), Status: t.State}, true, nil
	case strings.HasPrefix(id, "ckp_"):
		var body, origin, created, task, project string
		var accepted bool
		var revision int64
		err := db.QueryRowContext(ctx, `SELECT k.body, k.origin, k.created_at, k.task_id, t.project_id, k.accepted, k.revision
			FROM checkpoints k JOIN tasks t ON t.id = k.task_id WHERE k.id = ?`, id).Scan(&body, &origin, &created, &task, &project, &accepted, &revision)
		if errors.Is(err, sql.ErrNoRows) || err == nil && project != s.ProjectID {
			return contract.Record{}, false, nil
		}
		if err != nil {
			return contract.Record{}, false, err
		}
		cp, err := contract.StoredCheckpoint(body)
		if err != nil {
			return contract.Record{}, false, err
		}
		if err := projectCheckpoint(ctx, db, s, &cp); err != nil {
			return contract.Record{}, false, err
		}
		label, author := originLabel(origin)
		data := map[string]any{"task_id": task, "revision": revision, "accepted": accepted, "origin": label, "created_at": created, "checkpoint": cp}
		if author != "" {
			data["author"] = author
		}
		return contract.Record{ID: id, Type: "checkpoint", Data: raw(data)}, true, nil
	case strings.HasPrefix(id, "evt_"):
		var e struct {
			Session, Kind, Ingested, Source, Digest, Adapter, Flags, Tool, Outcome, Text, Invalid, Basis string
			Time                                                                                         sql.NullString
			Seq                                                                                          sql.NullInt64
		}
		err := db.QueryRowContext(ctx, `SELECT session_id, kind, event_time, seq, ingested_at, source, source_digest, adapter_version,
			flags, tool_name, outcome, text, invalid, id_basis FROM events WHERE id = ? AND project_id = ?`, id, s.ProjectID).
			Scan(&e.Session, &e.Kind, &e.Time, &e.Seq, &e.Ingested, &e.Source, &e.Digest, &e.Adapter, &e.Flags, &e.Tool, &e.Outcome,
				&e.Text, &e.Invalid, &e.Basis)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Record{}, false, nil
		}
		if err != nil {
			return contract.Record{}, false, err
		}
		if _, err := contract.DecodeStoredObject[map[string]json.RawMessage](e.Flags); err != nil {
			return contract.Record{}, false, err
		}
		if err := visibleFields(ctx, db, s, &e.Text, &e.Invalid, &e.Outcome, &e.Flags); err != nil {
			return contract.Record{}, false, err
		}
		data := map[string]any{"envelope": contract.EventEnvelope, "session": e.Session, "kind": e.Kind,
			"event_time": nullable(e.Time), "seq": e.Seq.Int64, "seq_known": e.Seq.Valid, "ingested_at": e.Ingested,
			"source": e.Source, "source_digest": e.Digest, "adapter_version": e.Adapter, "flags": json.RawMessage(e.Flags),
			"tool": e.Tool, "outcome": e.Outcome, "text": e.Text, "invalidated": e.Invalid, "id_basis": e.Basis}
		return contract.Record{ID: id, Type: "event", Data: raw(data), Status: "observed", Applicability: "historical"}, true, nil
	case strings.HasPrefix(id, "trn_"):
		var session, text, digest, invalid string
		var at, prev, next sql.NullString
		var truncated bool
		err := db.QueryRowContext(ctx, `SELECT session_id, text, digest, invalid, event_time, prev_id, next_id, truncated
			FROM turns WHERE id = ? AND project_id = ?`, id, s.ProjectID).Scan(&session, &text, &digest, &invalid, &at, &prev, &next, &truncated)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Record{}, false, nil
		}
		if err != nil {
			return contract.Record{}, false, err
		}
		if err := visibleFields(ctx, db, s, &text, &invalid); err != nil {
			return contract.Record{}, false, err
		}
		return contract.Record{ID: id, Type: "turn", Data: raw(map[string]any{"session": session, "text": text, "digest": digest,
			"truncated": truncated, "invalidated": invalid, "event_time": nullable(at), "previous": nullable(prev), "next": nullable(next)}),
			Status: "observed", Applicability: "historical"}, true, nil
	case strings.HasPrefix(id, "ses_"):
		var harness, native, boundaries, first, last string
		var parent sql.NullString
		var events, unattributed int
		err := db.QueryRowContext(ctx, `SELECT harness, native_id, parent_id, boundaries, first_seen, last_seen,
			(SELECT count(*) FROM events WHERE session_id = s.id), (SELECT count(*) FROM events WHERE session_id = s.id AND project_id IS NULL)
			FROM sessions s WHERE id = ? AND project_id = ?`, id, s.ProjectID).Scan(&harness, &native, &parent, &boundaries, &first, &last, &events, &unattributed)
		if errors.Is(err, sql.ErrNoRows) {
			return contract.Record{}, false, nil
		}
		if err != nil {
			return contract.Record{}, false, err
		}
		if _, err := contract.DecodeStoredObject[map[string]json.RawMessage](boundaries); err != nil {
			return contract.Record{}, false, err
		}
		if err := visibleFields(ctx, db, s, &boundaries); err != nil {
			return contract.Record{}, false, err
		}
		return contract.Record{ID: id, Type: "session", Data: raw(map[string]any{"harness": harness, "native_id": native,
			"parent": nullable(parent), "boundaries": json.RawMessage(boundaries), "first_seen": first, "last_seen": last,
			"events": events, "unattributed_events": unattributed,
			"completion": "a session ending is not evidence that its task was accepted"})}, true, nil
	}
	return contract.Record{}, false, nil
}

// withoutEmpty drops absent values, so a record lists only what it holds.
func withoutEmpty(m map[string]any) map[string]any {
	for k, v := range m {
		switch x := v.(type) {
		case nil:
			delete(m, k)
		case string:
			if x == "" {
				delete(m, k)
			}
		case []string:
			if len(x) == 0 {
				delete(m, k)
			}
		}
	}
	return m
}

func raw(v any) json.RawMessage {
	b, _ := contract.Marshal(v)
	return b
}

func nullable(s sql.NullString) any {
	if s.Valid {
		return s.String
	}
	return nil
}

// scopeGeneration identifies the state visible to a scope: the policy
// generation, the project's own generation and those of projects that share
// claims into it. Changes elsewhere leave it, and its cursors, unchanged.
func (c *Core) scopeGeneration(ctx context.Context, q querier, s Scope) (string, error) {
	return c.scopeVersion(ctx, q, s, true)
}

// A bounded change feed accepts subsequent writes to the calling project.
// A foreign project has no local sequence, so its changes require resync.
func (c *Core) scopeVersion(ctx context.Context, q querier, s Scope, includeOwn bool) (string, error) {
	policyGen, err := store.Generation(ctx, q)
	if err != nil {
		return "", err
	}
	epoch, err := store.RestoreEpoch(ctx, q)
	if err != nil {
		return "", err
	}
	parts := []string{epoch, strconv.Itoa(int(policyGen))}
	if includeOwn {
		own, err := store.ProjectGeneration(ctx, q, s.ProjectID)
		if err != nil {
			return "", err
		}
		parts = append(parts, strconv.Itoa(int(own)))
	}
	for row := range eachRow(ctx, q, `SELECT DISTINCT c.project_id FROM grants g JOIN claims c ON c.id = g.claim_id
		WHERE g.project_id = ? ORDER BY c.project_id`, s.ProjectID) {
		var p string
		if err := row.Scan(&p); err != nil {
			return "", err
		}
		g, err := store.ProjectGeneration(ctx, q, p)
		if err != nil {
			return "", err
		}
		parts = append(parts, p+"="+strconv.Itoa(int(g)))
	}
	return strings.Join(parts, ":"), nil
}
