# Operations

Ichnora runs as the same Linux user as its clients. Choose either the standalone
service or the NixOS module below, not both against the same state directory.
All `/home/alice` paths are synthetic examples: replace them with your own
absolute paths. No private integration repository or optional evidence tool is
required.

## Build or install

Use the [README build instructions](../README.md#build-and-install). The examples
below assume `ichnora` is on `PATH`; alternatively use the absolute path to
`result/bin/ichnora`. Building or installing alone activates nothing.

## Standalone service

Create `/home/alice/.config/ichnora/config.json` with:

```json
{
  "state_dir": "/home/alice/.local/state/ichnora",
  "agent_socket": "/home/alice/.local/state/ichnora/run/agent.sock",
  "admin_socket": "/home/alice/.local/state/ichnora/run/admin.sock",
  "workspace_roots": ["/home/alice/code"],
  "session_sources": {}
}
```

Create the configuration's parent directory first. The workspace directory and
projects must exist before service startup. Configured workspace and transcript
roots that do not exist at startup are omitted; restart after creating them or
changing configuration. Paths in JSON must be absolute (`~` is not expanded).
The state directory must be outside all workspace roots and the Nix store; the
service creates it with mode 0700 and its sockets with mode 0600.

Start it in a terminal as Alice, not root:

```sh
ichnora serve --config /home/alice/.config/ichnora/config.json
```

Keep this process running while using clients in another terminal. Stop with
Ctrl-C. For persistent operation, use a service manager running the same command
as the same user, or the module below. A fresh database has no enrolled projects.
The empty `session_sources` allows manual claims/tasks but no transcript files.

To permit Claude Code or Codex transcripts later, replace `session_sources` with
only the existing roots you intend to allow, then restart:

```json
{
  "claude": ["/home/alice/.claude/projects"],
  "codex": ["/home/alice/.codex/sessions"]
}
```

These are permissions, not a recursive import request. OpenCode's plugin forwards
messages directly rather than scanning a native transcript directory. Optional
`tools`, `environment_descriptor` and `limits` fields are defined in
[`internal/config/config.go`](../internal/config/config.go); the default resource
limits and protocol are in [Contract](contract.md).

## macOS read-only prototype

The standalone prototype uses one local SQLite/FTS5 service and separate agent
and operator Unix sockets, with no listener on the network. The Linux flake and
NixOS module remain Linux-only. Native build and runtime verification are
required before treating this as supported on macOS.

Use a current macOS SDK and Clang (Xcode Command Line Tools), a native Go
matching `go.mod`, and a native SQLite library built with FTS5. For example,
with an already-installed Homebrew SQLite, `brew --prefix sqlite` identifies the
installation to substitute for `SQLITE_PREFIX` below. Apple's default SQLite
is not assumed to have FTS5. Run the following in a native macOS terminal or on
a native `macos-*` Actions runner, with an absolute `SQLITE_PREFIX`:

```sh
export GOTOOLCHAIN=local CGO_ENABLED=1 CC=clang
export CGO_CFLAGS="-I$SQLITE_PREFIX/include"
export CGO_LDFLAGS="-L$SQLITE_PREFIX/lib -Wl,-rpath,$SQLITE_PREFIX/lib"

# Build evidence: record the OS/architecture, SDK, Go and linked SQLite.
sw_vers
uname -m
xcrun --show-sdk-version
go version
go build -tags libsqlite3 -o "$TMPDIR/ichnora" ./cmd/ichnora
otool -L "$TMPDIR/ichnora"

# Runtime evidence: run the synthetic service, CLI and stdio bridge scenario.
go test -tags libsqlite3 ./cmd/ichnora -run '^TestReadOnlyPrototype$' -count=1 -v
```

To set up a standalone synthetic instance manually, use the configuration
above with `read_only_worktree` set to the absolute path of one existing
worktree (e.g. `/Users/alice/code/alpha` under the configured workspace root).
Keep both socket parent directories private, mode 0700, and their paths short
(macOS Unix socket paths have a 103-byte limit). Do not configure transcript
roots, missing-project pruning or external evidence tools. Start `serve` as the
same non-root user as the CLI and bridge. Use `ichnora enroll --config CONFIG
WORKTREE` from the operator terminal and record its `id` and `roots[].worktree`
for the selected path. Before enrollment there is no agent scope. The operator
can seed a synthetic file-backed claim by running `ichnora capture --socket
ADMIN_SOCKET` from its enrolled worktree. Hooks and historical ingestion are
unavailable on both sockets. The agent socket permits status, search, read,
evidence and resume, not writes or administration. Keep the admin socket out
of agent configuration; the roles do not isolate processes running as the same
user.

Launch `ichnora mcp --socket AGENT_SOCKET` from the bound worktree. Before any
lookup, call `memory_status({})`; compare `result.scope.project_id` and
`result.scope.worktree` with the enrollment, or use `ichnora status --socket
AGENT_SOCKET` from the same directory. The server requires both the bound root
and a matching enrolled worktree for the kernel-observed client directory. An
argument or environment variable with a path cannot authorize another scope.

When changing worktrees, disconnect the old MCP bridge. Stop the service and
change `read_only_worktree` in operator configuration, then restart it (one
state directory is locked by one service at a time). Start a new MCP bridge
with its process working directory inside the newly selected worktree and
repeat the status check. A missing scope, mismatched ID or refusal means use the
checkout instead. Even another worktree mapped to the same project cannot use
the old binding. A replaced worktree directory requires a service restart and
operator recheck. Existing project-level claim and sharing rules are unchanged.

## Cleanup of removed projects

Optional `prune_missing_projects: true` enables service-owned cleanup at startup
and once per minute. The NixOS equivalent is
`services.ichnora.pruneMissingProjects = true`; the default is false.

Cleanup removes enrollment, claims, tasks and captured session projections only
when every registered project/worktree root is absent beneath an available,
canonical workspace. Existing roots, filesystem errors and symlink aliases are
preserved. Roots are checked again inside the deletion transaction. A registered
worktree that still exists keeps the project's memory. Moving a project without
updating its root mapping also makes its former path absent.

Deletion uses retention tombstones, so old sessions cannot resurrect removed
memory. Native transcripts and backups are not deleted; the physical-erasure
limits of retention still apply. No collection or enrollment is enabled by this
option, and clients receive no new deletion operation.

## Optional NixOS module

Add the source flake to your system flake's `inputs`:

```nix
ichnora.url = "github:timfewi/ichnora";
```

Include this module in your existing `nixpkgs.lib.nixosSystem` `modules` list,
where `inputs` is your flake's inputs argument:

```nix
{
  imports = [ inputs.ichnora.nixosModules.default ];

  services.ichnora = {
    enable = true;
    user = "alice"; # An existing account; clients must use this UID.
    stateDir = "/home/alice/.local/state/ichnora";
    workspaceRoots = [ "/home/alice/code" ];
    sessionSources = {}; # Add only the transcript roots you explicitly permit.
  };
}
```

The module installs the package and defines `ichnora.service` with private
networking, Unix-only sockets, a private runtime directory and read-only home
access except for the state directory. It does not create the operator account,
enroll projects or register harness hooks. Review and activate your own NixOS
configuration using your normal deployment process; activation is a separate
operator action, not a result of `nix build`.

The default sockets are `/run/ichnora/agent.sock` and
`/run/ichnora/admin.sock`; override `agentSocket` and `adminSocket` together with
client configuration if needed. `systemctl status ichnora` and
`journalctl -u ichnora` show service health. `systemctl cat ichnora` shows the
`ExecStart` configuration path needed for offline restore. The generated config
is in the Nix store, so never put secret data in module settings.

For the NixOS module, use dedicated private socket directories below `/run` or
within `stateDir`. Runtime directories are created with mode 0700 for the service
user; shared directories and paths containing `.` or `..` are rejected.

## Socket discovery and enrollment

Client precedence is the command's `--socket` / `--admin-socket` flag, then
`ICHNORA_SOCKET` / `ICHNORA_ADMIN_SOCKET`, then the loaded configuration. The
config path is `--config`, then `ICHNORA_CONFIG`, then
`$XDG_CONFIG_HOME/ichnora/config.json` (or `~/.config/ichnora/config.json`). With
no configured sockets, defaults are `$XDG_RUNTIME_DIR/ichnora/{agent,admin}.sock`;
if that variable is unset, both socket paths must be configured explicitly.
A missing config file yields defaults and no permitted roots, not enrollment.

For the standalone example, in the client terminal:

```sh
export ICHNORA_CONFIG=/home/alice/.config/ichnora/config.json
```

The NixOS module exports both socket variables in login sessions. Start a new
login session after activation, or set the configured paths explicitly:

```sh
export ICHNORA_SOCKET=/run/ichnora/agent.sock
export ICHNORA_ADMIN_SOCKET=/run/ichnora/admin.sock
```

Do not mix stale socket variables with a different config: the variables win.
For either setup:

```sh
ichnora discover                          # candidate repositories, not content import
ichnora enroll /home/alice/code/example   # automatic collection and recall remain off
ichnora projects
cd /home/alice/code/example
ichnora status
ichnora task create --title "Review parser behavior"
ichnora search
```

Run scoped CLI commands and MCP bridges from the enrolled project directory.
The service uses the connecting process's Linux peer credentials and working
directory, not a request's project name. Enroll a project _below_ a workspace
root, not the workspace root itself. Nested repositories enroll separately;
map additional worktrees with `enroll PATH --worktree-of PROJECT_ID`.

If the MCP bridge's scope is uncertain, call `memory_status` with `{}` and
check `result.scope.project`. If `result.scope` is null, read `result.scope_gap`.
For a missing or mismatched scope, launch the bridge from the intended enrolled
project or mapped worktree before searching. A separate shell's working
directory has no effect on a running bridge. For a small search, set `limit`
and omit `max_bytes` to use the 8192-byte default. Explicit budgets range
from 1024 through 262144 bytes.

Manual `capture` (JSON on stdin), `task` and `resume TASK_ID` are explicit client
operations and do not require automatic collection. Their request fields are in
[Contract](contract.md). To opt into future hook-driven collection:

```sh
ichnora enroll /home/alice/code/example --collect
ichnora policy --harness claude /home/alice/.claude/projects/example/session.jsonl
```

The policy command requires an actual permitted file; the path above is an
example. Enrollment alone does not register hooks. Re-enrollment replaces both
`collect` and `recall` flags: repeat every option you want to keep. To opt into
both collection and automatic recall, use `enroll PATH --collect --recall`.
To turn both off while retaining manual access, re-enroll without either flag.
`withdraw PROJECT_ID` disables project access and ingestion but retains history;
it is not deletion.

## Record an improvement attempt

Choose a stable problem key for a recurring diagnosis and a fresh attempt key
for each trial. In an enrolled project, record the intervention and its expected
effect before evaluating it. After the evaluation, point the outcome at the
project-relative result file. The service records its worktree, path and SHA-256
digest. Each history page preserves the original prediction and any observed
outcome, including an unsuccessful one.

```sh
ichnora sim propose parser-cache ttl-v1 --cause "The parser reused an old result" \
  --change "Expire entries after one second" --prediction "Both invalidation cases pass" \
  --context "Synthetic cache suite v1, two cases"
# Run the evaluation and write its result to checks/cache.txt.
ichnora sim observe parser-cache ttl-v1 --outcome "1/2 passed, the immediate retry failed" \
  --evidence checks/cache.txt
ichnora sim history parser-cache
```

Retry with the same keys and inputs to acknowledge the same proposal or
observation. Changed inputs require a new attempt key. Continue a history
page with `--offset` set to its `next_offset`. Set `--max-bytes` to retrieve
a record larger than the current response budget. These explicit operations
use the agent socket and work with automatic collection and recall disabled.

## Review and reuse a claim

Run `ichnora search "" --view review` in the target worktree. Inspect a
result with `ichnora evidence CLAIM_ID`, then find its direct derivatives
with `ichnora search "" --view all --derived-from CLAIM_ID`. A file digest
answers whether the bytes match. For a specific setting, record the value
you actually observed. For example, run this in a project whose
`settings.json` contains the numeric field `port` set to 9200.

```sh
ichnora capture <<'JSON'
{"claims":[{"kind":"observation","title":"The configured port is 9200","support":[{"kind":"json_field","path":"settings.json","field":"port","value":"9200"}],"depends":[{"kind":"json_field","path":"settings.json","field":"port","value":"9200"}]}]}
JSON
```

After rechecking a changed fact, capture its replacement with the old ID in
`supersedes`. Revisit the derivatives against the new evidence individually.
To record a lesson from several trials, use a summary with one
`{"kind":"attempt","ref":"problem/attempt"}` support per observed trial.
State where the lesson applies, include counterexamples and give it a testable
dependency. Searching and reviewing do not renew a claim.

## Register clients and hooks explicitly

Configure your harness's stdio MCP server entry to launch the installed binary
with arguments `mcp --role reader` for read-only access, or
`mcp --role reader,capture` for explicit writes. Give it `ICHNORA_SOCKET` and a
working directory inside the enrolled project. These are command/argument values,
not a universal harness configuration schema. No MCP server registration is
performed by the package or service module.

Run `ichnora --instructions` for the agent guide built into your CLI version.
It needs no service or installed skill and does not write to disk. The MCP
bridge sends the same guide at startup. Use `ichnora --help` for the command
list.

For more detailed examples, the optional
[`ichnora-memory` skill](../skills/ichnora-memory/SKILL.md) covers claim
validation, task handoffs and repeated trials. Link the directory into the
harness's skill directory,
for example `~/.claude/skills/ichnora-memory`. Flake consumers get its path as
`lib.skills.ichnora-memory`. The package and the service module install no
skill.

For Claude Code and Codex command hooks, register
`ichnora hook claude --no-context` or `ichnora hook codex --no-context` for the
supported events listed in [Adapters](adapters.md#hook-registration). Use an
absolute executable path if the harness does not inherit your `PATH`. Preserve
existing hooks and any native approval/trust workflow. The harness supplies
native JSON on stdin; do not replace it with a project name. Start capture-only.

OpenCode can use Ichnora through the local `ichnora mcp` server without a plugin.
The MCP tools let the agent search memory, capture claims and resume tasks.
This setup does not automatically collect OpenCode transcripts or inject context.

For automatic collection or recall in OpenCode, load the installed
`share/ichnora/opencode` plugin directory using
the inspected V2 plugin interface. Pass `ICHNORA_SOCKET` and set
`ICHNORA_HOOK_CONTEXT=off` for capture-only operation. A source-tree plugin also
needs `ICHNORA_BIN` set to the absolute built executable. Consult the documented
[OpenCode compatibility limits](adapters.md#known-limits) before enabling it.

Choose one automatic recall owner. To let Ichnora inject context, explicitly
enroll with `--recall`, remove `--no-context` and unset `ICHNORA_HOOK_CONTEXT=off`
for its hooks/plugin. Disable competing native automatic memory (the inspected
interfaces are Claude Code `autoMemoryEnabled` and Codex `features.memories`).
Do not assume this is configured for you. A hook's fail-open behavior keeps a
harness running when Ichnora is unavailable; inspect `status` for actual coverage
rather than treating a successful hook exit as proof of ingestion.

Only expose the agent socket to restricted agent runtimes. The admin socket and
state directory must remain outside their filesystem view. This is not protection
from an unrestricted process with the same UID: it can reach either socket or
change directories. There is no TCP listener or network fallback.

## Historical import and retention

These are owner/admin operations. Preview only files you explicitly choose from
a configured transcript root; their projects must be enrolled:

```sh
ichnora import preview --harness claude /home/alice/.claude/projects/example/session.jsonl
ichnora import apply --harness claude --confirm TOKEN /home/alice/.claude/projects/example/session.jsonl

ichnora retention preview --selector session --target SESSION_ID
ichnora retention apply --selector session --target SESSION_ID --confirm TOKEN
```

Replace `TOKEN` with the corresponding preview's confirmation token and
`SESSION_ID` with an actual `ses_...` identifier. Review affected records before
applying; changes can invalidate a token. If an import reaches its bounded
per-request read limit, it returns an error instead of claiming completion; run
preview and apply again to continue from its saved cursor. A stable final JSONL
record without a newline is included. `reconcile` advances known transcript
cursors; it is not a blanket historical scan. Automatic retention is disabled.

To forget a claim together with its linked restatements, use
`ichnora retention preview --selector claim-tree --target CLAIM_ID`. Inspect
`selected_claims` before applying the same selector and token. This selection
follows claim-support links within the target's project and accepts up to
1,000 claims. A summary drawing on several sources is selected in full.
Unrelated claims survive. Direct derivatives in other projects are reported
as losing support and keep their text. Free-text copies without links,
checkpoints, source files and backups require separate review. A failed WAL
checkpoint is reported in the apply result; logical deletion stays committed,
but deleted content may remain in the WAL until checkpoint succeeds. Use the
single-claim selector when historical derivatives should remain readable.

## Backup and restore

Backups require an existing writable directory outside workspace roots and the
Nix store, and a destination that does not exist. A path inside `stateDir` also
works with the NixOS module's write restrictions:

```sh
ichnora backup /home/alice/.local/state/ichnora/backup.db
```

Copy the resulting private snapshot to a suitably protected backup location.
To restore, stop the service first (Ctrl-C for the foreground service, or
`sudo systemctl stop ichnora` for NixOS). Run as the service user with its exact
configuration:

```sh
ichnora restore --config /home/alice/.config/ichnora/config.json /home/alice/.local/state/ichnora/backup.db
```

For NixOS, substitute the config path from `systemctl cat ichnora`, then restart
with `sudo systemctl start ichnora`. Restore takes the service's state lock,
creates a private SQLite snapshot of the selected backup, and validates and
migrates that snapshot before replacing the current database. It preserves a
self-contained `ichnora.db.previous-*` snapshot of the current state, including
committed WAL records left by a crashed service. If SQLite reports that the
current database is corrupt, a private `ichnora.db.previous-*` directory retains
its original database and sidecar bytes instead; this copy is recovery material,
not a verified SQLite backup.

Replacement is one atomic rename: interruption leaves either the current or the
restored database at the canonical path. Files and containing directories are
synchronized before success is reported. Interrupted attempts may leave private
`.ichnora-restore-*` staging directories; these do not block a retry while the
canonical database exists. If the canonical database is missing and restore
artifacts remain, service startup refuses to create an empty database. Run
`restore` with the selected verified backup before starting the service.

Backups, previous databases and interrupted staging directories retain
subsequently deleted data; handle those copies separately. Secure deletion does
not guarantee erasure from snapshots, copy-on-write filesystems or physical media.

Schema 3 adds project-scoped improvement attempts to schema 2’s versioned
message support identities. After migration, older binaries refuse this database; rolling back the binary
requires a compatible backup from before migration. Legacy source references
remain readable by this version.

## Development and optional integration checks

Run the [development gates](../README.md#development) in the development shell.
The ordinary suite uses synthetic data. Optional installed-tool checks are:

```sh
ICHNORA_LIVE_TOOLS=1 go test -tags libsqlite3 ./cmd/ichnora -run '^TestLiveComposition$' -count=1
ICHNORA_OPENCODE_RUNTIME=/absolute/path/to/opencode go test -tags libsqlite3 ./cmd/ichnora -run '^TestOpenCodePluginInEmbeddedRuntime$' -count=1
```

The first requires `tabula`, `agent-evidence` and `ast-index` on `PATH`; they are
optional, not core setup prerequisites. The second needs an OpenCode executable
that supports its embedded runtime's `BUN_BE_BUN=1` mode, not a restricted
launcher. It supplies a stand-in plugin context; it does not test the real plugin
loader or a live model conversation. See [Acceptance](acceptance.md) for coverage
and remaining limits. Keep all runtime data and measurement output out of Git.
