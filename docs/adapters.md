# Switch from native adapters

Ichnora no longer reads Claude Code, Codex or OpenCode transcripts. The hook
command, OpenCode plugin, transcript import and cursor reconciliation are
retired. Built-in automatic capture and context injection stop after the
upgrade. Stdio MCP and the CLI still provide explicit project memory.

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

## Stored evidence

The upgrade is not a deletion: stored sessions, events and turns keep their
IDs, provenance and claim references. They remain subject to the same project
scope and [retention rules](operations.md#retention). A stored transcript
excerpt is historical evidence, not proof of the current state. Multiple
versions of one OpenCode message do not add independent corroboration. The
service no longer opens native transcript files, and removing adapter
registrations does not delete those files.
