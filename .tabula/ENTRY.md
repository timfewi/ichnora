# Ichnora

Ichnora gives coding agents local memory on Linux and macOS. See the
[project policy](../AGENTS.md) for checkout rules, the [README](../README.md)
for agent setup and a checkpoint demo, and the
[operations guide](../docs/operations.md) for maintenance and backups.
The `Justfile` runs `just doctor` for the toolchain, `just demo`
for a temporary project and `just check` for Go checks with system SQLite.
In the Nix shell, `just check-nix` and `.githooks/pre-commit` run the fast
checks in `.githooks/checks/config.json`. Check helpers live in `.githooks/checks/`.
The Linux flake also builds a portable executable with static SQLite and musl.

## Follow a request

The [CLI](../cmd/ichnora/main.go) renders [scoped recall](../cmd/ichnora/recall.go)
without project IDs and prints the [MCP bridge](../internal/mcpbridge/mcpbridge.go)
guide with `--instructions`. Both use the [socket client](../internal/server/client.go)
to check the operation, contract and result.
The [service startup](../cmd/ichnora/serve.go) owns database access and the
agent and admin listeners. It drains handlers before closing storage.
The [server](../internal/server/server.go) derives
scope from the peer's working directory. Linux checks peer identity before
and after reading the path. A payload cannot choose its project.
Only bounded job requests can queue briefly, reserving slots for completions.
The [core](../internal/core/enrollment.go) registers eligible Git checkouts
and linked worktrees on first use, honoring exclusions and withdrawals.
Manual enrollment and withdrawal return their own transaction's result.
[Moves and missing checkouts](continuity.md) and the [NixOS module](module.md)
have their own cards.
The macOS prototype requires `read_only_worktree`, pins one checkout and
grants only reader access to agents.
Check [status](../internal/core/status.go) before using optional fields.
It counts active records. Search checks applicability and conflicts before
counting working results. Request decoding rejects duplicate JSON fields,
including in the original MCP tool arguments.
The [evidence schema](../internal/mcpbridge/schema/ichnora-2-evidence.json)
describes the text and structured representations of one bounded envelope.
Read the [contract](../docs/contract.md) before changing request fields or results.
For whole-line budgets, recovery and page continuations follow the
[encoder](../internal/contract/contract.go) and [page types](../internal/contract/pages.go).
The [record reader](../internal/core/pages.go) chunks only projected records.

## Follow remembered evidence

