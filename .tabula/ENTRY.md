# Ichnora

Ichnora gives coding agents local project memory with evidence. Use the
[project policy](../AGENTS.md) for checkout rules, the [README](../README.md)
for the agent workflow, MCP configuration, and a runnable checkpoint and
resume demo. Use the [operations guide](../docs/operations.md) for setup and
maintenance.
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
scope from the peer's working directory; a payload cannot choose its project.
The [core](../internal/core/enrollment.go) registers eligible Git checkouts
and linked worktrees on first use, honoring exclusions and withdrawals.
With `read_only_worktree`, which macOS requires, startup pins that worktree,
agents get only the reader role and the service refuses operations outside the
read-only prototype. The dispatcher pairs each agent operation with its core
method and shares strict request decoding and response encoding.
Read the [contract](../docs/contract.md) before changing request fields or results.

## Follow remembered evidence

[Search](../internal/core/search.go) retrieves and ranks scoped claims and
stored source turns. Agents write memory only through explicit CLI or MCP
requests; Ichnora no longer reads native transcripts. Sessions, events and turns
stored by the retired native adapters stay readable, and the
[claim support reader](../internal/core/claims.go) uses their provenance so
versions of one message count as one source. Read and resume omit checkpoint decision IDs outside the current
scope. Shared claims are visible only while the grant and the owning project
are active. The [curated sharing pilot](../AGENTS.md#curated-cross-project-sharing-pilot)
uses only owner grants, and its [synthetic MCP check](../docs/acceptance.md#curated-claim-sharing)
covers ordinary lookup and revocation without measuring live adoption.
[Applicability checks](../internal/core/applicability.go) revalidate declared dependencies. [Task resume](../internal/core/tasks.go)
rebuilds the selected task from its accepted checkpoint and current evidence.
The same task reader decodes rows for the project-scoped task list and for
individual task reads. [Context](../internal/core/context.go) reuses search
and its optional lookup for a compact preview of a few claims or an explicit
task without changing it. A named lookup keeps a conflicting target and its
conflict partners visible next to the referring claim. [Retention](../internal/core/retention.go) marks
event and turn references lost before deleting selected sessions and
recomputing dependent claims in the same transaction.
Read the [architecture](../docs/architecture.md) for storage and trust boundaries,
and the [acceptance inventory](../docs/acceptance.md) for paired Linux recall
tests, including the optional `question` lookup in the shipped search service and a test-only
comparison of full and shortened claim previews. The [VM handoff eval](../tests/e2e/run.py)
checks an interrupted service migration using a guest-side behavioral scorer.
