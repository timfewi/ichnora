-- A space is a named group of projects. Sharing a claim with it once makes the
-- claim visible to every member. An empty path covers every project.
CREATE TABLE spaces (
  id TEXT PRIMARY KEY,
  name TEXT NOT NULL UNIQUE,
  path TEXT NOT NULL,
  created_at TEXT NOT NULL
) STRICT;

ALTER TABLE shares RENAME TO project_shares;

CREATE TABLE shares (
  id TEXT PRIMARY KEY,
  claim_id TEXT NOT NULL REFERENCES claims (id) ON DELETE CASCADE,
  to_project TEXT REFERENCES projects (id) ON DELETE CASCADE,
  to_space TEXT REFERENCES spaces (id) ON DELETE CASCADE,
  origin TEXT NOT NULL,
  created_at TEXT NOT NULL,
  revoked_at TEXT,
  CHECK ((to_project IS NULL) != (to_space IS NULL))
) STRICT;

INSERT INTO shares (id, claim_id, to_project, origin, created_at, revoked_at)
SELECT id, claim_id, to_project, origin, created_at, revoked_at FROM project_shares;

DROP TABLE project_shares;

CREATE INDEX shares_claim ON shares (claim_id);

-- Membership follows the primary checkout. A linked worktree elsewhere never
-- adds or removes a project.
CREATE VIEW space_members (space_id, project_id) AS
SELECT sp.id, r.project_id
FROM spaces sp
JOIN roots r ON r.kind = 'primary'
WHERE sp.path = '' OR r.path = sp.path OR substr(r.path, 1, length(sp.path) + 1) = sp.path || '/';

-- The only definition of which foreign claims a project can see. A share is
-- suspended while its owner is withdrawn.
CREATE VIEW grants (claim_id, project_id, space) AS
SELECT sh.claim_id, sh.to_project, ''
FROM shares sh
JOIN claims c ON c.id = sh.claim_id
JOIN projects owner ON owner.id = c.project_id
WHERE sh.to_project IS NOT NULL AND sh.revoked_at IS NULL AND owner.enrolled = 1
UNION ALL
SELECT sh.claim_id, m.project_id, sp.name
FROM shares sh
JOIN spaces sp ON sp.id = sh.to_space
JOIN space_members m ON m.space_id = sp.id
JOIN claims c ON c.id = sh.claim_id AND c.project_id != m.project_id
JOIN projects owner ON owner.id = c.project_id
WHERE sh.revoked_at IS NULL AND owner.enrolled = 1;
