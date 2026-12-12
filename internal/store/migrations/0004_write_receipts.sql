-- Claim preconditions and bounded acknowledgements for lost responses.
ALTER TABLE claims ADD COLUMN revision INTEGER NOT NULL DEFAULT 1 CHECK (revision > 0);

CREATE TABLE write_receipts (
  id INTEGER PRIMARY KEY,
  project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
  worktree_id TEXT NOT NULL,
  operation TEXT NOT NULL CHECK (operation IN ('task', 'capture', 'update')),
  request_hash TEXT NOT NULL CHECK (length(request_hash) = 64),
  intent_hash TEXT NOT NULL CHECK (length(intent_hash) = 64),
  expires_at TEXT NOT NULL,
  ack TEXT NOT NULL CHECK (json_valid(ack) AND length(CAST(ack AS BLOB)) <= 131072),
  UNIQUE (project_id, worktree_id, operation, request_hash)
) STRICT;

CREATE INDEX receipt_expiry ON write_receipts (expires_at);

-- Include referenced records so revocation and retention also cover retries.
CREATE TABLE receipt_subjects (
  receipt_id INTEGER NOT NULL REFERENCES write_receipts (id) ON DELETE CASCADE,
  kind TEXT NOT NULL CHECK (kind IN ('task', 'checkpoint', 'claim', 'turn', 'event')),
  subject_id TEXT NOT NULL,
  PRIMARY KEY (receipt_id, kind, subject_id)
) STRICT;

CREATE INDEX receipt_subject ON receipt_subjects (kind, subject_id);

INSERT INTO meta (key, value) VALUES ('restore_epoch', lower(hex(randomblob(16))));
