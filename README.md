# Ichnora

Ichnora gives coding agents a local memory for each Git project. Save a
decision with the file that supports it, resume work in a new session and
see when a change to that file makes the decision stale.

![Ichnora, local memory for coding agents](docs/assets/ichnora-repo-banner.gif)

## See it in action

![A saved decision about port 8080 becomes stale when deploy.toml changes to port 9090](docs/assets/ichnora-decision-demo.gif)

## Quickstart

On Linux, use a non-root account. You need Go 1.26.7 or later, a C compiler
and SQLite development headers with FTS5. The demo also uses Bash, Git,
`realpath` and `jq`. On Debian or Ubuntu with Go already installed, the
other packages are `build-essential libsqlite3-dev bash git coreutils jq`.

```sh
git clone https://github.com/timfewi/ichnora.git
cd ichnora
bash docs/examples/decision-demo.sh --build
```

With [Just](https://github.com/casey/just), use `just doctor` to check your
toolchain and `just demo` to run the same example.

The demo builds a temporary executable, starts a private service and saves
a decision in a sample Git project. Look for `[current]` before the port
changes and `[stale]` afterward. The demo removes its files on exit.
No account, model, Nix or permanent service is required.

## Build and install

### Linux source build without Nix

Use a recent SQLite with FTS5, JSON functions and STRICT tables. Go fetches
the pinned modules on first use.

**SQLite compatibility.** Ubuntu 24.04's SQLite 3.45.1 failed the FTS integrity
check when restoring synthetic backups in CI. Run the following checks before
installing. If the restore test fails, use a newer SQLite or the Nix build.

```sh
sh .githooks/checks/doctor.sh
CGO_ENABLED=1 go build -tags libsqlite3 -o ./ichnora ./cmd/ichnora
./ichnora version
```

Use the absolute binary path or put it on `PATH`. Keep system SQLite installed.

- **Portable Linux** — Check [Releases](https://github.com/timfewi/ichnora/releases)
  for AMD64 or ARM64 archives. See [verification and installation](docs/installation.md).
- **Nix** — Run `nix build .` on Linux and use `./result/bin/ichnora`.
  See [Nix and portable builds](docs/installation.md#nix-on-linux).
- **macOS** — Only the [read-only prototype](docs/operations.md#macos-read-only-prototype)
  is supported.

## Set up the service and open a project

Create the [standalone configuration](docs/operations.md#standalone-service)
with your own absolute paths, or use the [NixOS module](docs/operations.md#optional-nixos-module).
Run one service per state directory. For standalone use, keep this running
as the same non-root user as your clients.

```sh
ichnora serve --config "$HOME/.config/ichnora/config.json"
```

In another terminal, enter a Git checkout under a configured workspace
root. Run these commands to check the project and worktree.

```sh
export ICHNORA_CONFIG="$HOME/.config/ichnora/config.json"
ichnora status
```

## Connect an MCP client or harness

Register the absolute path to `ichnora` as a stdio server. Launch it in the
intended checkout with `ICHNORA_SOCKET` set to the **agent** socket.
Use `mcp --role reader` for lookup or `mcp --role reader,capture` for
explicit writes. Confirm `result.scope` with `memory_status({})` after
connecting or switching worktrees. See [client setup](docs/installation.md#connect-an-mcp-client-or-harness).

## How it works

The CLI and MCP bridge talk to one local service over Unix sockets.
The service searches SQLite with FTS5 and checks evidence when you read
a claim. A matching file digest shows the file is unchanged. Check the
claim itself before relying on it.

Ichnora makes no model calls and collects no native transcripts. An
[optional recall hook](docs/operations.md#optional-prompt-recall) can send
excerpts through your harness to its model provider. Choose workspace roots
and exclusions carefully. Roles cannot isolate processes running as your user.

## Agent workflow

Start with `ichnora --instructions` or the [agent guide](docs/agent-workflow.md).
After confirming scope, try `ichnora context "deployment port"` or
`ichnora resume TASK_ID`. The [memory skill](skills/ichnora-memory/SKILL.md)
covers the equivalent MCP calls.

## Documentation

- [Architecture and source map](docs/architecture.md)
- [Operations, upgrades and backups](docs/operations.md)
- [Moved checkouts and interrupted work](docs/continuity.md)
- [CLI and MCP contract](docs/contract.md) and [tracked checks](docs/executions.md)
- [Changelog](docs/CHANGELOG.md) and [private security reports](.github/SECURITY.md)

## Finding your way around the code

Start with [main.go](cmd/ichnora/main.go). It passes the arguments to
[cli.Run](internal/cli/cli.go), where you can look up a command by name.

```text
cmd/ichnora/       Executable entry point and release checks
internal/
  cli/             Terminal commands and flags
  mcpbridge/       MCP tools for agents
  service/         Service startup, shutdown and offline restore
  server/          Socket clients and request handling
  core/            Search, saved decisions, tasks and project rules
  store/           SQLite storage and migrations
tests/integration/ Tests that exercise multiple packages together
```

For example, `ichnora search --limit 5 SQLite` reads `--limit` in
[cli/memory.go](internal/cli/memory.go). The service checks its range in
[core/search.go](internal/core/search.go). The [source map](docs/architecture.md#where-to-make-changes)
links commands to their implementations and tests.

## Development

From a Linux checkout with the build prerequisites and Git, run

```sh
export CGO_ENABLED=1
go vet -tags libsqlite3 ./...
go test -tags libsqlite3 -count=1 ./...
```

Or use `just check` for formatting checks, vet and tests.

To commit, enable the Git hooks once per clone. They need Bash and Python 3,
run the same checks and raise the version.

```sh
git config core.hooksPath .githooks
```

Just and Nix are optional. See [Contributing](.github/CONTRIBUTING.md) for
the version rules, the Nix checks and release preparation.

## License

[Apache-2.0](LICENSE). Third-party components retain their
[upstream licenses](LICENSES/) and [notices](THIRD_PARTY_NOTICES.txt).
