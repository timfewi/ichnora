package core

import (
	"context"
	"regexp"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
)

// Generated identifiers can also occur in old status explanations and
// user-supplied rationale. Protect these indirect references like links.
var embeddedClaim = regexp.MustCompile(`clm_[a-f0-9]{24}`)

func visibleText(ctx context.Context, q querier, s Scope, text string) (string, error) {
	if !strings.Contains(text, "clm_") {
		return text, nil
	}
	var failure error
	projected := embeddedClaim.ReplaceAllStringFunc(text, func(id string) string {
		_, ok, err := inScopeClaim(ctx, q, s, id)
		if err != nil {
			failure = err
		}
		if ok {
			return id
		}
		return "[unavailable]"
	})
	return projected, failure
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

// FTS indexes the original text, including IDs that may since have become
// inaccessible. Consult SQLite's own match spans for affected rows so that
// accent folding, token boundaries and OR queries retain their exact meaning.
func visibleMatch(ctx context.Context, q querier, s Scope, text, query string, rowID int64, match string) (bool, error) {
	var hidden [][]int
	for _, span := range embeddedClaim.FindAllStringIndex(text, -1) {
		_, ok, err := inScopeClaim(ctx, q, s, text[span[0]:span[1]])
		if err != nil {
			return false, err
		}
		if !ok {
			hidden = append(hidden, span)
		}
	}
	if len(hidden) == 0 {
		return true, nil
	}

	marker := "\x01|"
	for strings.Contains(text, marker) {
		marker += "|"
	}
	var marked string
	err := q.QueryRowContext(ctx, query, marker, rowID, match).Scan(&marked)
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
		if i%2 == 1 {
			for len(hidden) > 0 && hidden[0][1] <= start {
				hidden = hidden[1:]
			}
			if len(hidden) == 0 || hidden[0][0] >= end {
				return true, nil
			}
		}
		start = end
	}
	return false, nil
}
