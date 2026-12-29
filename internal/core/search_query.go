package core

import (
	"context"
	"strconv"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

// candidateBatch bounds each database fetch, not the set eligible for retrieval.
// Every scoped match is visited before view filtering, ranking and pagination.
const candidateBatch = 500

// A broad request fails explicitly rather than returning a silently incomplete
// ranked set. Callers can narrow task, kind, session, terms or time range.
const maxSearchCandidates = 10000

var (
	errSearchTooBroad = contract.Errf(contract.CodeInvalid, "search exceeds 10000 matching records; narrow the query or filters")
	errNoWords        = contract.Errf(contract.CodeInvalid, "query must contain at least one searchable word")
)

func walkClaims(ctx context.Context, q querier, s Scope, req contract.SearchRequest, terms searchTerms, since, until string, visit func(claimRow) error, checkpointIDs ...string) error {
	return walkClaimBatches(ctx, q, s, req, terms, since, until, func(batch []claimRow) error {
		for _, cl := range batch {
			if err := visit(cl); err != nil {
				return err
			}
		}
		return nil
	}, checkpointIDs...)
}

func walkClaimBatches(ctx context.Context, q querier, s Scope, req contract.SearchRequest, terms searchTerms, since, until string, visit func([]claimRow) error, checkpointIDs ...string) error {
	match := terms.match()
	var where []string
	var args []any
	from := `claims c`
	if match != "" {
		from = `claims_fts JOIN claims c ON c.rowid = claims_fts.rowid`
		where = append(where, `claims_fts MATCH ?`)
		args = append(args, match)
	}
	if req.FileFilter != "" {
		// Resolve only exact local paths, even when the lexical query is
		// empty. Drive the lookup from the path index before ranking.
		where = append(where, `c.rowid IN (SELECT local.rowid FROM refs r CROSS JOIN claims local ON local.id=r.claim_id
            WHERE r.kind IN ('file','ast','json_field')
              AND CASE WHEN json_valid(r.detail) THEN json_extract(r.detail,'$.path') END=?
              AND local.project_id=?)`)
		args = append(args, req.FileFilter, s.ProjectID)
	} else {
		where = append(where, visibleClaimSQL)
		args = append(args, s.ProjectID, s.ProjectID)
	}
	if len(req.Kinds) > 0 {
		var kinds []string
		for _, kind := range req.Kinds {
			if kind != "source" {
				kinds = append(kinds, "?")
				args = append(args, kind)
			}
		}
		if len(kinds) == 0 {
			return nil
		}
		where = append(where, `c.kind IN (`+strings.Join(kinds, ",")+`)`)
	}
	if req.TaskID != "" {
		task := `(c.project_id=? AND c.task_id = ?)`
		args = append(args, s.ProjectID, req.TaskID)
		if len(checkpointIDs) > 0 {
			task = `(` + task + ` OR c.id IN (SELECT value FROM json_each(?)))`
			args = append(args, mustJSON(checkpointIDs))
		}
		where = append(where, task)
	}
	if req.DerivedFrom != "" {
		where = append(where, `c.id IN (SELECT claim_id FROM refs WHERE role = 'support' AND kind = 'claim' AND ref = ?)`)
		args = append(args, req.DerivedFrom)
	}
	if req.SessionID != "" {
		where = append(where, `c.project_id=? AND json_extract(c.origin, '$.session') = ?`)
		args = append(args, s.ProjectID, req.SessionID)
	}
	if since != "" {
		where = append(where, `coalesce(c.event_time, c.created_at) >= ?`)
		args = append(args, since)
	}
	if until != "" {
		where = append(where, `coalesce(c.event_time, c.created_at) <= ?`)
		args = append(args, until)
	}
	query := `SELECT ` + claimColumns + ` FROM ` + from + ` WHERE ` + strings.Join(where, " AND ") + ` AND c.rowid > ? ORDER BY c.rowid LIMIT ?`
	var after int64
	visited := 0
	for {
		batchArgs := append(append([]any(nil), args...), after, candidateBatch)
		rows, err := q.QueryContext(ctx, query, batchArgs...)
		if err != nil {
			return err
		}
		var batch []claimRow
		for rows.Next() {
			cl, err := scanClaim(rows)
			if err != nil {
				rows.Close()
				return err
			}
			batch = append(batch, cl)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		// Release the cursor before evaluating references on the same snapshot.
		fetched := len(batch)
		if fetched > 0 {
			after = batch[fetched-1].RowID
		}
		if match != "" {
			visible := batch[:0]
			for _, cl := range batch {
				// The index also offers longer words and hidden claim IDs. They
				// must neither select a claim nor use up the limit.
				title, body, rationale := cl.Title, cl.Body, cl.Rationale
				if err := visibleFields(ctx, q, s, &title, &body, &rationale); err != nil {
					return err
				}
				if _, hits := terms.hits(title, body, rationale); hits == 0 {
					continue
				}
				if title != cl.Title || body != cl.Body || rationale != cl.Rationale {
					if ok, err := visibleMatch(ctx, match, title, body, rationale); err != nil {
						return err
					} else if !ok {
						continue
					}
				}
				visible = append(visible, cl)
			}
			batch = visible
		}
		visited += len(batch)
		if visited > maxSearchCandidates {
			return errSearchTooBroad
		}
		if len(batch) > 0 {
			if err := visit(batch); err != nil {
				return err
			}
		}
		if fetched < candidateBatch {
			return nil
		}
	}
}

func turnCandidates(ctx context.Context, q querier, s Scope, req contract.SearchRequest, terms searchTerms, since, until string) ([]ranked, error) {
	match := terms.match()
	where := []string{`turns_fts MATCH ?`, `t.project_id = ?`, `t.invalid = ''`}
	args := []any{match, s.ProjectID}
	if req.TaskID != "" {
		where = append(where, `x.task_id = ?`)
		args = append(args, req.TaskID)
	}
	if req.SessionID != "" {
		where = append(where, `t.session_id = ?`)
		args = append(args, req.SessionID)
	}
	if since != "" {
		where = append(where, `t.event_time >= ?`)
		args = append(args, since)
	}
	if until != "" {
		where = append(where, `t.event_time <= ?`)
		args = append(args, until)
	}
	query := `SELECT t.rowid, t.id, t.session_id, t.text, t.truncated, coalesce(t.event_time, ''), t.digest,
		coalesce(t.prev_id, ''), coalesce(t.next_id, ''), x.harness FROM turns_fts JOIN turns t ON t.rowid = turns_fts.rowid
		JOIN sessions x ON x.id = t.session_id WHERE ` + strings.Join(where, " AND ") + ` AND t.rowid > ? ORDER BY t.rowid LIMIT ?`
	var out []ranked
	var after int64
	for {
		batchArgs := append(append([]any(nil), args...), after, candidateBatch)
		rows, err := q.QueryContext(ctx, query, batchArgs...)
		if err != nil {
			return nil, err
		}
		count := 0
		for rows.Next() {
			var id, session, text, at, digest, prev, next, harness string
			var truncated bool
			if err := rows.Scan(&after, &id, &session, &text, &truncated, &at, &digest, &prev, &next, &harness); err != nil {
				rows.Close()
				return nil, err
			}
			count++
			indexed := text
			if err := visibleFields(ctx, q, s, &text); err != nil {
				rows.Close()
				return nil, err
			}
			_, hits := terms.hits("", text)
			all := len(terms.list)
			if hits == 0 {
				continue
			}
			if text != indexed {
				if ok, err := visibleMatch(ctx, match, text); err != nil {
					rows.Close()
					return nil, err
				} else if !ok {
					continue
				}
			}
			if len(out) >= maxSearchCandidates {
				rows.Close()
				return nil, errSearchTooBroad
			}
			pv, trunc := preview(text)
			item := contract.Item{ID: id, Group: "source", Kind: "turn", Preview: pv, Truncated: trunc || truncated,
				Status: "observed", Applicability: "historical", Reasons: []string{"historical session record; not validated as current"},
				WeakMatch: weakMatch(hits, 0),
				Provenance: contract.Provenance{Origin: "ingest:" + harness + " " + session, CreatedAt: contract.Seconds(at),
					Support: 1, SourceDigest: digest}}
			if hits < all {
				item.Reasons = append([]string{"terms matched: " + strconv.Itoa(hits) + "/" + strconv.Itoa(all)}, item.Reasons...)
			}
			for _, nb := range []string{prev, next} {
				if nb != "" {
					item.Neighbors = append(item.Neighbors, nb)
				}
			}
			out = append(out, ranked{item: item, group: "source", score: 4 * float64(hits) / float64(all), hits: hits, match: terms.level(hits, 0), created: at})
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, err
		}
		if count < candidateBatch {
			return out, nil
		}
	}
}
