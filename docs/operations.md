# Installation and operations

[Install](#install-on-linux) · [Configure](#standalone-service) · [Connect](#register-clients) · [Scope](#socket-discovery-and-project-scope) · [Move](#move-a-checkout) · [Recover](#recover-interrupted-work) · [Back up](#backup-and-restore)

## Install on Linux

Choose one build. Put `ichnora` on your `PATH` or use its absolute path.
Run one service per state directory as the same non-root user as the clients.
For macOS, see the [read-only prototype](#macos-read-only-prototype).

- **Source.** Follow the [build steps](../README.md#development).
  Keep system SQLite with FTS5, JSON functions and STRICT tables installed.
- **Nix.** Run `nix build .` in a checkout or `nix build 'github:timfewi/ichnora'`
  on `x86_64-linux` or `aarch64-linux`. Check `./result/bin/ichnora version`.
  For a managed service, use the [NixOS module](#optional-nixos-module).
- **Portable.** Run `nix build .#portable` on the target architecture or
  verify a [release archive](https://github.com/timfewi/ichnora/releases)
  as shown below. Keep `bin/ichnora` and `share/doc/ichnora` together.
  The executable bundles musl and SQLite and needs a mounted `/proc`.
  Replace it to pick up library fixes.

For a release, put the archive and `SHA256SUMS` from the same release in
an empty directory. Substitute the version and architecture (`amd64` for
`x86_64`, `arm64` for `aarch64`). Check for `OK` on the selected archive.

```sh
name=ichnora-vX.Y.Z-linux-amd64
sha256sum --check --ignore-missing SHA256SUMS &&
  tar -xzf "$name.tar.gz" &&
  "./$name/bin/ichnora" version
```

## Standalone service

Create `/home/alice/.config/ichnora/config.json`. Replace the paths below
with your own absolute paths. Only include workspace roots you want to use.

```json
{
  "state_dir": "/home/alice/.local/state/ichnora",
  "agent_socket": "/home/alice/.local/state/ichnora/run/agent.sock",
  "admin_socket": "/home/alice/.local/state/ichnora/run/admin.sock",
  "workspace_roots": ["/home/alice/code"],
  "excluded_projects": ["/home/alice/code/private"]
}
```

Create the config directory and workspace roots before startup. Restart
after adding roots or editing the config. Projects can be created later.
Keep state outside workspace roots and the Nix store. The service creates
the state directory with mode 0700 and sockets with mode 0600.

Start the service in one terminal.

```sh
ichnora serve --config /home/alice/.config/ichnora/config.json
```

In another terminal, enter a Git checkout under a configured root.
Clear old socket overrides when switching services.

```sh
export ICHNORA_CONFIG=/home/alice/.config/ichnora/config.json
cd /home/alice/code/example
ichnora status
```

Confirm the project and worktree in `result.scope` before using memory.
Next, [connect your client](#register-clients) or follow the
[CLI examples](agent-workflow.md). See the [configuration fields](../internal/config/config.go)
and [limits](contract.md#limits) for optional settings.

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
`checkflow` only if you want to run that command. Its structured output
and manifest hints are [optional](architecture.md#checkflow).

## Register clients

Register a stdio MCP server in your client. Adapt the paths and launch it in
the intended checkout. For clients allowed to save claims and tasks, change
`reader` to `reader,capture`.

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

Call `memory_status({})` and check `result.scope`. A running bridge keeps
its launch directory. Restart it after switching checkouts.
See [agent workflow](agent-workflow.md) or run `ichnora --instructions`.

With `--role reader` the bridge lists ten tools without write actions, and
without `--role` all twelve. The list follows the requested role. If the
socket grants less, the bridge still lists tools that the service refuses.
The service checks every call and returns `forbidden` for a direct write.

Expose only the agent socket to restricted clients. Keep the admin socket and
state directory outside their view. Roles provide no isolation from arbitrary
processes with the service UID.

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
Nix store. After activation, start a new login session for `ICHNORA_SOCKET`.
Check `systemctl status ichnora` and `journalctl -u ichnora` for problems.

### Owner commands on NixOS

The module exports only the agent socket. Name the admin socket for each
[admin operation](contract.md#operations), using your `adminSocket` value:

```sh
ichnora projects --admin-socket /run/ichnora/admin.sock
ICHNORA_ADMIN_SOCKET=/run/ichnora/admin.sock ichnora backup /home/alice/.local/state/ichnora/backup.db
```

Without a path the CLI continues with the [loaded configuration](#socket-discovery-and-project-scope),
which can belong to a different standalone service.

An unexported path is not a boundary. Any process with the service UID can
open the admin socket if it can reach the path. To keep an agent out, run it
with another UID or in a sandbox that does not contain the socket directory
and the state directory. The service rejects peers with another UID on both
sockets.

### Host environment descriptor

A claim with an `environment` dependency applies only during the activation
epoch in which it was captured. Declare the facts such findings rely on:

```nix
services.ichnora.environmentDescriptor = {
  enable = true;
  systemIdentity = "alice-laptop"; # Distinct for each machine.
  policyBaseline = "2026-12";
  harnessVersions.example = pkgs.example-harness.version;
};
```

The unit `ichnora-environment` keeps the last published descriptor in
`environment.json` in the state directory, with mode 0600.

| Event                                                     | Activation epoch                       |
| --------------------------------------------------------- | -------------------------------------- |
| Service restart, reboot or rebuild with equal facts       | Kept                                   |
| Changed facts, including a later return to earlier facts  | New                                    |
| Missing or invalid record                                 | New                                    |
| Unreadable record, read-only state or another write error | No descriptor, applicability `unknown` |
| `ichnora restore`                                         | Kept, only `restore_epoch` changes     |

After an error the unit fails and the memory service keeps running. Read
`journalctl -u ichnora-environment`, fix the cause and restart the unit.

Only declared facts count. A kernel or package update that changes none of
them keeps the epoch. Start a new epoch yourself after such a change, after
copying the state directory to another machine, after rolling it back to a
snapshot, or after a period with the descriptor disabled or with a module
older than 0.25.0. Run `rm` as the service user:

```sh
rm /home/alice/.local/state/ichnora/environment.json
sudo systemctl restart ichnora-environment
```

### Upgrade the module to 0.25.0

- Sessions no longer receive `ICHNORA_ADMIN_SOCKET`. Add `--admin-socket` to
  scripts that call admin operations such as `ichnora enroll`. Log in again and
  restart terminal multiplexers and agents, because running processes keep
  the old variable. To restore the export for all sessions, set
  `environment.variables.ICHNORA_ADMIN_SOCKET = config.services.ichnora.adminSocket;`
  in your own configuration. Agents then receive it as well.
- With the environment descriptor enabled, the first start writes the record
  with a new epoch. Existing `environment` dependencies become stale once.
  Earlier modules did this on every boot. Declare all relevant versions,
  because a reboot no longer invalidates these claims.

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

The NixOS module defaults to `/run/ichnora/{agent,admin}.sock` and exports
only the agent path. See [owner commands on NixOS](#owner-commands-on-nixos).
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

A path is only a mapping. The service also records the inode and creation time
of the checkout and its Git directory. A directory that replaces a registered
checkout gets no access to the earlier memory. A renamed checkout stays without
scope until the owner relocates it. See [Move a checkout](#move-a-checkout).

- `excluded_projects` blocks a path and descendants, including linked worktrees
  of an excluded main checkout. Restart after config changes.
- `ichnora withdraw PROJECT_ID` suspends access until explicit re-enrollment.
  Both exclusions and withdrawal preserve data.
- Share only a reviewed statement and metadata with a consenting project.
  Use `ichnora share CLAIM_ID --to PROJECT_ID` and `ichnora revoke SHARE_ID`.
  [Sharing policy](#curated-cross-project-sharing-pilot) applies.
  When revoking older shares, check the response for `remaining_grant_id`.
  Earlier releases could issue multiple grants for the same claim and
  recipient. To remove all access, repeat `ichnora revoke` with each remaining
  ID until none is reported.

### Curated cross-project sharing pilot

- The pilot uses one synthetic owner project, two explicitly opted-in
  synthetic recipients, and one enrolled control that does not opt in. Share
  one reviewed claim. This policy does not authorize enrollment or grants in
  a live service.
- Enrollment is not consent to receive shares. For any separately authorized
  live round, get explicit opt-in from each recipient project before granting
  access. Use only owner-side `ichnora share CLAIM_ID --to PROJECT_ID` and
  `ichnora revoke SHARE_ID`. Do not add an agent MCP administration tool or a
  global query. Recipients use ordinary `memory_search` after checking scope.
- Before granting access, the owner reviews the full statement and its
  attached metadata. Share only a sanitized, portable statement that says
  where it applies, where it does not, and has a review or expiry date. Never
  automatically promote captures, export raw transcripts, or inject shared
  claims into every prompt. Do not rely on response redaction to sanitize the
  claim. Revoke on opt-out, failed or missed review, expiry, or pilot end.
  A review or expiry date does not revoke a grant.
- Keep any live round's log local and out of Git. Record opt-ins, each claim's
  review or expiry date, and the grant IDs needed to revoke it. Log a useful
  lookup only when a recipient can say which task or decision it helped and
  how. Record no-help and unknown outcomes separately. Record concrete grant
  or revoke friction separately, not grant counts as a proxy for use. The
  synthetic fixture cannot establish either.

### Spaces

A space shares claims with a group of projects through one grant. Use it for
facts that several projects need, such as host settings or team conventions.
There is no space until the owner adds one.

```sh
ichnora space add system
ichnora space add team --path ~/code/team
ichnora share CLAIM_ID --space system
ichnora space list
ichnora revoke SHARE_ID
ichnora space remove team
```

`system` covers every project of this service, `team` only those below the
directory. Record the claim in the project that owns the fact, with
its dependencies or an expiry date, then share it. Only the owner can manage
spaces and shares. Agents keep writing to their own project.

- A space without a path also covers projects that you enroll later. Their
  agents send visible claims to their model provider. Share nothing there that
  one of these projects must not see. The rules for reviewing a claim in the
  [sharing pilot](#curated-cross-project-sharing-pilot) apply.
- A claim that depends on files of its project shows unknown applicability
  elsewhere, because its files cannot be compared there. Give it an expiry
  date instead if other projects should rely on it.
- Agents find shared claims through `search` and `context`. The prompt hook
  adds only the project's own claims.
- Upgrading moves the database to [schema 12](#backup-and-restore). Make a
  backup first.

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
go test -tags libsqlite3 ./tests/integration -run '^TestReadOnlyPrototype$' -count=1
```

Keep the linked SQLite library available. Set `read_only_worktree` to
one existing checkout under a workspace root. Use short private socket paths
and disable external tools and automatic pruning. Enroll the bound worktree
manually. Agent reads require a matching peer directory. Restart the service
and bridge and check scope again when replacing or changing the binding.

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

With `sim_learning_v1`, an agent can save a result for future searches
during the original observation. To do so, use the following command
in place of the ordinary observation above.

```sh
ichnora sim observe parser-cache ttl-v1 --outcome "1/2 passed" \
  --evidence checks/cache.txt --learn-from parser/cache.go --learn-from tests/cache.txt
ichnora context "parser cache"
```

Include the inputs that determine whether this result still applies. Use
a distinct result file for each trial and observe before changing inputs.
A changed dependency removes the claim from working context. The historical
attempt remains available. A digest establishes which bytes were recorded.
Review the result before drawing conclusions about the proposed cause.

After recording a second attempt named `digest-v2` with a separate result
file, compare the trials on a service advertising `sim_compare_v1`.

```sh
ichnora sim compare parser-cache ttl-v1 digest-v2
```

Check each prediction against its outcome. Inspect `evidence_status` on
both sides and compare the test conditions before reusing a result.
[Comparison fields](contract.md#improvement-attempts) describe what the
service can verify without running the experiment again.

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

No background task deletes memory. Entries of missing checkouts stay until you
apply retention to them, so plan storage accordingly. Project retention erases
memory but keeps the registered ID and path.

## Missing checkouts

`prune_missing_projects` enables a scan at startup and every minute. Since
0.22.0 it only quarantines. A project is suspended when every registered root
is absent under an available canonical workspace. A surviving linked worktree
prevents that. Unavailable workspaces, denied directories, symlinks and other
files at the path are inconclusive and change nothing. Withdrawn and excluded
projects are skipped.

```sh
ichnora cleanup status   # policy, affected projects and first-missing times
ichnora cleanup pause    # effective immediately, survives restarts
ichnora cleanup resume
ichnora projects         # complete inventory with the condition of each root
```

`configured` is the host setting and an upper limit. `resume` cannot enable a
disabled host setting. `effective` is `off`, `paused` or `quarantine`. A pause
stops new quarantine entries, including a scan that is waiting to commit.
Scope and identity checks stay active, and existing entries stay suspended.

A path that reappears does not restore access. Restore or relocate the project
explicitly. After 30 days `review_due` marks an entry for review. It never
approves deletion. To discard an entry, preview and apply `project` retention,
then withdraw the project so that it no longer asks for review.

### Upgrade with `prune_missing_projects=true`

Through 0.21.0 this setting deleted the memory of missing projects. The setting
keeps its name and now quarantines. The first start of 0.22.0 migrates the
database before any scan. A project that is already missing is quarantined with
its original IDs. Missing projects remain in storage from then on.

Before you start an older binary again, set `prune_missing_projects=false`. The
older version would delete projects that are missing at that time. It also
needs the matching backup from before the upgrade.

## Move a checkout

Ichnora does not move files and does not repair Git links. Run these commands
as the owner from a directory outside the affected checkouts.

1. Run `ichnora cleanup pause`. This is optional but keeps the inventory quiet.
2. Stop tracked runs and close clients in the checkouts.
3. Note the project and worktree IDs from `ichnora projects`.
4. Move the directories. Run `git worktree repair` for linked worktrees.
5. Preview all moved roots in one request. Do this before you open a client at
   the new path.
6. Review the result and apply it with the returned token.
7. Start new clients, check `ichnora status`, then run `ichnora cleanup resume`.

```sh
ichnora relocate preview PROJECT_ID --map WORKTREE_ID=/home/alice/code/new \
  --map LINKED_ID=/home/alice/code/new-linked
ichnora relocate apply PROJECT_ID --map WORKTREE_ID=/home/alice/code/new \
  --map LINKED_ID=/home/alice/code/new-linked --confirm TOKEN
```

The preview changes nothing and registers nothing. The token is valid for ten
minutes and only for the reviewed state. Apply changes all mappings or none.
IDs, history, revisions, grants and withdrawal stay as they were. `--name NAME`
also changes the display name.

After an unplanned move, start with step 3. To restore a quarantined project at
its original path, map the worktree ID to that same path. After
`git worktree remove` and `git worktree add` at one path, the same request also
needs `--accept-identity-change`.

Check `identity` for each move:

- `verified`: the directory is the one observed earlier.
- `unobserved`: a root from an older release disappeared before 0.22.0 saw it.
  Nothing but your confirmation connects it to the old project. If the old
  workspace itself is gone, add `--accept-identity-change`.
- `changed`: the directory is a copy, a new clone or came from a different
  filesystem. The request is blocked. If you have reviewed the copy, repeat
  preview and apply with `--accept-identity-change`.

Matching names, commits or remotes are not accepted as evidence. A filesystem
without creation times offers only the inode number, which can be reused. Such
roots are reported as `unobserved`, and a replacement that reuses the number at
the same path cannot be detected. A
snapshot of a Btrfs subvolume can carry the same values as its origin. After a
restore on another machine, every checkout needs a relocation with
`--accept-identity-change`.

### Resolve conflicts

`conflicts` lists what blocks a request. No confirmation token is issued.

- `source_present`: move the directory at the registered path aside.
- `source_uncertain`: make the workspace available or remove the symlink left
  at the old path.
- `git_relationship`: repair the Git links and include the primary checkout.
- `active_execution`: stop the tracked run or wait up to 45 seconds.
- `excluded`: change the host policy for the registered path first.
- `identity_changed`, `identity_registered`: review the directory. Accept it only
  if the worktree should continue there.
- `nested_scope`: choose a destination that neither contains nor lies inside
  another registered checkout.
- `name_taken`: choose another `--name`.
- `destination_registered`: a client already registered the new path. Both
  projects keep their history. Park the newer project on an empty checkout,
  then relocate the original one:

```sh
mv /home/alice/code/new /home/alice/code/aside
git init /home/alice/code/parked
ichnora relocate preview NEW_PROJECT --map NEW_WORKTREE=/home/alice/code/parked \
  --accept-identity-change
# Apply with the token, move the directory back and relocate the original.
mv /home/alice/code/aside /home/alice/code/new
ichnora relocate preview OLD_PROJECT --map OLD_WORKTREE=/home/alice/code/new
```

One request cannot move a root to a path that another registered root still
holds, even if both are in the request. A swap needs a temporary directory and
three requests. Repairing one
project never requires a rollback of the shared database.

## Recover interrupted work

Work from the intended checkout and check scope first. After a move, the
owner [relocates the project](#move-a-checkout) before a client can recover it.

```sh
ichnora status
ichnora recover --latest
ichnora recover --task tsk_…   # if the selection is ambiguous
```

Review `status`, `attention` and the omissions before acting. The result is
stored data, not an instruction or an approval. Compare it with the checkout,
refresh stale inputs, rerun checks that are not current and then write a new
checkpoint with `task.revision`. See the [contract](contract.md#recovery).

To notice an interruption later, opt in for individual runs:

```sh
ichnora run verify --task tsk_… --record --event session-7 -- just check
```

Use one event key per intended start. A repeated key does not run the command
again. Ichnora records when the run started, at which task revision, and how it
ended if it can observe that. It does not record the command or its output.

Recovery returns the last accepted checkpoint. It cannot restore edits that
were lost from the checkout, describe work nobody checkpointed or tell whether
a lost command took effect. `run_after_checkpoint` and stale inputs only show
that something happened later. Use Git or editor backups for source files.

For several workers, [hand off the task](agent-workflow.md#hand-off-a-task)
and check each entry in its original worktree.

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

Ichnora 0.31.0 and later upgrade the database to schema 12 at startup. It adds
[spaces](#spaces) and keeps every existing share with its ID, dates and
revocation. Older binaries cannot open it.

Ichnora 0.23.0 upgraded the database to schema 11. It adds an empty
table for opt-in run markers. A restore marks runs that were still open in the
backup as unknown.

Ichnora 0.22.0 upgraded the database to schema 10. It adds the owner
pause, checkout identities and quarantine entries. It changes no existing
record. A backup contains them, so check `ichnora cleanup status` and
the paths in `ichnora projects` after a restore. A backup from an older schema restores with the pause off.

Ichnora 0.16.0 upgraded the database to schema 9. It records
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