[Search](../internal/core/search.go) retrieves and ranks scoped claims and
stored source turns. [SQL filters](../internal/core/search_query.go)
limit exact file requests to local paths. The [batch reader](../internal/core/batch.go)
loads references and current conflicts for the selected candidates.
Only identical adjacent decoder inputs share validation, never loss state.
Writes are explicit. Native transcripts are never collected. The
[claim support reader](../internal/core/claims.go) counts historical versions
of one message as one source. Capture rejects conflicting reference keys.
The [source cache](../internal/core/json_field.go)
keeps whole-file and JSON checks on the same bytes across document eviction.
Git revision checks in `internal/policy/git.go` fall back to packed values
only for missing loose references. [Projection](../internal/core/projection.go)
checks visibility in batches of up to 256 distinct IDs for both text and search matches.
Read and resume omit checkpoint decision IDs outside the current scope.
A checkpoint patch drops inaccessible inherited decisions and rejects
explicit out-of-scope IDs.
Shared claims require an active grant and owner. Repeat grants reuse
the active ID. Revocation reports any remaining grant.
The [curated sharing pilot](../docs/operations.md#curated-cross-project-sharing-pilot)
uses only owner grants, and its [synthetic MCP check](../cmd/ichnora/sharing_pilot_test.go)
checks lookup, withdrawal, revocation, erasure and restart in CLI and MCP.
[Applicability checks](../internal/core/applicability.go) revalidate declared dependencies.
The optional adapters in `internal/evidence/evidence.go` require explicit
configuration. A partial Tabula selection cannot establish section absence.
The [evidence reader](../internal/core/evidence.go) exposes comparison outcomes,
stable reasons, the evaluation time and the worktree used. It counts
identical file bytes once. Unconfirmed legacy file digests block working
recall of the claim and its derivatives.
[Task resume](../internal/core/tasks.go) and [working sets](../internal/core/working_set.go)
share `internal/core/task_evidence.go`. Only explicit references in
`internal/contract/working_set.go` request measured spans through
`internal/core/working_sources.go`. Required material
fits before optional ranking. [Context](../internal/core/context.go) defaults
to search previews with conflict partners and optional explanations under
one [preview budget](../internal/contract/context.go). The
objective lookup in `internal/core/search_route.go` selects search terms
locally and keeps the full goal for one possible follow-up. Attempts keep their
[SIM history](../internal/core/sim.go).

## Follow an execution

Only the [CLI wrapper](../cmd/ichnora/run.go) starts processes and forwards
streams. The [request types](../internal/contract/jobs.go) separate capture
updates from reader queries and validate stored lifecycle transitions.
The [service](../internal/core/executions.go) owns starts, renewals and
completions. A [kernel peer handle](../internal/server/peer_linux.go)
speeds up [lost wrapper detection](../internal/core/wrappers.go) where
available. Leases cover restarts. No process handle enters SQLite.

The [Linux reader](../internal/policy/observe_linux.go) applies the
[path policy](../internal/policy/policy.go) to files and trees. [Manifest
hints](../internal/core/projectcheck.go) track Checkflow inputs from the native hook manifest.
Ambiguous manifest or report fields leave verification unknown.
[Observations](../internal/core/observations.go) apply each reading to every
dependent run and preserve the first invalidation. The [coordinator](../internal/core/execution_store.go)
serializes scans per worktree outside SQL transactions and signals changes
after committing bounded [worktree state](../internal/store/migrations/0008_executions.sql).
[Job retrieval](../internal/core/jobs.go) selects relevant inputs, binds
cursors independently of foreign claim edits, waits with adaptive polling
and ranks results for task context and resume.
See the [design](../docs/executions.md) for limits.

## Follow an edit and its history

[Write coordination](../internal/core/writes.go) rechecks authorization,
matches scoped retry receipts and acknowledges the committed revision.
The [journal](../internal/core/journal.go) orders changes and propagates
loss or recovery of support and resulting conflict changes in the writer
transaction. Local conflicts with shared premises notify local derivatives.
Batch creation finalizes support across all initial revisions. The
[timeline](../internal/core/timeline.go) reads decision replacements or
task transitions. Its [historical view](../internal/core/effective.go)
separates the recording cutoff from declared validity. Current permissions
and known erasure gaps still apply. [Task changes](../internal/core/changes.go) use fixed sequence
ranges. An empty range still requires fresh applicability checks.
[Retention](../internal/core/retention.go) marks
event and turn references lost before deleting selected sessions and
recomputing dependent claims in the same transaction. It also removes
receipts and affected history, leaving a gap where necessary. Project
erasure clears watches and runs even when enrollment stays active.
[Snapshot manifests](../internal/store/manifest.go) check the closed bytes.
Startup and restore check migration history, schema, counters, restore
epoch and root format before migration. Schema 9 preserves legacy roots.
[Staged restore](../cmd/ichnora/restore.go) checks the
[schema and indexes](../internal/store/verify.go) and [record integrity](../internal/store/records.go)
before replacement. [Stored decoders](../internal/contract/persisted.go)
reject duplicate fields and inconsistent measurement digests before using
evidence. Restore invalidates earlier cursors and retry receipts.

## Check behavior

`cmd/ichnora/evidence_integrity_test.go` covers reference collisions, Git
errors, legacy support, Tabula omissions and mixed file versions.
`internal/core/observation_consistency_test.go` exercises cache eviction,
reference permutations and verdict transitions.
`internal/evidence/evidence_test.go` checks tool availability and inherited
output pipes. `internal/server/transport_test.go` checks shutdown and replies.
[Execution tests](../cmd/ichnora/execution_test.go) cover concurrency,
recovery, invalidation and task handoffs. `internal/core/executions_test.go`
and `internal/server/execution_test.go` use a simulated
clock. `internal/policy/observe_linux_test.go`
checks digest compatibility and replacement during a scan. `tests/execution_benchmark.py` uses temporary projects and
isolated services.
`cmd/ichnora/timeline_test.go` covers backup consistency,
checkpoint inheritance, local conflict notifications and deletion across
historical cutoffs and SIM projections.
`cmd/ichnora/recall_eval_test.go` exercises scoped retrieval.
`cmd/ichnora/sidekick_replay_test.go` grades simultaneous coverage.
`cmd/ichnora/working_set_test.go` checks fresh clients.
`cmd/ichnora/study_test.go` compares synthetic handoffs.
Its corrected control uses `cmd/ichnora/testdata/p0.patch`
on commit `b6de983` via `ICHNORA_STUDY_P0`. The [VM handoff](../tests/e2e/run.py)
checks an interrupted service migration. External model runs require separate opt-in.
