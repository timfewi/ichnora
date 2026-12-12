-- Bounded working state. Removing the checkout drops its transient history.
CREATE TABLE execution_state (
  worktree_id TEXT PRIMARY KEY REFERENCES roots (worktree_id) ON DELETE CASCADE,
  body TEXT NOT NULL CHECK (length(CAST(body AS BLOB)) <= 2097152)
) STRICT;
