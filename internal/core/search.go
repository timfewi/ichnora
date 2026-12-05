package core

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"regexp"
	"slices"
	"sort"
	"strings"
	"unicode/utf8"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

// Groups in priority order: conflicts must survive small budgets first.
var groupOrder = map[string]int{"conflict": 0, "working": 1, "lead": 2, "source": 3, "history": 4}

type claimRow struct {
	RowID                                                                                                          int64
	ID, Project, Worktree, Task, Kind, Title, Body, Rationale, Status, Reason, Origin, Lineage, Transform, Created string
	EventTime, Validated, Expires, SupersededBy                                                                    string
}

const claimColumns = `c.rowid, c.id, c.project_id, coalesce(c.worktree_id, ''), coalesce(c.task_id, ''), c.kind, c.title, c.body,
	c.rationale, c.status, c.status_reason, c.origin, c.lineage, c.transform, c.created_at, coalesce(c.event_time, ''),
	coalesce(c.validated_at, ''), coalesce(c.expires_at, ''), coalesce(c.superseded_by, '')`

func scanClaim(rows interface{ Scan(...any) error }) (claimRow, error) {
	var r claimRow
	err := rows.Scan(&r.RowID, &r.ID, &r.Project, &r.Worktree, &r.Task, &r.Kind, &r.Title, &r.Body, &r.Rationale, &r.Status,
		&r.Reason, &r.Origin, &r.Lineage, &r.Transform, &r.Created, &r.EventTime, &r.Validated, &r.Expires, &r.SupersededBy)
	return r, err
}

