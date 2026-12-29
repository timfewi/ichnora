package core

import (
	"context"
	"database/sql"
	"errors"
	"regexp"
	"slices"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

// Generated identifiers can also occur in old status explanations and
// user-supplied rationale. Protect these indirect references like links.
var embeddedClaim = regexp.MustCompile(`clm_[a-f0-9]{24}`)

// hiddenClaim replaces an ID that the reader may not see. It never matches a query.
const hiddenClaim = "[unavailable]"

// claimSpans also finds IDs that share a character: an ID can end in the c that
// starts the next one.
func claimSpans(text string) [][]int {
	var spans [][]int
	for start := 0; ; {
		span := embeddedClaim.FindStringIndex(text[start:])
		if span == nil {
			return spans
		}
		spans = append(spans, []int{start + span[0], start + span[1]})
		start += span[1] - 1
	}
}

func hideSpans(text string, hidden [][]int) string {
	if len(hidden) == 0 {
		return text
	}
	var out strings.Builder
	start := 0
	for _, span := range hidden {
		if span[0] >= start {
			out.WriteString(text[start:span[0]])
			out.WriteString(hiddenClaim)
		}
		start = span[1]
	}
	out.WriteString(text[start:])
	return out.String()
}

// Use the same rule for output and matches. Erasure can remove every
// other trace of a claim, so only a current grant or ownership permits display.
// Keep the visibility cache local to this field and its read snapshot.
func hiddenClaimSpans(ctx context.Context, q querier, s Scope, text string) ([][]int, error) {
	if !strings.Contains(text, "clm_") {
		return nil, nil
	}
	spans := claimSpans(text)
	if len(spans) == 0 {
		return nil, nil
	}
	visible := make(map[string]bool)
	ids := make([]string, 0, 8)
	for _, span := range spans {
		id := text[span[0]:span[1]]
		if _, seen := visible[id]; !seen {
			visible[id] = false // Missing rows stay hidden.
			ids = append(ids, id)
		}
	}
	if len(ids) == 1 {
		_, ok, err := inScopeClaim(ctx, q, s, ids[0])
		if err != nil || ok {
			return nil, err
		}
		return spans, nil
	}
	for chunk := range slices.Chunk(ids, 256) {
		if err := markVisibleClaims(ctx, q, s, chunk, visible); err != nil {
			return nil, err
		}
	}
	hidden := spans[:0]
	for _, span := range spans {
		if !visible[text[span[0]:span[1]]] {
			hidden = append(hidden, span)
		}
	}
	return hidden, nil
}

func markVisibleClaims(ctx context.Context, q querier, s Scope, ids []string, visible map[string]bool) error {
	rows, err := q.QueryContext(ctx, `SELECT c.id FROM claims c
		WHERE c.id IN (SELECT value FROM json_each(?)) AND `+visibleClaimSQL,
		mustJSON(ids), s.ProjectID, s.ProjectID)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return err
		}
		visible[id] = true
	}
	return rows.Err()
}

func visibleText(ctx context.Context, q querier, s Scope, text string) (string, error) {
	hidden, err := hiddenClaimSpans(ctx, q, s, text)
	if err != nil {
		return "", err
	}
	return hideSpans(text, hidden), nil
}

func projectClaim(ctx context.Context, q querier, s Scope, cl *claimRow) error {
	if cl.Project != s.ProjectID {
		// A grant covers the reviewed statement and validation. Later owner
		// annotations, private task identifiers and journal revisions stay local.
		cl.Task, cl.Reason, cl.Revision = "", "", 0
		if cl.SupersededBy != "" {
			_, ok, err := inScopeClaim(ctx, q, s, cl.SupersededBy)
			if err != nil {
				return err
			}
			if !ok {
				cl.SupersededBy = ""
			}
		}
	}
	return visibleFields(ctx, q, s, &cl.Title, &cl.Body, &cl.Rationale, &cl.Reason, &cl.Transform)
}

func visibleFields(ctx context.Context, q querier, s Scope, fields ...*string) error {
	for _, part := range fields {
		v, err := visibleText(ctx, q, s, *part)
		if err != nil {
			return err
		}
		*part = v
	}
	return nil
}

const claimHighlights = `SELECT highlight(claims_fts,0,?1,?1) || ' ' ||
        highlight(claims_fts,1,?1,?1) || ' ' || highlight(claims_fts,2,?1,?1)
        FROM claims_fts WHERE rowid=?2 AND claims_fts MATCH ?3`
const turnHighlights = `SELECT highlight(turns_fts,0,?1,?1)
        FROM turns_fts WHERE rowid=?2 AND turns_fts MATCH ?3`

// visibleMatch reports a match outside hidden IDs. The index would offer such a
// row without the ID as well, so a guessed ID cannot change the result. Consult
// SQLite's own match spans, because its Unicode tables are older than Go's. It
// merges overlapping spans, so ask for each term alone.
func visibleMatch(ctx context.Context, q querier, s Scope, text, query string, rowID int64, terms searchTerms) (bool, error) {
	hidden, err := hiddenClaimSpans(ctx, q, s, text)
	if err != nil {
		return false, err
	}
	if len(hidden) == 0 {
		return true, nil
	}

	marker := "\x01|"
	for strings.Contains(text, marker) {
		marker += "|"
	}
	for _, form := range terms.forms() {
		var marked string
		err := q.QueryRowContext(ctx, query, marker, rowID, form).Scan(&marked)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return false, err
		}
		parts := strings.Split(marked, marker)
		if len(parts)%2 == 0 || strings.Join(parts, "") != text {
			return false, contract.InvalidStoredData()
		}
		start := 0
		for i, part := range parts {
			end := start + len(part)
			if i%2 == 1 && !slices.ContainsFunc(hidden, func(id []int) bool { return id[0] < end && start < id[1] }) {
				return true, nil
			}
			start = end
		}
	}
	return false, nil
}
