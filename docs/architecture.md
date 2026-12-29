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

| Area                                | Start here                                                                          |
| ----------------------------------- | ----------------------------------------------------------------------------------- |
| Commands and service startup        | [cmd/ichnora](../cmd/ichnora/)                                                      |
| MCP tools and wire format           | [MCP bridge](../internal/mcpbridge/), [contract](contract.md)                       |
| Requests, permissions and transport | [server](../internal/server/), [path policy](../internal/policy/)                   |
| Search, tasks and evidence          | [core](../internal/core/), [optional adapters](../internal/evidence/)               |
| Database and migrations             | [store](../internal/store/), [SQL migrations](../internal/store/migrations/)        |
| Development tools and CI            | [Justfile](../Justfile), [scripts](../scripts/), [workflows](../.github/workflows/) |
| Packages and NixOS integration      | [flake](../flake.nix), [Nix definitions](../nix/)                                   |

Run `just demo` to follow the example, or use the [source map](../.tabula/ENTRY.md)
to find related tests. The [operations guide](operations.md) covers the
read-only macOS prototype, socket access and the limits of same-user roles.
