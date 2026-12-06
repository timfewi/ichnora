# Native adapters

The interface evidence below records binary/schema inspection on 2026-10-19
at the listed versions, not a promise of compatibility with later releases.
Fixtures in `cmd/ichnora/testdata/` are synthetic and follow these fields.
Fixture tests exercise adapter entrypoints, not live harness conversations.
The project does not install or pin the harnesses themselves.

## Inspected interfaces

| Harness     | Version | Evidence                                                                                                                                                                                                                                                                                                                                                                                                                                                                                                        |
| ----------- | ------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Claude Code | 2.1.302 | Hook input schemas in the binary: common `session_id`, `transcript_path`, `cwd`, `agent_id`; `SessionStart.source` ∈ startup/resume/clear/compact/fork with `hookSpecificOutput.additionalContext`; `PreCompact.trigger`, `PostCompact.compact_summary`; `SubagentStart/Stop` with `agent_id`, `agent_type`, `agent_transcript_path`; `SessionEnd.reason`. Child processes see `CLAUDE_CODE_SESSION_ID`. Native auto-memory: `autoMemoryEnabled` setting and `CLAUDE_CODE_DISABLE_AUTO_MEMORY`.                 |
| Codex       | 0.163.0 | `codex features list` exposes stable `hooks` and `memories` features. Embedded JSON schemas `session-start.command.input` (same `source` values, nullable `transcript_path`), `pre-compact`, `post-compact`, `subagent-start` (context output), `subagent-stop` (nullable `agent_transcript_path`), `session-end`, `stop`. Hooks are configured as `[hooks]` event tables in `config.toml` (`HookEventsToml`, matcher groups of `{type = "command", command, timeout}`). Child processes see `CODEX_THREAD_ID`. |
| OpenCode    | 2.0.32  | V2 plugin context exposes `session.hook(name, fn)` with `context`, `compaction`, `generate`, `title`, `retry`, `model.request`; the `context` payload carries `sessionID`, `agent`, `messages` and a `system` list that plugins extend. Plugins are `{id, setup(ctx)}` modules loaded from the `plugins` setting. `OPENCODE_SESSION_ID` appears in the binary. No native auto-memory route was found.                                                                                                           |

## Coverage matrix

| Boundary           | Claude Code                                                                                                                                  | Codex                                                      | OpenCode                                                             |
| ------------------ | -------------------------------------------------------------------------------------------------------------------------------------------- | ---------------------------------------------------------- | -------------------------------------------------------------------- |
| Session start      | `SessionStart(startup\|clear)` → index                                                                                                       | same                                                       | first `context` hook per session → index                             |
| Resume             | `SessionStart(resume\|fork)` → bound task context                                                                                            | same                                                       | first `context` hook after plugin start                              |
| Tool outcomes      | transcript `tool_result` (`is_error`), outputs excluded                                                                                      | rollout `function_call_output` exit code, outputs excluded | forwarded `tool` parts (`state.status`), inputs/outputs excluded     |
| Checkpoint capture | MCP `memory_task` / CLI `task`                                                                                                               | same                                                       | same                                                                 |
| Compaction         | `PreCompact`, `PostCompact` markers; context rebuilt at `SessionStart(compact)`; compaction summaries stored as derived markers without text | same; `compacted` rollout lines derived                    | `compaction` hook marker; context rebuilt into the compaction prompt |
| Task switch        | explicit `resume` or `task create` binds the session (via the session environment variable)                                                  | same                                                       | same                                                                 |
| Session end        | `SessionEnd` marker; not required (next hook or `reconcile` continues the cursor)                                                            | same                                                       | unsupported: no end hook; next `context` call reconciles             |
| Child sessions     | `SubagentStop` ingests `agent_transcript_path` as `parent/agent_id`                                                                          | same; a null `agent_transcript_path` is a reported gap     | forwarded `parentID` marks a child session                           |

Status reports observed boundary counts per project; `status --detail` (MCP
`detail: true`) adds the declared matrix.

