-- Owner pause, observed checkout identity and reversible quarantine. Paths
-- stay in roots. Withdrawal stays in projects and is never implied here.
INSERT INTO meta (key, value) VALUES ('cleanup_paused', '0');

CREATE TABLE root_state (
  worktree_id TEXT PRIMARY KEY REFERENCES roots (worktree_id) ON DELETE CASCADE,
  -- Empty until the service has observed the directory itself.
  identity TEXT NOT NULL DEFAULT '',
  missing_since TEXT
) STRICT;

CREATE TABLE quarantines (
  project_id TEXT PRIMARY KEY REFERENCES projects (id) ON DELETE CASCADE,
  since TEXT NOT NULL
) STRICT;
