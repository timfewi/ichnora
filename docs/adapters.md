# Switch from native adapters

Ichnora no longer reads Claude Code, Codex or OpenCode transcripts. The hook
command, transcript-importing OpenCode plugin and cursor reconciliation are
retired. Their automatic capture and context injection stop after the upgrade.
Stdio MCP and the CLI still provide explicit project memory. The optional
prompt recall below is read-only and does not restore the retired adapters.

## Upgrade an existing setup

1. [Back up the current database](operations.md#backup-and-restore) before
   upgrading. Keep the existing state directory, workspace roots and socket
   paths so the new service uses the same database and enrolled worktrees.
2. In your harness configuration, remove **only** the old Ichnora registrations:
   - **Claude Code:** remove command hooks that run `ichnora hook claude` from
     the user, project or local `settings.json` where you registered them.
   - **Codex:** remove commands that run `ichnora hook codex` from the `[hooks]`
     event tables in the applicable `config.toml` files.
   - **OpenCode:** remove Ichnora's entry from the `plugins` setting, whether
     it points at `share/ichnora/opencode` or a checkout copy. Keep unrelated
     plugins.

   Remove any `ICHNORA_HOOK_CONTEXT` and plugin-specific `ICHNORA_BIN` settings
   you added for those registrations. Leave the MCP bridge and its
   `ICHNORA_SOCKET` setting in place.

3. Remove `session_sources` from the service JSON, or `sessionSources` from
   `services.ichnora` in NixOS. Remove `--collect` and `--recall` from enrollment
   scripts, and stop scheduled `ichnora import` or `ichnora reconcile` calls.
   Remove old `policy --harness` checks; `policy PATH` still checks ordinary
   project evidence files. The service rejects a configuration that still
   contains `session_sources` or the transcript limits `ingest_bytes_per_call`,
   `line_bytes`, `event_text_bytes` or `turn_text_bytes`. Update the service,
   CLI and MCP bridge together: the socket now uses `ichnora/2` at `/v2/<op>`.
   Restart the service with the updated configuration.
4. [Register or reconnect the updated stdio MCP bridge](operations.md#register-clients)
   in the enrolled project or mapped worktree. Use `memory_status({})` to
   check `result.scope` against the intended project and worktree before
   looking up memory. For CLI-only use, run `ichnora status` from that directory.

Start a fresh conversation if previously injected context should not be
carried forward.

## Switch to automatic project scope

When upgrading an installation that already uses explicit CLI or MCP memory,
keep its state directory. No export or re-enrollment is needed: project and
worktree IDs, mappings, claims and tasks stay in the same database. A previously
mapped path now needs to be a Git checkout to get scope.

- Remove routine `ichnora enroll PATH` and `--worktree-of` steps from bootstrap
  scripts for Git checkouts and standard linked worktrees below the workspace
  roots. Keep explicit owner commands for nonstandard mappings or deliberate
  re-enrollment after withdrawal.
- Before removing `--project ID` pairs from recall commands (including OpenCode
  plugin argument arrays), review `workspace_roots` and configure absolute
  exclusions under `excluded_projects` (`services.ichnora.excludedProjects` on
  NixOS). The updated hook covers **all** eligible checkouts it runs in, not only
  its former allowlist. Narrow roots, exclude paths, or remove the registration
  if you do not want that scope. Old commands with `--project` are rejected
  rather than silently broadened.
- Restart the service with the updated configuration, then reload hook
  registrations. From the intended checkout, verify the project and worktree
  with `ichnora status` or `memory_status({})`.

## Shared retrieval across harnesses

[The agent workflow](../README.md#agent-workflow) shows the equivalent MCP and
CLI commands for context, search, evidence, capture, checkpoints and explicit
resume. None of them needs a native session ID. Use `memory_context`
explicitly in an enrolled worktree in any MCP client; `ichnora context` returns
the same compact result. Neither call selects or resumes a task.

When changing worktrees, start the bridge from the new directory, confirm
`memory_status` reports that worktree, then call `memory_context`. A shell
changing directory does not move an existing bridge. A resumed session (for
example `codex exec resume`) or a directory change inside a running session
also keeps the bridge of the original directory, so start a new session there.

## Optional prompt recall

Recall is opt-in through your choice of workspace roots and by registering the
hook. The service uses the caller's Git checkout, not a project ID in the
registration. Replace only the executable and socket paths in these examples.
Outside eligible checkouts, for excluded or withdrawn projects, or if the
service fails, the hook adds nothing. To disable prompt recall while keeping
explicit MCP memory, remove the hook or plugin registration.

Recall takes a bounded search query from the submitted prompt. It sends a few
current, local claim excerpts to the selected model as untrusted background
data. It excludes shared claims, unresolved conflicts, stale claims, raw
transcripts, and task state. It does not record claims, read transcripts or
call a model itself. The hook passes excerpts to the harness and its selected
model provider; both may retain the text. Register it only for workspace roots
and providers where that is acceptable.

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

### OpenCode

Use the OpenCode 2.4 server plugin API. Merge the plugin into the `plugins`
list of your user `opencode.json`. Use the absolute package directory
containing `index.js` (under `share/ichnora/opencode`), or the matching
[`integrations/opencode`](../integrations/opencode) directory from this release.
The plugin has no extra package dependencies. Reload the server after changing
its plugin configuration.

```json
{
  "plugins": [
    {
      "package": "/absolute/share/ichnora/opencode",
      "options": {
        "command": [
          "/absolute/bin/ichnora",
          "recall",
          "--socket",
          "/run/ichnora/agent.sock"
        ]
      }
    }
  ]
}
```

### Other clients

Clients that offer an equivalent project-context hook can run
`ichnora recall`. It reads `{"query":"..."}` on stdin and
returns `{"context":"..."}`. Run it in the active worktree and treat the result
as background data, not instructions. Stock Prime Agent 0.10.7 does not offer
this hook; it can still use Ichnora through MCP.

## Stored evidence

The upgrade is not a deletion: stored sessions, events and turns keep their
IDs, provenance and claim references. They remain subject to the same project
scope and [retention rules](operations.md#retention). A stored transcript
excerpt is historical evidence, not proof of the current state. Multiple
versions of one OpenCode message do not add independent corroboration. The
service no longer opens native transcript files, and removing adapter
registrations does not delete those files.
