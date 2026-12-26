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
		if !claimIDKnown(ctx, q, id) {
			// ID-shaped text that no record ever referenced is ordinary
			// content, not a hidden identifier.
			return id
		}
		return "[unavailable]"
	})
	return projected, failure
}

// claimIDKnown reports whether id ever named a claim in any project, even
// after retention removed its row, so projection hides real identifiers
// while leaving coincidental ID-shaped text untouched.
func claimIDKnown(ctx context.Context, q querier, id string) bool {
	var known bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS(
	  SELECT 1 FROM claims WHERE id = ?
	  UNION ALL SELECT 1 FROM claim_changes WHERE claim_id = ? OR related_id = ?
	  UNION ALL SELECT 1 FROM links WHERE from_id = ? OR to_id = ?
	  UNION ALL SELECT 1 FROM refs WHERE ref = ?
	  UNION ALL SELECT 1 FROM shares WHERE claim_id = ?
	  UNION ALL SELECT 1 FROM receipt_subjects WHERE subject_id = ?
	  UNION ALL SELECT 1 FROM checkpoints WHERE instr(body, ?) > 0
	  UNION ALL SELECT 1 FROM transitions WHERE instr(reason, ?) > 0
	  UNION ALL SELECT 1 FROM turns_fts WHERE turns_fts MATCH ?)`, id, id, id, id, id, id, id, id, id, id, `"`+id+`"`).Scan(&known)
	if err != nil {
		return true
	}
	return known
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
		id := text[span[0]:span[1]]
		_, ok, err := inScopeClaim(ctx, q, s, id)
		if err != nil {
			return false, err
		}
		if !ok && claimIDKnown(ctx, q, id) {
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
