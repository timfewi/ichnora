# Ichnora

Ichnora gives coding agents local project memory with evidence. Use the
[project policy](../AGENTS.md) for checkout rules, the [README](../README.md)
for the agent workflow, MCP configuration, and a runnable checkpoint and
resume demo. Use the [operations guide](../docs/operations.md) for setup and
maintenance. Backups have an adjacent checksum manifest. The service and
clients expose versioned capabilities over `ichnora/2`.
Open only the sections the task needs.

## Follow a request

The [CLI](../cmd/ichnora/main.go) renders optional hook output from
[scoped recall](../cmd/ichnora/recall.go) without project IDs. The
[OpenCode plugin](../integrations/opencode/index.js) invokes the same command.
The CLI prints `--instructions` offline, using the
same agent guide that the [MCP bridge](../internal/mcpbridge/mcpbridge.go)
sends at startup. For memory operations, the CLI and the stdio bridge both
use the [Unix socket client](../internal/server/client.go).
The [service startup](../cmd/ichnora/serve.go) owns database access and the
agent and admin listeners. The [server](../internal/server/server.go) derives
scope from the peer's working directory. A payload cannot choose its project.
The [core](../internal/core/enrollment.go) registers eligible Git checkouts
and linked worktrees on first use, honoring exclusions and withdrawals.
With `read_only_worktree`, which macOS requires, startup pins that worktree,
agents get only the reader role and the service refuses operations outside the
read-only prototype. The dispatcher pairs each agent operation with its core
method and shares strict request decoding and response encoding.
Check [status](../internal/core/status.go) before using optional fields.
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
Agents write memory only through explicit CLI or MCP requests. Ichnora
does not read native transcripts. Sessions, events and turns
stored by the retired native adapters stay readable, and the
[claim support reader](../internal/core/claims.go) uses their provenance so
versions of one message count as one source. [Projection](../internal/core/projection.go)
hides unavailable claim IDs in text and suppresses matching hidden IDs.
Read and resume omit checkpoint decision IDs outside the current scope.
A checkpoint patch drops inaccessible inherited decisions and rejects
explicit out-of-scope IDs.
Shared claims are visible only while the grant and the owning project
are active. The [curated sharing pilot](../AGENTS.md#curated-cross-project-sharing-pilot)
uses only owner grants, and its [synthetic MCP check](../cmd/ichnora/sharing_pilot_test.go)
covers ordinary lookup and revocation without measuring live adoption.
[Applicability checks](../internal/core/applicability.go) revalidate declared dependencies.
The [evidence reader](../internal/core/evidence.go) exposes comparison outcomes,
stable reasons, the evaluation time and the worktree used.
[Task resume](../internal/core/tasks.go) rebuilds the selected task
from its accepted checkpoint and current evidence. Stored attempts keep
their [SIM history](../internal/core/sim.go).
The same task reader decodes rows for the project-scoped task list and for
individual task reads. [Context](../internal/core/context.go) reuses search
and its optional lookup for a compact preview of a few claims or an explicit
task without changing it. A named lookup keeps a conflicting target and its
conflict partners visible next to the referring claim.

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
windows. A quiet window still requires fresh applicability checks.
[Retention](../internal/core/retention.go) marks
event and turn references lost before deleting selected sessions and
recomputing dependent claims in the same transaction. It also removes
receipts and affected history, leaving a gap where necessary.
[Snapshot manifests](../internal/store/manifest.go) check the closed bytes
before migration. [Staged restore](../cmd/ichnora/restore.go) checks the
[schema and indexes](../internal/store/verify.go) and [record integrity](../internal/store/records.go)
before replacement. [Stored decoders](../internal/contract/persisted.go)
keep malformed evidence and progress data out of working context. Restore invalidates earlier cursors and retry receipts.

## Check behavior

[Timeline tests](../cmd/ichnora/timeline_test.go) cover backup consistency,
checkpoint inheritance, local conflict notifications and deletion across
historical cutoffs and SIM projections.
[Recall fixtures](../cmd/ichnora/recall_eval_test.go) exercise scoped retrieval.
The [offline study](../cmd/ichnora/study_test.go) compares synthetic handoffs.
Its corrected control uses the [P0 patch](../cmd/ichnora/testdata/p0.patch)
on commit `b6de983` via `ICHNORA_STUDY_P0`. The [VM handoff](../tests/e2e/run.py)
checks an interrupted service migration. External model runs require separate opt-in.
