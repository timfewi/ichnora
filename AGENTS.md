# Project policy

Ichnora is a local memory service for coding agents: one Go executable
(service, CLI, MCP bridge) over SQLite/FTS5.

- Read only the sections the task needs. Use the [README](README.md) for an
  overview, [operations](docs/operations.md) for setup, migration and maintenance,
  the [contract](docs/contract.md) for interfaces and the
  [source map](.tabula/ENTRY.md) for implementation and tests. Keep local deployment and
  verification reports out of these documents.
- Read the [Tabula source map](.tabula/ENTRY.md) before editing. When changing a
  card or cited source, run `tabula check .` if Tabula is installed. Review and
  correct affected explanations before `tabula update .`, then check again.
  If the checkout has no `.tabula/state.json`, review all cards before recording
  the first baseline. Commit the cards, not the generated receipt or HTML.
- Use Go with `github.com/mattn/go-sqlite3` linked to the Nix SQLite
  (`libsqlite3` tag, CGo). Do not add a second driver, an ORM, a web framework,
  a model client or any Node.js dependency.
- The service owns the database. The CLI and MCP bridges are socket clients;
  never add a direct-database or network fallback.
- Claim and task writes use explicit requests. Never collect native transcripts.
  Workspace roots opt eligible Git checkouts into automatic scope. Optional
  harness recall also requires operator registration of the `ichnora recall`
  hook. Preserve project scope, evidence provenance and the
  distinction between application roles and same-UID isolation.
- Skip recall for self-contained tasks. Before the first needed lookup in a
  session or after switching projects or worktrees or reconnecting the MCP
  bridge, call `memory_status({})`. Proceed only if `result.scope` matches the
  intended project and worktree. Otherwise use the checkout or an explicitly
  requested source.
- With `working_set_v1`, checkpoint required inputs early. If lost, pull the
  selected task's `working_set` once before repeating full reads. Refresh
  `stale` evidence and split the step on `insufficient_budget`.
- Tests use synthetic fixtures only. Never import real sessions, read native
  transcript directories or put runtime databases, raw sessions, measurements,
  deployment identities or credentials in Git or the Nix store.
- When checks are authorized, run `nix develop .` (or direnv), then `just fmt`
  and `just check` (`project-check fast`: formatting, `go vet`, `go test`,
  statix, deadnix and offline flake evaluation). `just verify` runs the Nix
  build/test gate; run it only when that workload is authorized. Optional live
  tool tests are not evidence of full live harness coverage.
- After `go.mod`/`go.sum` changes, recompute `vendorHash` in
  [nix/package.nix](nix/package.nix) with `go mod vendor` and
  `nix hash path vendor` in a scratch copy. Update
  [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt) and retained upstream
  licenses when dependency licensing changes.
- Raise `version` in [flake.nix](flake.nix) in every commit, including
  follow-up commits on the same branch: the minor level for new behavior,
  otherwise the patch level. Merge commits keep the version. CI rejects pull
  request commits that do not raise it; the `.githooks/post-commit` hook
  reports them locally, so amend the commit when it does.
- Git mutations, publication, installation and host activation must follow
  the operator's authorization for the task.
  A public source repository does not authorize access to private runtime data.
- Preserve unrelated changes. Write source, documentation and CLI text in
  English. Original contributions use the repository's Apache-2.0 license;
  retain upstream licenses for third-party material.

## Curated cross-project sharing pilot

- The pilot uses one synthetic owner project, two explicitly opted-in
  synthetic recipients, and one enrolled control that does not opt in. Share
  one reviewed claim. This policy does not authorize enrollment or grants in
  a live service.
- Enrollment is not consent to receive shares. For any separately authorized
  live round, get explicit opt-in from each recipient project before granting
  access. Use only owner-side `ichnora share CLAIM_ID --to PROJECT_ID` and
  `ichnora revoke SHARE_ID`; do not add an agent MCP administration tool or a
  global query. Recipients use ordinary `memory_search` after checking scope.
- Before granting access, the owner reviews the full statement and its
  attached metadata. Share only a sanitized, portable statement that says
  where it applies, where it does not, and has a review or expiry date. Never
  automatically promote captures, export raw transcripts, or inject shared
  claims into every prompt. Do not rely on response redaction to sanitize the
  claim. Revoke on opt-out, failed or missed review, expiry, or pilot end;
  a review or expiry date does not revoke a grant.
- Keep any live round's log local and out of Git. Record opt-ins, each claim's
  review or expiry date, and the grant IDs needed to revoke it. Log a useful
  lookup only when a recipient can say which task or decision it helped and
  how; record no-help and unknown outcomes separately. Record concrete grant
  or revoke friction separately, not grant counts as a proxy for use. Propose
  a separate global scope only if repeated confirmed use across projects and
  recurring grant friction support it. The synthetic fixture cannot establish
  either.
