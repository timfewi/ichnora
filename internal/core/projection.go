package core

import (
	"context"
	"regexp"
	"slices"
	"strings"
)

// Generated identifiers can also occur in old status explanations and
// user-supplied rationale. Protect these indirect references like links.
var embeddedClaim = regexp.MustCompile(`clm_[a-f0-9]{24}`)

// hiddenClaim replaces an ID that the reader may not see. It never matches a query.
const hiddenClaim = "[unavailable]"

// Use the same rule for output and matches. Erasure can remove every
// other trace of a claim, so only a current grant or ownership permits display.
// Keep the visibility cache local to this field and its read snapshot.
func hiddenClaimSpans(ctx context.Context, q querier, s Scope, text string) ([][]int, error) {
	if !strings.Contains(text, "clm_") {
		return nil, nil
	}
	spans := embeddedClaim.FindAllStringIndex(text, -1)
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
	if len(hidden) == 0 {
		return text, nil
	}
	var out strings.Builder
	start := 0
	for _, span := range hidden {
		out.WriteString(text[start:span[0]])
		out.WriteString(hiddenClaim)
		start = span[1]
	}
	out.WriteString(text[start:])
	return out.String(), nil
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
