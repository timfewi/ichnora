package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/timfewi/ichnora/internal/contract"
	"github.com/timfewi/ichnora/internal/policy"
)

// CheckReferences checks the already decoded links in a scoped batch. A
// nil selection is reserved for offline verification of a whole snapshot.
func CheckReferences(ctx context.Context, db schemaReader, ids []string) error {
	// Missing external files affect applicability. Missing internal references
	// are legitimate only when the retention transaction marked them lost.
	var broken bool
	var args []any
	var restrict string
	if ids != nil {
		if len(ids) == 0 {
			return nil
		}
		raw, err := json.Marshal(ids)
		if err != nil {
			return err
		}
		restrict = "r.claim_id IN (SELECT value FROM json_each(?)) AND "
		args = []any{string(raw)}
	}
	if err := db.QueryRowContext(ctx, `SELECT EXISTS(
	  SELECT 1 FROM refs r JOIN claims c ON c.id=r.claim_id WHERE `+restrict+`r.state='ok' AND (
	  (r.kind='claim' AND NOT EXISTS(SELECT 1 FROM claims parent WHERE parent.id=r.ref))
	  OR (r.kind='checkpoint' AND NOT EXISTS(SELECT 1 FROM checkpoints k JOIN tasks t ON t.id=k.task_id WHERE k.id=r.ref AND t.project_id=c.project_id))
	  OR (r.kind='attempt' AND NOT EXISTS(SELECT 1 FROM sim_attempts a WHERE a.project_id=c.project_id
	    AND a.problem=substr(r.ref,1,instr(r.ref,'/')-1) AND a.attempt=substr(r.ref,instr(r.ref,'/')+1)
	    AND a.observed_at!='' AND a.evidence=json_extract(r.detail,'$.path') AND a.evidence_sha256=json_extract(r.detail,'$.sha256')))
	  OR (r.kind='event' AND NOT EXISTS(SELECT 1 FROM events e WHERE e.id=r.ref AND e.project_id=c.project_id))
	  OR (r.kind='turn' AND NOT EXISTS(SELECT 1 FROM turns t WHERE t.id=r.ref AND t.project_id=c.project_id))))`, args...).Scan(&broken); err != nil {
		return err
	}
	if broken {
		return contract.InvalidStoredData()
	}
	return nil
}

