-- One transaction sequence per affected project. Sequence zero is the
-- migration baseline. It never asserts when older transitions happened.
ALTER TABLE projects ADD COLUMN change_seq INTEGER NOT NULL DEFAULT 0 CHECK (change_seq >= 0);
ALTER TABLE projects ADD COLUMN history_epoch INTEGER NOT NULL DEFAULT 0 CHECK (history_epoch >= 0);

ALTER TABLE claims ADD COLUMN consequences TEXT NOT NULL DEFAULT '[]';

CREATE TABLE claim_changes (
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  claim_id TEXT NOT NULL REFERENCES claims (id) ON DELETE CASCADE,
  revision INTEGER NOT NULL CHECK (revision > 0),
  seq INTEGER NOT NULL CHECK (seq >= 0),
  position INTEGER NOT NULL CHECK (position > 0),
  recorded_at TEXT NOT NULL,
  action TEXT NOT NULL,
  previous_status TEXT NOT NULL DEFAULT '',
  status TEXT NOT NULL,
  reason TEXT NOT NULL DEFAULT '' CHECK (length(CAST(reason AS BLOB)) <= 500),
  related_id TEXT REFERENCES claims (id) ON DELETE SET NULL,
  incomplete INTEGER NOT NULL DEFAULT 0 CHECK (incomplete IN (0, 1)),
  PRIMARY KEY (project_id, seq, position),
  UNIQUE (claim_id, revision)
) STRICT;

CREATE INDEX claim_changes_related ON claim_changes (related_id) WHERE related_id IS NOT NULL;

INSERT INTO claim_changes (project_id, claim_id, revision, seq, position, recorded_at, action, status, incomplete)
SELECT project_id, id, revision, 0, row_number() OVER (PARTITION BY project_id ORDER BY id),
       strftime('%Y-%m-%dT%H:%M:%f000000Z', 'now'), 'baseline', status, 1
FROM claims;

-- A pointer into existing immutable checkpoints and transitions, never a
-- second copy of their text. Existing tasks start from a snapshot.
CREATE TABLE task_changes (
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  task_id TEXT NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
  revision INTEGER NOT NULL CHECK (revision > 0),
  seq INTEGER NOT NULL CHECK (seq >= 0),
  position INTEGER NOT NULL CHECK (position > 0),
  recorded_at TEXT NOT NULL,
  action TEXT NOT NULL,
  PRIMARY KEY (project_id, seq, position),
  UNIQUE (task_id, revision)
) STRICT;

INSERT INTO task_changes (project_id, task_id, revision, seq, position, recorded_at, action)
SELECT project_id, id, revision, 0, row_number() OVER (PARTITION BY project_id ORDER BY id)
       + (SELECT count(*) FROM claims c WHERE c.project_id = tasks.project_id),
       strftime('%Y-%m-%dT%H:%M:%f000000Z', 'now'), 'baseline'
FROM tasks;
