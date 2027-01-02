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

In the [demo](examples/decision-demo.sh), the [server](../internal/server/server.go)
checks the peer. On Linux, [enrollment](../internal/core/enrollment.go)
uses its working directory and the configured roots. The CLI saves a decision
and links it to a task. On resume, [applicability checks](../internal/core/applicability.go)
compare the digest of `deploy.toml` with the one recorded at capture.
An edit makes the old decision stale. The review view explains why.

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

## Tracked checks

The [CLI](../internal/cli/run.go) launches the command. The service keeps
[execution state](contract.md#executions) per worktree, independently of
task revisions. Only capture clients may declare watches. A reported pass
describes the caller's command, which could be a no-op. Use non-sensitive
names and paths. They enter state and backups alongside fingerprints,
times, outcomes and check summaries. Arguments, environment and terminal
output stay out.

### What changes invalidate a run

Content watches hash bytes and Linux modes. Directories include hidden
and ignored entries, sorted by raw name. Each hash starts with
`ichnora/1 KIND` and LF. Append the basename byte count, basename and mode,
each followed by a colon. Then append file size and a colon followed by
file bytes, or child count and a colon followed by recursive records.
Numbers are decimal. The result is `KIND/v1:` and lowercase SHA-256 hex.
The root name participates. Progress watches sample inode, size and
modification time without reading log contents.

Use clean, worktree-relative paths up to 1,024 encoded bytes. Linux
`openat2` and procfs pin entries and reject links and mount crossings.
A tree allows 4,096 descendants, 32 levels and 16 MiB of content.
Excluded files, nested checkouts, unsupported entries, read errors and
concurrent metadata changes make observations unusable. An unhealthy
explicit input prevents launch.

The service samples inputs at start, heartbeat, finish and on relevant
reads. A change and revert between samples can escape detection. Once
observed, a difference, unavailable input or removed watch invalidates
the run permanently. The first difference in declaration order wins.
A checkpoint digest can match again after a revert.

### Waiting and recovery

Observations serialize per worktree. Each operation samples a path and
kind once for all dependent runs. Waiters subscribe before releasing the
lock. Starts, finishes and invalidations wake them. A lease renewal alone
does not. At most 28 of 32 request slots serve job queries. Admission
after a burst waits up to 200 ms. Idle polling backs off from 250 ms to
two seconds and holds no lock or transaction.

One atomic row per worktree holds 32 runs, 16 named watches and 16 inputs
per run within 2 MiB. The oldest started finished run is evicted first.
If all slots are running, a new start returns `busy`. A task-bound
[recorded run](contract.md#recorded-runs) leaves a marker beyond eviction.

Each wrapper has a random execution ID and private renewal token. The
service stores only its hash. On supported Linux kernels it holds up to
256 `SO_PEERPIDFD` handles to detect wrapper loss. Heartbeats every
10 seconds renew a 45-second lease. After a short service restart, a
heartbeat can reattach the handle. Expiry, excessive clock rollback or
restore interrupts unfinished runs on observation. Detection time is
recorded. The child may still be running. Check its effects before retrying.
A lost start reply prevents launch. A failed finish warns and preserves
the child exit code. Repeating an identical retained finish is safe.

### Checkflow

At the checkout root, `ichnora run verify -- checkflow fast --json` can
read the `fast` or `full` profile of a v2 or v3
`.githooks/checks/config.json` manifest (up to 1 MiB). Files and trailing-slash
directories in `input_paths` augment explicit inputs for that run. The
manifest itself participates. A refresh shares up to 16 distinct automatic
observations. Missing, ambiguous, denied or excessive declarations leave
coverage unknown. Even complete declarations can miss indirect inputs.

The CLI forwards stdout and decodes up to 1 MiB of version 1 JSON. It
keeps the verdict and up to 64 names, statuses, durations and return codes.
An unusable report, a pass without a successful check, a passing check
with nonzero exit or a process status mismatch leaves applicability unknown
unless already stale. Plain runs record the process outcome. Plans supply
no verification.

### Offline comparisons

- [Execution benchmark](../tests/execution_benchmark.py) compares a baseline
  Ichnora binary, Juggler and the current binary on a synthetic checkout.
  Pass the three paths in order and add `--wait` for idle and concurrent
  waits. See the script for sampling, limits and optional baselines.
- [Sidekick replay](contract.md#offline-evaluation) exercises working-set
  recovery. From a Linux checkout, set `ICHNORA_SIDEKICK_EVALUATION=fixture`
  for a synthetic selector. Modes are `off`, `shadow` and `assist`.

```sh
ICHNORA_SIDEKICK_EVALUATION=fixture ICHNORA_SIDEKICK_MODE=assist \
  ICHNORA_SIDEKICK_REVISION="$(git rev-parse HEAD)" \
  just test -v -timeout=75s -run '^TestSidekick(FIFO|Replay|Delivery|Signals|Progress|Protocol)$'
just test -v -timeout=75s -run '^TestSidekick(Handoff|Envelope|Policy.*|Claim.*|Selections.*)$'
```

Keep the printed metrics file private and remove it after inspection.
For an optional local selector, set `ICHNORA_CONTEXT_SELECTOR_RUNNER` to
the absolute path of a trusted executable and start with
`ICHNORA_SIDEKICK_EVALUATION=local` and `ICHNORA_SIDEKICK_MODE=shadow`.
Only the replay test calls it.
