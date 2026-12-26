package core

import (
	"context"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/store"
)

// Only opposing statements whose declared intervals contain this request
// can create a current conflict. Historical links stay on the timeline.
const activeConflictSQL = `c.status IN ('observed','inferred','disputed')
   AND (c.valid_from IS NULL OR c.valid_from<=?) AND (c.expires_at IS NULL OR c.expires_at>?)`

// candidateEvidence is limited to one authorized batch. Ancestors outside
// the batch still go through the scoped premise evaluator.
type candidateEvidence struct {
	refs      []refRow
	conflicts []string
}

// readRefs is shared by singleton and ranked reads. Check internal
// subjects once per batch, after releasing the SQL cursor. File-only
// searches never need another statement for this check.
func readRefs(ctx context.Context, q querier, keys string, emit func(string, refRow)) error {
	var internal []string
	rows, err := q.QueryContext(ctx, `SELECT claim_id,role,kind,ref,detail,root,state,lost_reason
   FROM refs WHERE claim_id IN (SELECT value FROM json_each(?))
   ORDER BY claim_id,role,kind,ref`, keys)
	if err != nil {
		return err
	}
	// Adjacent claims often cite the same file. Keep one successful decode
	// per cursor, keyed by every DecodeRef input. State and loss stay per row.
	type refInput struct{ role, kind, key, detail, root string }
	var previous refInput
	var decoded contract.Ref
	for rows.Next() {
		var r refRow
		var id, detail string
		if err := rows.Scan(&id, &r.Role, &r.Kind, &r.Ref, &detail, &r.Root, &r.State, &r.Lost); err != nil {
			rows.Close()
			return err
		}
		input := refInput{r.Role, r.Kind, r.Ref, detail, r.Root}
		if decoded.Kind == "" || input != previous {
			decoded, err = contract.DecodeRef(input.role, input.kind, input.key, input.detail, input.root)
			if err != nil {
				rows.Close()
				return err
			}
			previous = input
		}
		r.Detail = decoded
		if r.State == "ok" && (r.Kind == "claim" || privateSupport(r.Kind)) && (len(internal) == 0 || internal[len(internal)-1] != id) {
			internal = append(internal, id)
		}
		emit(id, r)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	if len(internal) > 0 {
		return store.CheckReferences(ctx, q, internal)
	}
	return nil
}

func loadRefs(ctx context.Context, q querier, id string) ([]refRow, error) {
	var out []refRow
	err := readRefs(ctx, q, mustJSON([]string{id}), func(_ string, r refRow) { out = append(out, r) })
	return out, err
}

func batchEvidence(ctx context.Context, q querier, s Scope, ids []string, now string) (map[string]candidateEvidence, error) {
	out := make(map[string]candidateEvidence, len(ids))
	keys := mustJSON(ids)
	err := readRefs(ctx, q, keys, func(id string, r refRow) {
		e := out[id]
		e.refs = append(e.refs, r)
		out[id] = e
	})
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `WITH edges(subject,other) AS (
   SELECT from_id,to_id FROM links WHERE relation='contradicts' AND from_id IN (SELECT value FROM json_each(?))
   UNION ALL SELECT to_id,from_id FROM links WHERE relation='contradicts' AND to_id IN (SELECT value FROM json_each(?)))
   SELECT e.subject,c.id FROM edges e CROSS JOIN claims c ON c.id=e.other
   WHERE `+activeConflictSQL+` AND `+visibleClaimSQL+` ORDER BY e.subject,c.id`, keys, keys, now, now, s.ProjectID, s.ProjectID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id, other string
		if err := rows.Scan(&id, &other); err != nil {
			return nil, err
		}
		e := out[id]
		e.conflicts = append(e.conflicts, other)
		out[id] = e
	}
	return out, rows.Err()
}