type refRow struct {
	Role, Kind, Ref, Root, State, Lost string
	Detail                             contract.Ref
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

func loadRefs(ctx context.Context, q querier, id string) ([]refRow, error) {
	rows, err := q.QueryContext(ctx, `SELECT role, kind, ref, detail, root, state, lost_reason FROM refs WHERE claim_id = ? ORDER BY role, kind, ref`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []refRow
	for rows.Next() {
		var r refRow
		var detail string
		if err := rows.Scan(&r.Role, &r.Kind, &r.Ref, &detail, &r.Root, &r.State, &r.Lost); err != nil {
			return nil, err
		}
		_ = json.Unmarshal([]byte(detail), &r.Detail)
		out = append(out, r)
	}
	return out, rows.Err()
}

const deletedClaimSupport = "source claim deleted"

// projectRefs omits hidden premises and preserves the deletion reason without
// the lost premise's ID or details.
func projectRefs(ctx context.Context, q querier, s Scope, refs []refRow) ([]refRow, error) {
	var out []refRow
	for _, r := range refs {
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
		out = append(out, r)
	}
	return out, nil
}

// projectCheckpoint filters only the decoded response, not the stored history.
func projectCheckpoint(ctx context.Context, q querier, s Scope, cp *contract.Checkpoint) error {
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

func depsOf(refs []refRow) []contract.Ref {
	var deps []contract.Ref
	for _, r := range refs {
		if r.Role == "depends" {
			deps = append(deps, r.Detail)
		}
	}
	return deps
}

var wordRE = regexp.MustCompile(`[\p{L}\p{N}_]+`)

// ftsQuery quotes each term so user input cannot inject FTS5 syntax.
func ftsQuery(q string) ([]string, string) {
	seen := map[string]bool{}
	var terms []string
	for _, w := range wordRE.FindAllString(strings.ToLower(q), 32) {
		if !seen[w] && utf8.RuneCountInString(w) <= 64 {
			seen[w] = true
			terms = append(terms, w)
		}
	}
	quoted := make([]string, len(terms))
	for i, t := range terms {
		quoted[i] = `"` + t + `"`
	}
	return terms, strings.Join(quoted, " OR ")
}

type ranked struct {
	item         contract.Item
	group        string
	score        float64
	created      string
	duplicateKey string
	unknown      bool
}

func coverage(terms []string, text string) (int, bool) {
	lower := strings.ToLower(text)
	n := 0
	for _, t := range terms {
		if strings.Contains(lower, t) {
			n++
		}
	}
	return n, n > 0
}

func preview(s string) (string, bool) {
	s = strings.Join(strings.Fields(s), " ")
	return contract.Truncate(s, contract.PreviewBytes)
}

func originLabel(origin string) string {
	var o map[string]string
	if json.Unmarshal([]byte(origin), &o) != nil {
		return "unknown"
	}
	label := o["role"]
	if o["harness"] != "" {
		label += ":" + o["harness"]
	}
	if o["session"] != "" {
		label += " " + o["session"]
	}
	return label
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
	db := c.store.Read()
	// One read snapshot keeps every candidate batch and the cursor generation
	// consistent while concurrent writers continue through WAL.
	snapshot, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer snapshot.Rollback()
	question := strings.TrimSpace(req.Question)
	req.Question = ""
	res, err := c.searchPage(ctx, snapshot, caller, req, budget, since, until)
	if err != nil || question == "" || req.Query == "" || req.View != "working" || req.Cursor != "" || !res.Complete {
		return res, budget, err
	}
	probe, ref := planRecall(question, req.Query, res.Items)
	if probe.Query == "" {
		return res, budget, nil
	}
	req.Query, req.View = probe.Query, probe.View
	probeCtx, cancel := context.WithTimeout(ctx, recallProbeTimeout)
	defer cancel()
	extra, err := c.searchPage(probeCtx, snapshot, caller, req, budget, since, until)
	if ctx.Err() != nil {
		return nil, 0, ctx.Err()
	}
	if probeCtx.Err() == context.DeadlineExceeded || errors.Is(err, errSearchTooBroad) {
		return res, budget, nil
	}
	if err != nil {
		return nil, 0, err
	}
	primaryIDs := make(map[string]bool, len(res.Items))
	for _, item := range res.Items {
		primaryIDs[item.ID] = true
	}
	extra.Items = slices.DeleteFunc(extra.Items, func(item contract.Item) bool { return primaryIDs[item.ID] })
	if len(extra.Items) > 0 {
		res.Followup = &contract.SearchFollowup{Query: req.Query, View: req.View, ReferringClaimID: ref, Items: extra.Items, Complete: extra.Complete}
	}
	return res, budget, nil
}

func (c *Core) searchPage(ctx context.Context, snapshot *sql.Tx, caller Caller, req contract.SearchRequest, budget int, since, until string) (*contract.SearchResult, error) {
	ev, err := c.evaluator(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	// Enrollment and sharing must come from the same snapshot as the data.
	s, ok, err := c.resolvePath(ctx, snapshot, caller.Cwd)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errNoScope
	}
	if req.DerivedFrom != "" {
		if _, visible, err := inScopeClaim(ctx, snapshot, s, req.DerivedFrom); err != nil {
			return nil, err
		} else if !visible {
			return nil, errRef
		}
	}
	gen, err := c.scopeGeneration(ctx, snapshot, s)
	if err != nil {
		return nil, err
	}
	scopeKey := c.sign("scope", s.ProjectID, s.Worktree)[:16]
	norm := req
	norm.Cursor, norm.MaxBytes, norm.Session = "", 0, nil
	queryKey := c.sign("query", mustJSON(norm))[:16]
	terms, match := ftsQuery(req.Query)
	if req.Query != "" && match == "" {
		return nil, contract.Errf(contract.CodeInvalid, "query must contain at least one searchable word")
	}
	res := &contract.SearchResult{Scope: s.info(), View: req.View, Items: []contract.Item{}, Complete: true,
		Notice: Notice, Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}}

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
	var all []ranked
	supportMemo := map[string][]string{}
	rankNow := c.Now()
	err = walkClaims(ctx, snapshot, s, req, match, since, until, func(cl claimRow) error {
		r, err := c.rankClaim(ctx, snapshot, ev, s, cl, req, terms, supportMemo, rankNow)
		if err != nil {
			return err
		}
		all = append(all, r)
		return nil
	})
	if err != nil {
		return nil, err
	}
	if req.Query != "" && wantKind("source") && req.View != "history" && req.View != "review" && req.DerivedFrom == "" {
		turns, err := turnCandidates(ctx, snapshot, s, req, match, since, until, terms)
		if err != nil {
			return nil, err
		}
		if len(all)+len(turns) > maxSearchCandidates {
			return nil, errSearchTooBroad
		}
		all = append(all, turns...)
	}

	// Conflicts take priority even under a small response budget.
	sort.SliceStable(all, func(i, j int) bool {
		a, b := all[i], all[j]
		if groupOrder[a.group] != groupOrder[b.group] {
			return groupOrder[a.group] < groupOrder[b.group]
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
	var visible []ranked
	for _, r := range all {
		if req.View == "review" && (r.group == "working" || r.item.Status == "invalidated" || r.item.Status == "superseded") {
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
	res.Omitted.Page = len(visible) - (end - offset)
	res.Start = offset
	res.Cursor = func(next int) string { return c.encodeCursor(next, gen, scopeKey, queryKey) }
	if end < len(visible) {
		res.Complete = false
		res.NextCursor = res.Cursor(end)
	}
	return res, nil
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
func conflictsOf(ctx context.Context, q querier, s Scope, id string) ([]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT c.id FROM links l JOIN claims c ON c.id = CASE WHEN l.from_id = ? THEN l.to_id ELSE l.from_id END
		WHERE l.relation = 'contradicts' AND (l.from_id = ? OR l.to_id = ?) AND c.status IN ('observed', 'inferred', 'disputed')
		AND `+visibleClaimSQL+` ORDER BY c.id`, id, id, id, s.ProjectID, s.ProjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var o string
		if err := rows.Scan(&o); err != nil {
			return nil, err
		}
		out = append(out, o)
	}
	return out, rows.Err()
}

func firstN(s []string, n int) []string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

func itoa(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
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
	if len(req.IDs) == 0 || len(req.IDs) > 20 {
		return nil, 0, contract.Errf(contract.CodeInvalid, "read between 1 and 20 ids")
	}
	db, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer db.Rollback()
	s, ok, err := c.resolvePath(ctx, db, caller.Cwd)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, errNoScope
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
		conflicts, err := conflictsOf(ctx, db, s, id)
		if err != nil {
			return contract.Record{}, false, err
		}
		roots, err := claimSupportRoots(ctx, db, s.ProjectID, id, 0, map[string][]string{})
		if err != nil {
			return contract.Record{}, false, err
		}
		refs, err = projectRefs(ctx, db, s, refs)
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
			outRefs = append(outRefs, refOut{r.Role, r.Kind, r.Ref, r.State, r.Lost, detail})
		}
		var alts []string
		_ = json.Unmarshal([]byte(c.claimAlternatives(ctx, db, id)), &alts)
		data := withoutEmpty(map[string]any{"kind": cl.Kind, "title": cl.Title, "body": cl.Body, "rationale": cl.Rationale,
			"alternatives": alts, "task_id": cl.Task, "status_reason": cl.Reason, "replaced_by": cl.SupersededBy,
			"conflicts_with": conflicts, "refs": outRefs, "independent_support": len(roots), "derivation": cl.Transform,
			"provenance": withoutEmpty(map[string]any{"origin": originLabel(cl.Origin), "created_at": contract.Seconds(cl.Created),
				"event_time": contract.Seconds(cl.EventTime), "validated_at": contract.Seconds(cl.Validated), "expires_at": cl.Expires})})
		if cl.Project != s.ProjectID {
			data["shared_from"] = "another project"
		} else if cl.Worktree != s.Worktree {
			data["source_worktree"] = cl.Worktree
		}
		return contract.Record{ID: id, Type: "claim", Data: raw(data), Status: cl.Status, Applicability: v.state,
			Reasons: firstN(v.reasons, 8)}, true, nil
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
		_ = db.QueryRowContext(ctx, `SELECT count(*) FROM checkpoints WHERE task_id = ? AND accepted = 0`, id).Scan(&children)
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
		var cp contract.Checkpoint
		if err := json.Unmarshal([]byte(body), &cp); err != nil {
			return contract.Record{}, false, err
		}
		if err := projectCheckpoint(ctx, db, s, &cp); err != nil {
			return contract.Record{}, false, err
		}
		return contract.Record{ID: id, Type: "checkpoint", Data: raw(map[string]any{"task_id": task, "revision": revision,
			"accepted": accepted, "origin": originLabel(origin), "created_at": created, "checkpoint": cp})}, true, nil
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
		if err != nil {
			return contract.Record{}, false, nil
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
		if err != nil {
			return contract.Record{}, false, nil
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
		if err != nil {
			return contract.Record{}, false, nil
		}
		return contract.Record{ID: id, Type: "session", Data: raw(map[string]any{"harness": harness, "native_id": native,
			"parent": nullable(parent), "boundaries": json.RawMessage(boundaries), "first_seen": first, "last_seen": last,
			"events": events, "unattributed_events": unattributed,
			"completion": "a session ending is not evidence that its task was accepted"})}, true, nil
	}
	return contract.Record{}, false, nil
}

func (c *Core) claimAlternatives(ctx context.Context, q querier, id string) string {
	var a string
	_ = q.QueryRowContext(ctx, `SELECT alternatives FROM claims WHERE id = ?`, id).Scan(&a)
	return a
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

// Evidence validates each support reference and dependency of a claim
// against current sources and returns bounded excerpts where available.
func (c *Core) Evidence(ctx context.Context, caller Caller, req contract.EvidenceRequest) (*contract.EvidenceResult, int, error) {
	if !caller.Has(contract.RoleReader) {
		return nil, 0, errForbidden
	}
	budget, err := contract.Budget(req.MaxBytes)
	if err != nil {
		return nil, 0, err
	}
	if req.ExcerptLines == 0 {
		req.ExcerptLines = 20
	}
	if req.ExcerptLines < 1 || req.ExcerptLines > 40 {
		return nil, 0, contract.Errf(contract.CodeInvalid, "excerpt_lines must be 1-40")
	}
	db, err := c.store.Read().BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, 0, err
	}
	defer db.Rollback()
	s, ok, err := c.resolvePath(ctx, db, caller.Cwd)
	if err != nil {
		return nil, 0, err
	}
	if !ok {
		return nil, 0, errNoScope
	}
	if _, ok, err := inScopeClaim(ctx, db, s, req.ID); err != nil {
		return nil, 0, err
	} else if !ok {
		return nil, 0, contract.Errf(contract.CodeNotFound, "no such claim in the caller's scope")
	}
	cl, err := scanClaim(db.QueryRowContext(ctx, `SELECT `+claimColumns+` FROM claims c WHERE c.id = ?`, req.ID))
	if err != nil {
		return nil, 0, err
	}
	refs, err := loadRefs(ctx, db, req.ID)
	if err != nil {
		return nil, 0, err
	}
	ev, err := c.evaluator(ctx, db)
	if err != nil {
		return nil, 0, err
	}
	v, err := ev.effective(db, s, cl, refs, 0)
	if err != nil {
		return nil, 0, err
	}
	res := &contract.EvidenceResult{ID: req.ID, Status: cl.Status, Applicability: v.state, Checks: []contract.SupportCheck{},
		Gaps: []string{}, Complete: true, Notice: Notice, Budget: contract.BudgetInfo{MaxBytes: budget, Unit: contract.BudgetUnit}}
	res.Reasons = firstN(v.reasons, 8)
	if cl.Project == s.ProjectID && cl.Worktree != s.Worktree {
		res.SourceWorktree = cl.Worktree
	}
	root := ev.roots[cl.Worktree]
	// Sharing a claim shares its statement and validation, not the origin
	// project's source text.
	shared := cl.Project != s.ProjectID
	if shared {
		res.Gaps = append(res.Gaps, "excerpts withheld: claim shared from another project")
	}
	projected, err := projectRefs(ctx, db, s, refs)
	if err != nil {
		return nil, 0, err
	}
	if len(projected) != len(refs) {
		res.Gaps = append(res.Gaps, "some claim support is unavailable in scope")
	}
	for _, r := range projected {
		detail, err := r.stored(ctx, db, cl.Project, shared)
		if err != nil {
			return nil, 0, err
		}
		chk := contract.SupportCheck{Role: r.Role, Kind: r.Kind, Ref: r.Ref, Stored: raw(detail), State: r.State}
		if r.State == "lost" {
			gap := r.Lost
			if r.Ref != "" {
				gap = r.Kind + " " + r.Ref + ": " + gap
			}
			res.Gaps = append(res.Gaps, gap)
		}
		switch r.Kind {
		case "attempt":
			chk.Validation = "observed attempt; historical evidence"
			if !shared {
				problem, attempt, _ := strings.Cut(r.Ref, "/")
				var prediction, outcome string
				err := db.QueryRowContext(ctx, `SELECT prediction, outcome FROM sim_attempts
					WHERE project_id = ? AND problem = ? AND attempt = ? AND observed_at != ''`, cl.Project, problem, attempt).Scan(&prediction, &outcome)
				if errors.Is(err, sql.ErrNoRows) {
					chk.Validation = "missing observed attempt"
					res.Gaps = append(res.Gaps, chk.Validation)
				} else if err != nil {
					return nil, 0, err
				} else {
					chk.Excerpt = raw(map[string]string{"prediction": prediction, "outcome": outcome})
				}
			}
		case "event", "turn":
			table := map[string]string{"event": "events", "turn": "turns"}[r.Kind]
			var text, invalid string
			err := db.QueryRowContext(ctx, `SELECT text, invalid FROM `+table+` WHERE id = ? AND project_id = ?`, r.Ref, cl.Project).Scan(&text, &invalid)
			switch {
			case err != nil:
				chk.Validation = "missing: source record deleted or expired"
				res.Gaps = append(res.Gaps, r.Kind+" "+r.Ref+": source record missing")
			case invalid != "":
				chk.Validation = "invalidated: " + invalid
			default:
				chk.Validation = "present"
				if !shared {
					ex, _ := contract.Truncate(text, 2048)
					chk.Excerpt = raw(map[string]string{"text": ex})
				}
			}
		case "claim":
			if r.State == "lost" {
				chk.Validation = r.Lost
				break
			}
			sv, err := ev.premise(db, s, cl, r.Ref, 1)
			if err != nil {
				return nil, 0, err
			}
			chk.Validation = "source applicability: " + sv.state
			if !shared && len(sv.reasons) > 0 {
				chk.Validation += " (" + sv.reasons[0] + ")"
			}
		case "file", "ast":
			c.fileEvidence(ctx, ev, root, r, req.ExcerptLines, !shared, &chk, res)
		case "json_field", "revision", "environment", "tabula":
			dv := verdict{state: ApCurrent}
			ev.dep(&dv, root, r.Detail)
			chk.Validation = dv.state + ": " + strings.Join(dv.reasons, "; ")
			if r.Kind == "tabula" {
				chk.Adapter = "tabula"
			}
		default:
			chk.Validation = "unverifiable: caller assertion"
		}
		res.Checks = append(res.Checks, chk)
	}
	if len(refs) == 0 {
		res.Gaps = append(res.Gaps, "no support or dependencies recorded")
	}
	res.GapsTotal = len(res.Gaps)
	return res, budget, nil
}

func (c *Core) fileEvidence(ctx context.Context, ev *evaluator, root string, r refRow, lines int, excerpt bool, chk *contract.SupportCheck, res *contract.EvidenceResult) {
	if root == "" {
		chk.Validation = "unknown: worktree root no longer mapped"
		return
	}
	f := ev.file(root, r.Detail.Path)
	switch {
	case f.reason != "":
		chk.Validation = "missing: " + f.reason
		res.Gaps = append(res.Gaps, "file "+r.Detail.Path+" unavailable")
		return
	case f.digest != r.Detail.SHA256:
		chk.Validation = "changed since capture"
		chk.Current = f.digest
	default:
		chk.Validation = "unchanged"
	}
	if !excerpt {
		return
	}
	// Exact excerpts come from agent-evidence with the stored digest as guard.
	start := r.Detail.Line
	if start < 1 {
		start = 1
	}
	out := c.tools.Read(ctx, root, r.Detail.Path, start, lines, 4096, r.Detail.SHA256)
	chk.Adapter = "agent-evidence:" + out.Status
	if out.Status == "ok" {
		chk.Excerpt = out.Output
	}
	if r.Kind == "ast" {
		abs, err := c.pol.Source(root, r.Detail.Path)
		if err == nil {
			a := c.tools.ASTFreshness(ctx, abs)
			chk.Adapter += "; ast-index:" + a.Status
		}
	}
}

// scopeGeneration identifies the state visible to a scope: the policy
// generation, the project's own generation and those of projects that share
// claims into it. Changes elsewhere leave it, and its cursors, unchanged.
func (c *Core) scopeGeneration(ctx context.Context, q querier, s Scope) (string, error) {
	policyGen, err := store.Generation(ctx, q)
	if err != nil {
		return "", err
	}
	parts := []string{itoa(int(policyGen)), itoa(int(store.ProjectGeneration(ctx, q, s.ProjectID)))}
	rows, err := q.QueryContext(ctx, `SELECT DISTINCT shared.project_id`+activeSharesFromSQL+` ORDER BY shared.project_id`, s.ProjectID)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return "", err
		}
		parts = append(parts, p+"="+itoa(int(store.ProjectGeneration(ctx, q, p))))
	}
	return strings.Join(parts, ":"), rows.Err()
}
