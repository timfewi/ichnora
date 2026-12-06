# Ichnora

Ichnora gives coding agents local project memory with evidence. Use the
[project policy](../AGENTS.md) for checkout rules, the [README](../README.md)
for the agent workflow, MCP configuration, and a runnable checkpoint and
resume demo. Use the [operations guide](../docs/operations.md) for setup and
maintenance.
Open only the sections the task needs.

## Follow a request

The [CLI](../cmd/ichnora/main.go) prints `--instructions` offline, using the
same agent guide that the [MCP bridge](../internal/mcpbridge/mcpbridge.go)
sends at startup. For memory operations, the CLI and the stdio bridge both
use the [Unix socket client](../internal/server/client.go).
The [service startup](../cmd/ichnora/serve.go) owns database access and the
agent and admin listeners. The [server](../internal/server/server.go) derives
scope from the peer's working directory; a payload cannot choose its project.
With `read_only_worktree`, which macOS requires, startup pins that worktree,
agents get only the reader role and the service refuses operations outside the
read-only prototype. The dispatcher pairs each agent operation with its core
method and shares strict request decoding and response encoding.
Read the [contract](../docs/contract.md) before changing request fields or results.

## Follow a hook

The [native hook client](../internal/hook/hook.go) forwards payloads to the service;
the [OpenCode plugin](../adapters/opencode/index.js) uses that same command.
The [hook handler](../internal/core/hooks.go) resolves scope before recording a
boundary and ingesting permitted data. [Transcript policy](../internal/policy/policy.go)
checks the path, and the [Linux opener](../internal/policy/open_linux.go) returns a
confined file descriptor for ingestion without listing source directories.
The [macOS opener](../internal/policy/open_darwin.go) refuses transcript ingestion.
Collection and automatic recall are separate opt-ins. Capture-only requests
still collect when enabled, but skip recall. The [adapter guide](../docs/adapters.md)
lists the supported boundaries.

## Follow remembered evidence

[Search](../internal/core/search.go) retrieves and ranks scoped claims and
source turns. Read and resume omit checkpoint decision IDs outside the current
scope. Shared claims are visible only while the grant and the owning project
are active. The [curated sharing pilot](../AGENTS.md#curated-cross-project-sharing-pilot)
uses only owner grants, and its [synthetic MCP check](../docs/acceptance.md#curated-claim-sharing)
covers ordinary lookup and revocation without measuring live adoption.
[Applicability checks](../internal/core/applicability.go) revalidate declared dependencies. [Task resume](../internal/core/tasks.go)
rebuilds the selected task from its accepted checkpoint and current evidence.
The same task reader decodes rows for the project-scoped task list and for
individual task reads. [Context](../internal/core/context.go) reuses search
and its optional lookup for a compact preview of a few claims or an explicit
task without binding it. A named lookup keeps a conflicting target and its
conflict partners visible next to the referring claim. [Retention](../internal/core/retention.go) marks
event and turn references lost before deleting selected sessions and
recomputing dependent claims in the same transaction.
Read the [architecture](../docs/architecture.md) for storage and trust boundaries,
and the [acceptance inventory](../docs/acceptance.md) for paired Linux recall
tests, including the optional `question` lookup in the shipped search service and a test-only
comparison of full and shortened claim previews. The [VM handoff eval](../tests/e2e/run.py)
checks an interrupted service migration using a guest-side behavioral scorer.
