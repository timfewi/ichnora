-- Times use the same fixed-width UTC representation as expires_at.
-- NULL retains the legacy unspecified start and carries no historical proof.
ALTER TABLE claims ADD COLUMN valid_from TEXT
  CHECK (valid_from IS NULL OR expires_at IS NULL OR valid_from < expires_at);
ALTER TABLE claims ADD COLUMN review_due_at TEXT;
