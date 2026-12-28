-- Opt-in recovery markers for task-bound runs. They outlive the bounded job
-- records and never hold commands, output or checkpoint contents.
CREATE TABLE run_markers (
  run_id TEXT PRIMARY KEY,
  task_id TEXT NOT NULL REFERENCES tasks (id) ON DELETE CASCADE,
  event_key TEXT NOT NULL CHECK (length(event_key) = 64),
  name TEXT NOT NULL,
  revision INTEGER NOT NULL CHECK (revision >= 1),
  started_at TEXT NOT NULL,
  -- Empty until the service has observed an end.
  finished_at TEXT NOT NULL DEFAULT '',
  outcome TEXT NOT NULL DEFAULT '' CHECK (outcome IN ('', 'passed', 'failed', 'interrupted', 'unknown')),
  reason TEXT NOT NULL DEFAULT '',
  UNIQUE (task_id, event_key),
  CHECK ((finished_at = '') = (outcome = ''))
) STRICT;
