# How Ichnora handles a request

One executable provides the CLI, MCP bridge and local service. A harness
starts the bridge in a checkout. The bridge and CLI both send requests to
the service, which owns the database.

```text
Harness ── stdio ── MCP bridge ──┐
                                ├── Unix socket ── service ── SQLite / FTS5
Terminal ── CLI ────────────────┘                    │
                                                     └── checkout evidence
```

## From a decision to a stale result

1. **Find the checkout.** The [server](../internal/server/server.go) checks
   the local peer. On Linux the service derives scope from the caller's
   working directory. [Enrollment](../internal/core/enrollment.go) applies
   the configured workspace roots and exclusions. Linked worktrees share
   project memory but have distinct identities.
2. **Save a claim.** In the [demo](examples/decision-demo.sh), the CLI
   submits a decision about port 8080. It names `deploy.toml` as both the
   supporting source and a dependency. The [core](../internal/core/claims.go)
   records the claim and the [store](../internal/store/store.go) persists it.
3. **Resume.** A [task checkpoint](../internal/core/tasks.go) references
   the decision and the next step. A new client can retrieve that checkpoint
   without a transcript.
4. **Recheck.** After the demo changes the port to 9090, the file digest
   differs. [Applicability checks](../internal/core/applicability.go) mark
   the decision stale. The review view still shows the record and why it
   changed. A matching digest alone cannot prove a claim is true.

## Where to make changes

[main.go](../cmd/ichnora/main.go) starts the program. Follow a command from
[cli.Run](../internal/cli/cli.go) to the file in the second column. For a
request to the service, follow the operation name through
[server.go](../internal/server/server.go) to the implementation in the third
column. MCP tools reach the same operations through the
[MCP bridge](../internal/mcpbridge/).

| Command                        | CLI arguments                          | Implementation                                                                                                                 | Example test                                                  |
| ------------------------------ | -------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------ | ------------------------------------------------------------- |
| `search`, `read`               | [memory.go](../internal/cli/memory.go) | [search.go](../internal/core/search.go), [ranking](../internal/core/search_rank.go)                                            | [Search](../tests/integration/search_regression_test.go)      |
| `capture`, `update`            | [memory.go](../internal/cli/memory.go) | [claims.go](../internal/core/claims.go)                                                                                        | [Writes](../tests/integration/writes_test.go)                 |
| `context`, `evidence`          | [memory.go](../internal/cli/memory.go) | [context.go](../internal/core/context.go), [evidence.go](../internal/core/evidence.go)                                         | [Context](../tests/integration/context_test.go)               |
| `task`, `resume`, `recover`    | [tasks.go](../internal/cli/tasks.go)   | [tasks.go](../internal/core/tasks.go), [recover.go](../internal/core/recover.go)                                               | [Recovery](../tests/integration/recover_test.go)              |
| `run`, `jobs`, `wait`          | [jobs.go](../internal/cli/jobs.go)     | [local process](../internal/cli/run.go), [executions.go](../internal/core/executions.go), [jobs.go](../internal/core/jobs.go)  | [Executions](../tests/integration/execution_test.go)          |
| `enroll`, `share`, `retention` | [admin.go](../internal/cli/admin.go)   | [enrollment](../internal/core/enrollment.go), [sharing](../internal/core/share.go), [retention](../internal/core/retention.go) | [Project scope](../tests/integration/automatic_scope_test.go) |
| `serve`, `restore`             | [cli.go](../internal/cli/cli.go)       | [serve.go](../internal/service/serve.go), [restore.go](../internal/service/restore.go)                                         | [Restore](../tests/integration/restore_regression_test.go)    |

### Shared code

- **Arguments and output:** [command.go](../internal/cli/command.go) handles
  common flags, input limits and service calls. [usage.go](../internal/cli/usage.go)
  provides the help text.
- **Request and response formats:** [contract](../internal/contract/) defines
  the Go types. The [protocol reference](contract.md) describes the fields.
- **Configuration and file access:** [config](../internal/config/) loads
  settings, [policy](../internal/policy/) checks paths and
  [evidence](../internal/evidence/) contains optional adapters.
- **Database:** [store](../internal/store/) manages SQLite and the
  [SQL migrations](../internal/store/migrations/).

### Tests and development tools

Keep tests of one package beside its code in `*_test.go` files. For a workflow
that needs the CLI, MCP or a running service together, use
[tests/integration](../tests/integration/). Its [test environment](../tests/integration/harness_test.go)
starts a service with temporary sockets and synthetic projects. Shared sample
files live in [testdata](../tests/integration/testdata/).

[Justfile](../Justfile) lists development commands. [scripts](../scripts/) and
[workflows](../.github/workflows/) handle checks and releases. [flake.nix](../flake.nix)
and [nix](../nix/) define packages and NixOS integration. [skills](../skills/)
contains instructions for agents that use Ichnora.

Run `just demo` to follow the example. The [operations guide](operations.md) covers the
read-only macOS prototype, socket access and the limits of same-user roles.