// Verification is intentionally offline. Unmapped roots and unavailable
// artifacts affect applicability on the next read, never backup integrity.
func verifyRecords(ctx context.Context, db schemaReader) error {
	for _, check := range []struct {
		query  string
		decode func(*sql.Rows) error
	}{
		{"SELECT body FROM execution_state", func(rows *sql.Rows) error {
			var raw string
			if err := rows.Scan(&raw); err != nil {
				return err
			}
			_, err := contract.StoredExecutions(raw)
			return err
		}},
		{"SELECT role,kind,ref,detail,root FROM refs", func(rows *sql.Rows) error {
			var role, kind, key, detail, root string
			if err := rows.Scan(&role, &kind, &key, &detail, &root); err != nil {
				return err
			}
			if kind == "turn" && strings.HasPrefix(root, "[") {
				if _, err := contract.TurnRoots(root); err != nil {
					return err
				}
			}
			_, err := contract.DecodeRef(role, kind, key, detail, root)
			return err
		}},
		{`SELECT alternatives,consequences,coalesce(valid_from,''),coalesce(expires_at,''),coalesce(review_due_at,'') FROM claims`, func(rows *sql.Rows) error {
			var alts, effects, from, end, due string
			if err := rows.Scan(&alts, &effects, &from, &end, &due); err != nil {
				return err
			}
			for _, s := range []string{alts, effects} {
				if _, err := contract.StoredList(s); err != nil {
					return err
				}
			}
			return contract.StoredValidity(from, end, due)
		}},
		{`SELECT recorded_at FROM claim_changes UNION ALL SELECT recorded_at FROM task_changes`, func(rows *sql.Rows) error {
			var stamp string
			if err := rows.Scan(&stamp); err != nil {
				return err
			}
			return contract.StoredTime(stamp)
		}},
		{"SELECT progress_ref FROM tasks", func(rows *sql.Rows) error {
			var progress string
			if err := rows.Scan(&progress); err != nil {
				return err
			}
			_, err := contract.StoredProgress(progress)
			return err
		}},
		{"SELECT body FROM checkpoints", func(rows *sql.Rows) error {
			var body string
			if err := rows.Scan(&body); err != nil {
				return err
			}
			_, err := contract.StoredCheckpoint(body)
			return err
		}},
	} {
		rows, err := db.QueryContext(ctx, check.query)
		if err != nil {
			return err
		}
		for rows.Next() {
			if err := check.decode(rows); err != nil {
				rows.Close()
				return fmt.Errorf("invalid stored record: %w", err)
			}
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if err := rows.Close(); err != nil {
			return err
		}
	}
	if err := CheckReferences(ctx, db, nil); err != nil {
		return fmt.Errorf("invalid stored record: %w", err)
	}
	var broken bool
	// Unaccepted historical suggestions do not consume a task revision.
	err := db.QueryRowContext(ctx, `WITH revisions AS (
   SELECT task_id,revision FROM checkpoints WHERE accepted=1
   UNION ALL SELECT task_id,revision FROM transitions
  ), histories AS (
   SELECT task_id, min(revision) AS lo,max(revision) AS hi,count(*) AS n,count(DISTINCT revision) AS unique_n
   FROM revisions GROUP BY task_id
  ), states AS (
   SELECT task_id,revision,from_state,lag(to_state,1,'active') OVER (PARTITION BY task_id ORDER BY revision) expected
   FROM transitions
  ) SELECT EXISTS (
   SELECT 1 FROM tasks t LEFT JOIN histories h ON t.id=h.task_id
   WHERE h.task_id IS NULL OR h.lo!=1 OR h.hi!=t.revision OR h.unique_n!=t.revision OR h.n!=t.revision
   OR t.state!=coalesce((SELECT to_state FROM transitions WHERE task_id=t.id ORDER BY revision DESC LIMIT 1),'active')
   UNION ALL SELECT 1 FROM states WHERE revision<=1 OR from_state!=expected)`).Scan(&broken)
	if err != nil {
		return err
	}
	if broken {
		return errors.New("task revision or state history is inconsistent")
	}
	return verifyJournal(ctx, db)
}

// verifyRootState checks the owner pause, identities and quarantine times.
func verifyRootState(ctx context.Context, db schemaReader) error {
	var paused bool
	if err := db.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM meta WHERE key = 'cleanup_paused' AND value IN ('0', '1'))`).Scan(&paused); err != nil {
		return err
	}
	if !paused {
		return errors.New("invalid cleanup policy")
	}
	rows, err := db.QueryContext(ctx, `SELECT identity, coalesce(missing_since, '') FROM root_state UNION ALL SELECT '', since FROM quarantines`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var identity, at string
		if err := rows.Scan(&identity, &at); err != nil {
			return err
		}
		if !policy.ValidIdentity(identity) || at != "" && contract.StoredTime(at) != nil {
			return errors.New("invalid checkout state")
		}
	}
	return rows.Err()
}

func verifyJournal(ctx context.Context, db schemaReader) error {
	// A baseline can start at any retained revision. Every subsequent
	// change must follow the previous one in local transaction order.
	checks := []string{
		`SELECT 1 FROM claims c LEFT JOIN claim_changes j ON c.id=j.claim_id AND c.revision=j.revision
       WHERE j.claim_id IS NULL OR j.status!=c.status OR j.project_id!=c.project_id`,
		`SELECT 1 FROM claim_changes j JOIN claims c ON c.id=j.claim_id JOIN projects p ON p.id=j.project_id
       WHERE c.project_id!=j.project_id OR j.revision>c.revision OR j.seq>p.change_seq`,
		`WITH ordered AS (SELECT *,lag(revision) OVER w prev,lag(status) OVER w old FROM claim_changes
         WINDOW w AS (PARTITION BY claim_id ORDER BY seq,position))
       SELECT 1 FROM ordered WHERE (prev IS NULL AND NOT ((action='baseline' AND incomplete AND seq=0)
       OR (action='created' AND revision=1 AND seq>0))) OR (prev IS NOT NULL AND
       (prev+1!=revision OR old!=previous_status OR action IN ('created','baseline')))`,
		`SELECT 1 FROM tasks t LEFT JOIN task_changes j ON t.id=j.task_id AND t.revision=j.revision
       WHERE j.task_id IS NULL OR j.project_id!=t.project_id`,
		`WITH ordered AS (SELECT *,lag(revision) OVER (PARTITION BY task_id ORDER BY seq,position) prev FROM task_changes)
       SELECT 1 FROM ordered j JOIN projects p ON j.project_id=p.id JOIN tasks t ON j.task_id=t.id
       WHERE j.revision>t.revision OR j.seq>p.change_seq OR j.project_id!=t.project_id
       OR (prev IS NULL AND NOT ((action='baseline' AND seq=0) OR (action='create' AND j.revision=1 AND seq>0)))
       OR (prev IS NOT NULL AND (prev+1!=j.revision OR action NOT IN ('checkpoint','transition')))`,
		`SELECT 1 FROM claim_changes c JOIN task_changes t USING(project_id,seq,position)`,
		`SELECT 1 FROM task_changes j LEFT JOIN transitions x ON x.task_id=j.task_id AND x.revision=j.revision
           LEFT JOIN checkpoints k ON k.task_id=j.task_id AND k.revision=j.revision AND k.accepted=1
           WHERE j.seq>0 AND ((j.action='transition' AND (x.revision IS NULL OR x.at!=j.recorded_at))
              OR (j.action IN ('create','checkpoint') AND (k.revision IS NULL OR k.created_at!=j.recorded_at)))`,
		`SELECT 1 FROM claim_changes WHERE action NOT IN ('created','baseline','contradicted','conflict_resolved','superseded','invalidated',
             'disputed','support_lost','support_restored','premise_changed','history_pruned')`,
	}
	for _, query := range checks {
		var invalid bool
		if err := db.QueryRowContext(ctx, "SELECT EXISTS ("+query+")").Scan(&invalid); err != nil {
			return err
		}
		if invalid {
			return errors.New("change journal does not match stored revisions or status")
		}
	}
	return nil
}

// RestoreEpoch is changed on every restore, even when generations are equal.
func RestoreEpoch(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (string, error) {
	var epoch string
	err := q.QueryRowContext(ctx, "SELECT value FROM meta WHERE key='restore_epoch'").Scan(&epoch)
	return epoch, err
}

// Schema constraints cover the outcome, key and revision of a marker.
func verifyRunMarkers(ctx context.Context, db schemaReader) error {
	rows, err := db.QueryContext(ctx, `SELECT run_id, name, started_at, finished_at, reason, m.revision <= t.revision
		FROM run_markers m JOIN tasks t ON t.id = m.task_id`)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id, name, started, finished, reason string
		var reached bool
		if err := rows.Scan(&id, &name, &started, &finished, &reason, &reached); err != nil {
			return err
		}
		if !reached || !strings.HasPrefix(id, "run_") || !contract.JobName.MatchString(id) || !contract.JobName.MatchString(name) ||
			reason != "" && !contract.JobName.MatchString(reason) || contract.StoredTime(started) != nil ||
			finished != "" && contract.StoredTime(finished) != nil {
			return errors.New("invalid run marker")
		}
	}
	return rows.Err()
}
