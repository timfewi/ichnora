# Installation options

## Install a Linux archive

You can always [build from source](../README.md#linux-source-build-without-nix).
For a release with prebuilt binaries, download `SHA256SUMS` and the matching
archive from the [same release](https://github.com/timfewi/ichnora/releases)
into an empty directory. Use `amd64` for `x86_64` or `arm64` for `aarch64`.
Replace the version and architecture in this example. Continue only if the
checksum reports `OK` for your archive.

```sh
name=ichnora-vX.Y.Z-linux-amd64
sha256sum --check --ignore-missing SHA256SUMS &&
  tar -xzf "$name.tar.gz" &&
  "./$name/bin/ichnora" version
```

Keep the extracted directory together, including `share/doc/ichnora` with
the licenses. Use the absolute binary path to start the service or add its
`bin` directory to `PATH`. No system SQLite or compiler is needed.
Update the binary to pick up fixes in its bundled libraries.

## Nix on Linux

The flake supports `x86_64-linux` and `aarch64-linux`. Nix supplies the
compiler, Go modules and SQLite library. Enable flakes and run the following commands.

```sh
nix build 'github:timfewi/ichnora'
./result/bin/ichnora version
```

In a checkout, use `nix build .`. In the steps below, use the absolute path to
`result/bin/ichnora` or add `ichnora` to `PATH` with
`nix profile install 'github:timfewi/ichnora'`. Installation does not start the
service or configure your harness.

## Portable Linux executable

Use the portable build for a machine without Nix. On a Linux build host
of the same architecture, run the following in a source checkout.

```sh
nix build .#portable
./result/bin/ichnora version
```

Copy `result/bin/ichnora` and `result/share/doc/ichnora` to the target.
The executable includes SQLite with FTS5 and musl. No additional runtime
packages are required for the core service on Linux with `/proc` mounted.
Use the [standalone configuration](operations.md#standalone-service).
Rebuild or replace the executable to pick up SQLite or C library updates.

## Optional tools

Start with the [standalone configuration](operations.md#standalone-service).
It needs no `tools` block. Tabula can check source-map sections, agent-evidence
can supply excerpts and AST Index can report index freshness. Use file or
JSON field dependencies for built-in checks. [Project Check](executions.md#project-check)
is one optional command you can track. Ichnora's development shell provides
it for this repository's own checks.

## Set up the service and open a project

Choose the [standalone service](operations.md#standalone-service) or the
[optional NixOS module](operations.md#optional-nixos-module), not both for
the same state directory. For standalone use, create the JSON config from the
linked example. Start the service as the same Linux user as your clients.

```sh
ichnora serve --config /home/alice/.config/ichnora/config.json
```

Keep it running. In another terminal, open a Git checkout below a configured
workspace root. The service assigns its scope on the first memory request.

```sh
export ICHNORA_CONFIG=/home/alice/.config/ichnora/config.json
cd /home/alice/code/example
ichnora status
```

Nested repositories get separate projects. Linked Git worktrees share their
main project's memory. For NixOS, use the [module's socket settings and
project policy](operations.md#socket-discovery-and-project-scope)
instead of `ICHNORA_CONFIG`.

## Connect an MCP client or harness

Register a **stdio MCP server** in your harness. Adapt this example to your
client and use your actual binary and agent socket paths.

```json
{
  "mcpServers": {
    "ichnora": {
      "command": "/home/alice/bin/ichnora",
      "args": ["mcp", "--role", "reader"],
      "env": {
        "ICHNORA_SOCKET": "/home/alice/.local/state/ichnora/run/agent.sock"
      }
    }
  }
}
```

Launch the bridge in the intended Git checkout or linked worktree. Check
`memory_status({})` for the expected project and worktree. Restart the
bridge after switching projects. Use `reader,capture` in place of `reader`
only for clients that should write claims and tasks.

See [client setup](operations.md#register-clients) for details. The
CLI and MCP bridge do not require hooks or plugins. For OpenCode upgrades,
see [plugin migration](operations.md#migrate-from-the-opencode-plugin).

Ichnora no longer captures native transcripts. If you used the retired
transcript adapters, follow the [upgrade steps](operations.md#switch-from-native-adapters).
Previously stored source records remain accessible.

If you register an [optional prompt recall hook](operations.md#optional-prompt-recall),
it covers eligible Git checkouts under your workspace roots without project
IDs. The harness sends excerpts to its model provider. Choose roots accordingly,
and set `excluded_projects` (`services.ichnora.excludedProjects` on NixOS) for
paths that must not have scope or recall.
