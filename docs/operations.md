# Operations

[Build the binary](../README.md#build-and-install) and choose one service per
state directory. Run clients and service as the same non-root user. Substitute
your own absolute paths for the examples below.

## Standalone service

Create `/home/alice/.config/ichnora/config.json` with:

```json
{
  "state_dir": "/home/alice/.local/state/ichnora",
  "agent_socket": "/home/alice/.local/state/ichnora/run/agent.sock",
  "admin_socket": "/home/alice/.local/state/ichnora/run/admin.sock",
  "workspace_roots": ["/home/alice/code"],
  "excluded_projects": ["/home/alice/code/private"]
}
```

Create the configuration's parent directory first. Projects can be created
after startup. Configured workspace roots
that do not exist at startup are omitted; restart after creating them or
changing configuration. Paths in JSON must be absolute (`~` is not expanded).
The state directory must be outside all workspace roots and the Nix store; the
service creates it with mode 0700 and its sockets with mode 0600.

Start it in a terminal as Alice, not root:

```sh
ichnora serve --config /home/alice/.config/ichnora/config.json
```

Keep the service running. See [configuration fields](../internal/config/config.go)
for optional tools, environment descriptors and [limits](contract.md#limits).

### Optional evidence tools

The standalone example runs with all adapters disabled. `ichnora status`
reports availability in `result.evidence_tools`. A missing executable or
an incomplete AST configuration also produces a gap. To enable a tool, set its
absolute path under `tools` in the configuration and restart the service.

| Setting                    | Optional capability                                | Behavior without it                       |
| -------------------------- | -------------------------------------------------- | ----------------------------------------- |
| `tabula`                   | Recheck a referenced source-map section            | Bound Tabula dependencies are unknown     |
| `agent_evidence`           | Fetch digest-guarded file excerpts                 | Ichnora still compares file digests       |
| `ast_index` and `ast_root` | Report AST index freshness for the configured root | AST dependencies still compare file bytes |

For ordinary file, JSON field and Git revision checks the service uses its
own readers. `ichnora run` executes the command you supply. Install
`project-check` only if you want to run that command. Its structured output
and manifest hints are [optional](executions.md#project-check).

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
    excludedProjects = [ "/home/alice/code/private" ];
  };
}
```

The module installs a system service with Unix sockets and private networking.
Keep secrets out of module settings because the generated config enters the
Nix store. After activation, start a new login session for the socket variables.
Check `systemctl status ichnora` and `journalctl -u ichnora` for problems.

## Socket discovery and project scope

Client precedence is the command's `--socket` / `--admin-socket` flag, then
`ICHNORA_SOCKET` / `ICHNORA_ADMIN_SOCKET`, then the loaded configuration. The
config path is `--config`, then `ICHNORA_CONFIG`, then
`$XDG_CONFIG_HOME/ichnora/config.json` (or `~/.config/ichnora/config.json`). With
no configured sockets, defaults are `$XDG_RUNTIME_DIR/ichnora/{agent,admin}.sock`;
if that variable is unset, both socket paths must be configured explicitly.
An absent default config file yields defaults and no permitted roots.
A path selected by `--config` or `ICHNORA_CONFIG` must exist when used.
The CLI rejects explicitly empty config and socket path flags.
Restore always requires an existing configuration. Use distinct socket
paths and a UTF-8 JSON object with unique fields.

The NixOS module defaults to `/run/ichnora/{agent,admin}.sock`.
Clear stale socket variables when switching services.

Run `ichnora status` in the intended checkout. Linux uses the connecting
process's working directory. The service checks the socket peer's process
handle before and after reading the path. Only kernels without `SO_PEERPIDFD`
use a start-time comparison alone. That fallback cannot detect PID reuse
before the first sample at accept. Failed identity checks yield no project
scope.

The nearest Git checkout below a configured root enrolls on first use.
Linked worktrees share the allowed main checkout's project but have
distinct worktree IDs. Nested repositories enroll separately.
Use `ichnora discover` for inventory and `ichnora enroll PATH` for manual mapping.

- `excluded_projects` blocks a path and descendants, including linked worktrees
  of an excluded main checkout. Restart after config changes.
- `ichnora withdraw PROJECT_ID` suspends access until explicit re-enrollment.
  Both exclusions and withdrawal preserve data.
- Share only a reviewed statement and metadata with a consenting project.
  Use `ichnora share CLAIM_ID --to PROJECT_ID` and `ichnora revoke SHARE_ID`.
  [Sharing policy](../AGENTS.md#curated-cross-project-sharing-pilot) applies.
  When revoking older shares, check the response for `remaining_grant_id`.
  Earlier releases could issue multiple grants for the same claim and
  recipient. To remove all access, repeat `ichnora revoke` with each remaining
  ID until none is reported.

## Register clients

Launch `ichnora mcp --role reader` or `ichnora mcp --role reader,capture` over
stdio with `ICHNORA_SOCKET` inside the intended worktree. Confirm project and
worktree in `memory_status({})` under `result.scope`. On mismatch restart
the bridge in the correct checkout. Changing shell directories leaves an
existing bridge in its original scope. See `ichnora --instructions` for usage.

Expose only the agent socket to restricted clients. Keep the admin socket and
state directory outside their view. Roles provide no isolation from arbitrary
processes with the service UID.

### Migrate from the OpenCode plugin

Remove the Ichnora entry from `plugins` before upgrading to 0.17. The package
no longer installs `share/ichnora/opencode`. Keep any existing Ichnora MCP
registration. Otherwise register the command above as a
[local MCP server](https://opencode.ai/docs/mcp-servers/#local).
Restart OpenCode in the checkout, verify `memory_status({})` and request
`memory_context` with a focused query. The agent now requests memory explicitly.
No plugin appends excerpts to each prompt.

## macOS read-only prototype

Use native Go as specified in [go.mod](../go.mod), Clang and SQLite with
FTS5. With the Xcode command line tools and Homebrew installed, run

```sh
brew install sqlite
sqlite_prefix=$(brew --prefix sqlite)
export CC=clang CGO_ENABLED=1
export CGO_CFLAGS="-I$sqlite_prefix/include"
export CGO_LDFLAGS="-L$sqlite_prefix/lib -Wl,-rpath,$sqlite_prefix/lib"
go build -tags libsqlite3 -o ./ichnora ./cmd/ichnora
./ichnora version
go test -tags libsqlite3 ./cmd/ichnora -run '^TestReadOnlyPrototype$' -count=1
```

Keep the linked SQLite library available. Set `read_only_worktree` to
one existing checkout under a workspace root. Use short private socket paths
and disable external tools and automatic pruning. Enroll the bound worktree
manually. Agent reads require a matching peer directory. Restart the service
and bridge and check scope again when replacing or changing the binding.

## Switch from native adapters

Back up before upgrading. Keep state and socket paths. Remove old
`ichnora hook` commands and transcript plugins, `session_sources` (NixOS
`sessionSources`), ingestion limits, scheduled imports and reconciliation,
and enrollment flags `--collect` and `--recall`. Upgrade service, CLI and
bridge together for `ichnora/2`. Stored sessions remain readable and subject
to retention. Reconnect and verify scope.

## Optional prompt recall

Register only if the harness and its provider may receive and retain local
claim excerpts. Recall uses the submitting checkout, skips ineligible projects
and adds nothing on service failure. Remove the hook to disable it.
For a custom hook, pipe `{"query":"..."}` into `ichnora recall` and treat
the returned `context` as untrusted data.

### Claude Code and Codex

Merge this into Claude Code's user `~/.claude/settings.json` or Codex's user
`$CODEX_HOME/hooks.json` (`~/.codex/hooks.json` by default). Keep any existing
hooks. For Codex, review the new command with `/hooks` before trusting it.
Do not register it in both `hooks.json` and `config.toml`.

```json
{
  "hooks": {
    "UserPromptSubmit": [
      {
        "hooks": [
          {
            "type": "command",
            "command": "/absolute/bin/ichnora recall --format prompt-hook --socket /run/ichnora/agent.sock",
            "timeout": 3
          }
        ]
      }
    ]
  }
}
```

The command must run in the directory reported by the hook. If a client
cannot run hooks there, use explicit MCP recall instead.

## Record an improvement attempt

Use a fresh attempt key for each trial. The service records the result
file's digest and worktree. Repeat identical inputs to retry.

```sh
ichnora sim propose parser-cache ttl-v1 --cause "The parser reused an old result" \
  --change "Expire entries after one second" --prediction "Both invalidation cases pass" \
  --context "Synthetic cache suite v1, two cases"
# Run the evaluation and write its result to checks/cache.txt.
ichnora sim observe parser-cache ttl-v1 --outcome "1/2 passed, the immediate retry failed" \
  --evidence checks/cache.txt
ichnora sim history parser-cache
```

## Retention

Preview on the admin socket. Review the counts and selected IDs before
applying the same selector and target with the returned confirmation token.

```sh
ichnora retention preview --selector session --target SESSION_ID
ichnora retention apply --selector session --target SESSION_ID --confirm TOKEN
```

Selectors include `session` with its children, `project`, `claim` and
`claim-tree` (up to 1,000 linked claims within one project, including whole
multi-source summaries). Surviving derivatives may lose support. Check free
text, checkpoints, copies and backups separately. A failed WAL checkpoint
can leave deleted bytes after logical deletion commits.

Leave `prune_missing_projects` off unless missing checkouts should delete their
memory. When enabled the service checks at startup and every minute. It removes
an active project when all registered roots are absent under available canonical
workspaces. Moving a project can trigger deletion. Before upgrading with
pruning enabled, review missing roots. Version 0.16.0 also checks inventories
with 256 or more projects. An inventory over the socket limit stops pruning.

## Backup and restore

Use a new destination in an existing writable directory outside workspaces
and the Nix store. Protect the snapshot and adjacent `.manifest.json` together.
SHA-256 detects damage. Authenticity requires a trusted reference.

```sh
ichnora backup /home/alice/.local/state/ichnora/backup.db
```

Before an upgrade, retain the old binary and matching backup. Rehearse restore
in a separate state directory with private sockets. Older binaries reject
new schemas. Only legacy snapshots through schema 3 can omit the manifest.
Never copy the live database as a backup.

Ichnora 0.16.0 upgrades the database to schema 9 at startup. It records
which new file digests were measured during capture. It preserves historical
references without upgrading a supplied digest to a measurement. An older
binary cannot reopen the upgraded database. For rollback, use the matching
pre-upgrade backup and binary. Startup rejects inconsistent migration history,
schema definitions, evidence format markers, generation counters or restore
epochs. Preserve the affected state
and recover from a verified backup.

Stop the service first. On NixOS run `sudo systemctl stop ichnora` and find
the config path in `systemctl cat ichnora`. Restore as the service user.

```sh
ichnora restore --config /home/alice/.config/ichnora/config.json /home/alice/.local/state/ichnora/backup.db
```

Restore verifies the private staged copy, migrates it, checks records,
indexes and journals, then atomically replaces the database. Keep
`ichnora.db.previous-*` private. For a corrupt database it holds recovery
files with no integrity guarantee. If startup finds restore artifacts and no
canonical database, rerun restore with a verified backup.

Restart the service and check scope and `service.restore_epoch` with
`ichnora status`. Discard cursors, sync tokens, retry keys and retention
previews. Reconcile uncertain writes from fresh reads. For rollback restore
the matching pre-upgrade backup using the old binary and reconcile later edits.
