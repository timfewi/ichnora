-- Match the guarded expression in the exact local path filter. Malformed
-- legacy details cannot break index creation or masquerade as a path.
CREATE INDEX refs_path ON refs (
  CASE WHEN json_valid(detail) THEN json_extract(detail, '$.path') END,
  claim_id
) WHERE kind IN ('file', 'ast', 'json_field');