OpenCode forwards messages in order, using at most 200 messages and 512 KiB of
escaped UTF-8 JSON per batch. A callback sends at most four batches within a
three-second total deadline. Remaining versions stay in the plugin's pending
queue even if a later callback compacts or replaces the message list. Only
`accepted_messages` from a committed service response advances that queue;
paused, skipped, failed and timed-out calls retain their pending messages.
Messages over 64 KiB are replaced with explicit omission markers. The service
reports committed `oversized_messages` and `malformed_messages` coverage counts
under OpenCode's observed boundaries; retries do not inflate these counts.

## Hook registration

Register command hooks explicitly in the harness's own configuration. For
Claude Code or Codex, use `ichnora hook claude` or `ichnora hook codex` for
`SessionStart`, `PreCompact`, `PostCompact`, `SubagentStop`, `Stop` and
`SessionEnd`. Supply the agent socket via `--socket` or `ICHNORA_SOCKET`, and
add `--no-context` unless Ichnora owns automatic recall. Preserve existing hooks
when adding Ichnora's matcher group. The inspected Codex interface requires
owner trust through its startup hook review before new config hooks run;
the package does not automate approval.

OpenCode loads the plugin from the installed `share/ichnora/opencode` directory
using its inspected V2 `plugins` interface. It inherits `ICHNORA_SOCKET` and
`ICHNORA_HOOK_CONTEXT` from the session environment; set the latter to `off`
for capture-only operation. A source-tree plugin requires `ICHNORA_BIN` to name
the built executable. Full service and client setup is in
[Operations](operations.md#register-clients-and-hooks-explicitly).

## Shared retrieval and automatic recall

Use `memory_context` explicitly in an enrolled worktree in any MCP client.
When changing worktrees, reconnect the bridge from the new directory, confirm
`memory_status` reports that worktree, then call `memory_context`. A shell
changing directory does not move an existing bridge. The same compact result
is available via `ichnora context`; neither call selects or resumes a task.

Automatic recall stays opt-in. Choose one automatic recall owner per harness
session. If native memory or another integration owns it, use capture-only
settings for Ichnora. When a resume or compaction boundary has a task the
session already selected explicitly, the hook uses the same scoped context
selection and budgeted JSON as the MCP and CLI operations. An unchanged
compact preview is not re-injected while the service remembers its delivery.
An unbound startup has no task signal and only offers the open-task index.

## Known limits

- Subagents of Claude Code and Codex share the parent's MCP bridge and
  environment, so a checkpoint they write through MCP is attributed to the
  parent session. Their transcript events stay attributed to the child session.
- Codex rollout lines have no native event IDs; identities are digests of the
  raw line, so byte-identical lines in one session collapse into one event.
- Hidden reasoning, tool arguments and tool outputs are never stored; only the
  tool name, call ID, outcome and literal command name are.
- OpenCode message identities include the digest of the observed message
  version. In-place streaming updates therefore become separate historical
  source versions, while byte-identical retries remain idempotent. Earlier
  versions remain historical evidence, not assertions of current state.
  Replays from adapter version 1 reuse existing source records when content
  and verified project/worktree attribution match. Changing attribution or
  permitted content remains capturable after the upgrade.
  The pending queue is process-local: restarting the plugin can only replay
  versions still available in OpenCode's next message list.
- Ichnora can stop re-injecting context; it cannot remove text already in a
  running conversation. Context refresh happens only at the boundaries above;
  otherwise a fresh conversation is needed.
- `TestOpenCodePluginInEmbeddedRuntime` runs the plugin in OpenCode's embedded
  runtime (`BUN_BE_BUN=1`) with a stand-in plugin context against the real
  service. This does not establish compatibility with OpenCode's actual
  plugin loader, `session.get` result shape or plain strings in `system`.
  The plugin suppresses failed calls and incompatible context injection.
- Hook scope comes from the hook process's working directory, which the
  harnesses are expected to set to the session directory. Synthetic fixture
  coverage does not establish that a live harness sets it correctly.
- No end-to-end live harness coverage is claimed here. Check installed
  versions and native registration before opting into collection or recall.
