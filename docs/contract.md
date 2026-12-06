# Contract `ichnora/1`

One core implements this contract. The service exposes it as `POST /v1/<op>`
with a JSON body on its Unix sockets; the CLI and MCP bridge are clients.
Additive fields keep the version; removing or changing a field's meaning
requires `ichnora/2`.

## Envelope and errors

Success: `{"contract":"ichnora/1","ok":true,"op":"<op>","result":{…}}`.
Failure: `{"contract":"ichnora/1","ok":false,"op":"<op>","error":{"code":"…","message":"…"}}`.
Messages are fixed, bounded strings and never echo request payloads, paths of
other projects or source content.

| Code                  | Meaning                                                                                                                          | CLI exit |
| --------------------- | -------------------------------------------------------------------------------------------------------------------------------- | -------- |
| `invalid_request`     | Malformed JSON, unknown field, invalid value or limit.                                                                           | 2        |
| `budget_too_small`    | `max_bytes` below the declared minimum (1024).                                                                                   | 2        |
| `insufficient_budget` | A result skeleton did not fit an accepted budget (prevented by the bounds below).                                                | 2        |
| `forbidden`           | Role lacks the operation (for example admin over the agent socket).                                                              | 4        |
| `out_of_scope`        | No enrolled project for the caller, or the ID is outside the caller's scope. Indistinguishable from `not_found` for foreign IDs. | 4        |
| `not_found`           | Unknown ID within the caller's scope.                                                                                            | 4        |
| `conflict`            | Revision precondition failed; the response names the current revision.                                                           | 5        |
| `cursor_expired`      | Cursor scope, generation or query no longer matches.                                                                             | 5        |
| `policy_denied`       | A path, transcript or event violates the source policy.                                                                          | 4        |
| `busy`                | Writer queue full or lock wait exceeded; retry later.                                                                            | 6        |
| `storage_full`        | Storage limit reached; ingestion is paused, nothing acknowledged was dropped.                                                    | 6        |
| `service_unavailable` | Client could not reach the socket (client-side only).                                                                            | 3        |
| `internal`            | Unexpected failure; details only in the service log, without payloads.                                                           | 1        |

## Output budget

Every read-family response (`context`, `search`, `read`, `evidence`, `resume`,
`status`) accepts `max_bytes` (minimum 1024, maximum 262144). Omitting the
field or sending zero requests the default: 2048 for context, 8192 otherwise.
The MCP tools `memory_context` and `memory_search` advertise these bounds
and reject invalid budgets before the bridge contacts the service. Socket
clients receive the service error above.

The limit covers the complete serialized UTF-8 response, including envelope,
provenance, cursor and omissions; `budget.unit` says `UTF-8 bytes`. The result
skeleton (scope, totals of conflicts, leads, unknown applicability, sources and
history, omission counts, next cursor) is bounded to fit the minimum; tests
check the worst case with a 64-byte project name. Whole items are then kept in
priority order (conflicts, working results, leads, sources, history) and the
rest are omitted and counted. Previews are truncated at a UTF-8 boundary to at
most 280 bytes and flagged. A claim without a body has no `preview`; its
`title` is the whole statement. Zero `totals` and `omitted` counts are left
out, output timestamps have whole-second precision, and `reasons` explain a
verdict or rank without repeating `applicability` or a full term match. As a
last resort `resume` shortens its free-text header fields to 96 bytes with an
ellipsis. `complete` is `false` whenever
anything was omitted. Byte counts are bytes, not tokens; no token estimate is
reported. `insufficient_budget` is reserved for a skeleton that still does not
fit, which the bounds above are designed to prevent. Improvement history also uses
this error when its first complete attempt exceeds the requested budget.

## Identifiers and cursors

`prj_`, `clm_`, `tsk_`, `ckp_`, `evt_`, `trn_`, `ses_`, `shr_` prefixes. Event,
turn and session IDs derive deterministically from native identity, so retries
are idempotent. Every read re-checks the record's project against the caller's
current scope; revocation or withdrawal makes previously returned IDs
`out_of_scope`. Cursors are HMAC-signed with a per-state secret and bind the
scope digest, database generation, query digest, evaluated result order and
offset; a relevant write, revocation or policy change expires them. A source-file
edit, environment change or expiry that changes result membership or ordering
also expires the cursor, even when the database has not been written.

## Operations

With the [read-only worktree binding](operations.md#macos-read-only-prototype),
the agent socket returns `out_of_scope` even for `status` if the peer's working
directory does not resolve to the bound enrolled worktree. The prototype
exposes only status, search, read, evidence and resume on that socket.

Roles: R = reader, C = capture, A = admin.

| Op                                      | Role | Request                                                                                                                                                                                                                                 | Result                                                                                                                                                             |
| --------------------------------------- | ---- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `context`                               | R    | `query`, optional `question`, `task_id`, `files`, `max_bytes`                                                                                                                                                                           | `scope`, optional `context` block with task preview and claims                                                                                                     |
| `search`                                | R    | `query`, `view` (`working` default, `history`, `all`, `review`), `derived_from`, `task_id`, `session_id`, `kinds`, `files`, `since`, `until`, `limit` (≤50), `cursor`, `max_bytes`                                                      | `scope`, `items[]` (`id`, `group`, `kind`, `title`, `preview`, `status`, `applicability`, `reasons`, `provenance`), `totals`, `omitted`, `complete`, `next_cursor` |
| `read`                                  | R    | `ids` (≤20), `max_bytes`                                                                                                                                                                                                                | `records[]` with full fields, support refs and links; `missing[]`                                                                                                  |
| `evidence`                              | R    | `id` (claim), `max_bytes`, `excerpt_lines` (≤40)                                                                                                                                                                                        | `support[]` with stored digest, current validation and optional excerpt; `gaps[]`                                                                                  |
| `capture`                               | C    | `claims[]` (≤20): `kind`, `title`, `body`, `rationale`, `alternatives`, `task_id`, `status` (`observed`/`inferred`), `support[]`, `depends[]`, `supersedes[]`, `contradicts[]`, `expires_at`, `derived_from[]`, `transform`             | `ids[]`                                                                                                                                                            |
| `update`                                | C    | `id`, `status` (`disputed`, `invalidated`), `reason`                                                                                                                                                                                    | claim status and recomputed dependants                                                                                                                             |
| `task`                                  | C    | `action`: `create` (`title`, `progress_ref`, optional `checkpoint` fields such as `objective`), `checkpoint` (`task_id`, `expected_revision`, checkpoint fields), `transition` (`task_id`, `expected_revision`, `to`, `reason`), `list` | task with `revision`                                                                                                                                               |
| `resume`                                | R    | `task_id`, `max_bytes`                                                                                                                                                                                                                  | working context: objective, constraints, current decisions, remaining work, blockers, applicable checks, next action, child conclusions, conflicts, gaps, refs     |
| `status`                                | R    | `max_bytes`, `detail`                                                                                                                                                                                                                   | service health, scope, observed adapter coverage, counts, gaps, storage, environment                                                                               |
| `hook`                                  | C    | `harness`, `payload` (native hook JSON), optional `no_context`                                                                                                                                                                          | `recorded`, `ingested`, `context` (optional plain text for the harness)                                                                                            |
| `projects`                              | A    | —                                                                                                                                                                                                                                       | enrolled projects and roots                                                                                                                                        |
| `discover`                              | A    | —                                                                                                                                                                                                                                       | candidate repositories (not read)                                                                                                                                  |
| `enroll`                                | A    | `path`, `name`, `worktree_of`, `collect`, `recall`                                                                                                                                                                                      | project                                                                                                                                                            |
| `withdraw`                              | A    | `project`                                                                                                                                                                                                                               | project                                                                                                                                                            |
| `policy`                                | A    | `path`                                                                                                                                                                                                                                  | decision and reason                                                                                                                                                |
| `share` / `revoke`                      | A    | `claim_id`, `to_project` / `share_id`                                                                                                                                                                                                   | share                                                                                                                                                              |
| `retention_preview` / `retention_apply` | A    | `selector` (`claim`, `claim-tree`, `session`, `project`), `target`, `confirm`                                                                                                                                                           | affected counts, `confirm` token                                                                                                                                   |
| `import_preview` / `import_apply`       | A    | `harness`, `paths[]`, `confirm`                                                                                                                                                                                                         | sessions and their attribution                                                                                                                                     |
| `reconcile`                             | A    | —                                                                                                                                                                                                                                       | cursors advanced                                                                                                                                                   |
| `backup`                                | A    | `out`                                                                                                                                                                                                                                   | path and size                                                                                                                                                      |
| `environment`                           | A    | —                                                                                                                                                                                                                                       | current descriptor and epoch                                                                                                                                       |

The MCP tools describe these fields in their input schemas and advertise the
accepted values of `view`, `kinds`, claim `kind` and `status`, reference
`kind`, update `status`, task `action` and `to`, verification `outcome` and the
improvement `action`. Omit optional enum fields when not supplying a value.
An explicit empty string or another unlisted value produces an MCP tool
validation error before the bridge contacts the service. This does not change
socket validation: an empty `view` defaults to `working`, and an empty claim
`status` defaults to `observed`. Socket clients receive `invalid_request` for
values the service rejects. The bridge fills in the `session` attribution
hint itself, so no MCP schema advertises it.

For `hook`, `no_context: true` skips recall without changing scope checks or
collection. Omitting it or setting it to `false` keeps the event's usual recall
behavior. Update the service before using a newer capture-only client: older
services reject the unknown field. Injected `context` is plain text inside the
context markers: a task header, `Next:`, `Authority:`, one `[section] text
(ref, state: reasons)` line per working-context entry, totals and a budget
note. Stored text is flattened to one line, and context markers in it are
replaced, so remembered data cannot end the block early.

`status` reports only the adapter boundaries this project has observed and
leaves zero counters out, except `collect` and `recall`. `detail: true` (CLI
`status --detail`) adds the static adapter declarations and all counters.

### Improvement attempts

`POST /v1/sim` takes `action`, `problem` and the action-specific fields below.
Problem and attempt identifiers start with an ASCII letter or digit and use
up to 80 ASCII letters, digits, periods, underscores or hyphens. The service
derives the owning project from the caller. Improvement history is project-local.
The CLI exposes this operation as `ichnora sim`, MCP as `memory_sim`.

- `propose` requires capture authority, an `attempt` key and nonempty `cause`,
  `change`, `prediction` and `context` fields (each up to 1200 bytes).
- `observe` requires capture authority and an existing `attempt`, `outcome`
  (up to 1200 bytes) and `evidence` (a permitted project-relative file).
  The service binds the observation to the file digest and worktree at capture.
  Both write operations return the problem and attempt keys. Replays with the
  same inputs succeed. Conflicting proposals or observations return `conflict`.
- `history` requires reader authority. Results include `attempts` in proposal
  order and the original evaluation context. An omitted outcome is pending.
  Historical results describe the observed run. Check the stored file digest
  before using the result as evidence for a new change. `limit` defaults to
  10 and permits up to 50. Pass the returned `next_offset` as `offset` to
  continue. Histories preserve whole attempts within `max_bytes`; a single
  attempt larger than the budget returns `insufficient_budget`.

### Compact context

`ichnora context QUERY` and MCP `memory_context` use the caller's existing
project and worktree. Give a focused query of at most 512 UTF-8 bytes, or
an explicit `task_id` (`--task TASK_ID`). Scope checks still apply; task titles
and session bindings are never used to select a task. `files` (repeatable
`--file PATH`, at most 20 clean project-relative paths) boost matching claim
references. Exact symbol names in the query and whole-word matches improve
ranking. Files are ranking signals, not independent retrieval queries.

The task preview uses the latest accepted checkpoint for a task in the caller's
worktree. It returns the objective (or task title), next action if open, state,
and at most two claim references from the checkpoint and task-linked claims.
If `progress_file_authoritative` is set, consult the task's progress file before
acting; use `read` on the task ID for the path. A closed task gets no next action
or claim references. Unknown, foreign and other-worktree task IDs are all
`not_found`. Context does not bind the task, resume it or update the session.

Without a task, context returns up to three claim items. `working` items have
`current` or `durable` applicability. `conflict` items flag unresolved alternatives;
unchecked or stale conflict members have a caveat instead of the statement.
`history` is only returned by an explicitly historical lookup and is not evidence
of the present state. Context uses the same optional local lookup as search,
with `question` (CLI `--question`) or the query itself. `from_followup` marks an item
from that lookup. A named lookup returns its exact title match with the
`referring_claim_id`. If a claim with that title is in unresolved conflict,
context returns the claims with that title and their conflict partners from
the same lookup, each in its own group and with that ID, after the referring
claim as far as the limit and budget allow. Trimming cannot leave a target
without the referring claim. `omitted` is also set when a named lookup found
claims that context does not show, such as several unconflicted claims with
the same title. Items carry stable IDs for `read` and `evidence`.

There is no `result.context` when no useful claim or task was found. The scope
envelope still returns. The compact block omits search metadata and unchecked
leads and source turns; `omitted` indicates that selection or budgeting excluded
eligible items. `truncated` flags shortened text. Use `search`, `read` or
`evidence` when more detail is needed. Skip recall entirely for self-contained
work. Native recall reuses this operation only when the session already selected a task.

### Optional question-directed search

Pass `question` (at most 2,048 UTF-8 bytes) with a focused query to opt into
one additional local lookup. For example:

```json
{
  "query": "subscription grace",
  "question": "What was the previous value before the change?"
}
```

The CLI equivalent is `ichnora search --question 'What was the previous value before the change?' 'subscription grace'`.
Without a question, search and pagination are unchanged. Only a nonempty
first-page working query with no further primary pages can trigger a lookup.
English past-state phrases select history; a miss can select new terms from
the question; an unambiguous named reference in a working item can select its
target. No model is called. Both lookups use the same read snapshot, project,
filters and per-page limit. A 250 ms deadline applies to the optional lookup,
not the whole request. A timeout or overly broad optional query leaves the
primary result intact.

`result.followup`, when present, has `query`, `view`, `items`, `complete` and
an optional `referring_claim_id`. The latter identifies the claim that named
the target; cite it alongside the value's source when both establish the
answer. Historical items are not current. Primary counts, `complete` and
cursors still describe the primary search. The complete response shares one
`max_bytes` budget: supplemental items are dropped before primary items, and
the block is absent if no new item fits. Omission does not prove that no
other evidence exists.

### Search traversal

An empty `query` returns the project claim index. A nonempty query must contain
at least one searchable word after normalization; whitespace-only, symbol-only
and overlong-word-only queries return `invalid_request` instead of being passed
to FTS5. A `task_id` filter applies to claims and to source turns whose session
is assigned to that task. Unassigned sessions do not match a task filter.

The `review` view returns unresolved conflicts, leads and stale or expired claims,
with reasons, even when multiple items have the same evidence. Superseded and
invalidated claims are available in history. The optional `derived_from` ID
selects direct derivatives of a visible claim in any view. Use `view: "all"`
to include healthy and historical derivatives. Foreign and missing source IDs
both return `out_of_scope`.

Scope, kind, task, session and time filters are applied in SQL. Matching records
are fetched in batches of 500 within one read snapshot, then classified and
ranked before pagination. The batch size is not a total-result cutoff: old
claims, including decisions and conflicts, remain eligible. Totals describe the
full ranked result set, and cursors can traverse it beyond the first batch.

A request examining more than 10,000 matching records fails explicitly with
`invalid_request`; narrow the query or filters. It never returns an apparently
complete subset from that examination limit. Task resume uses the same explicit
bound for its linked claims rather than silently retaining the first 200.
Response item limits and `max_bytes` apply independently after ranking.

### Claim fields

`status` is the evidence status: `observed`, `inferred`, `disputed`,
`superseded`, `invalidated`, `unsupported` (no remaining support). It is
separate from `applicability`, computed at read time: `current` (all declared
dependencies validated now), `durable` (decision without dependencies but
with an unexpired `expires_at`), `unchecked` (observation without
dependencies, or decision with neither dependencies nor expiry), `stale` (a
dependency changed),
`expired`, `unknown` (a dependency cannot be validated now).

Only `observed`/`inferred` claims whose applicability is `current` or `durable`
can enter the `working` group. The default view also returns eligible source
turns, leads and conflicts. `unchecked`, `unknown` and
`unsupported` claims appear only as `lead` items. Disputed claims and
unresolved `contradicts` links appear as `conflict` items in every view. The
`history` view includes conflicts and historical claims with any replacement
links. The `all` view includes every group.

Support references (`support[]`): `{"kind":"event"|"turn"|"claim"|"checkpoint"|"file"|"tabula"|"ast"|"json_field"|"attempt"|"check"|"external","ref":"…","digest":"sha256:…","locator":"…"}`.
Dependencies (`depends[]`): `{"kind":"file","path":"rel/path","sha256":"…"}`,
`{"kind":"revision","value":"<commit>"}`, `{"kind":"environment","epoch":"…"}`,
`{"kind":"tabula","card":"…","section":"…","fingerprint":"…"}`,
`{"kind":"ast","path":"…","sha256":"…","symbol":"…","line":N}`.
A `json_field` reference works in both `support` and `depends`. For example,
`{"kind":"json_field","path":"settings.json","field":"port","value":"9200"}`
compares the numeric literal 9200 at the top-level key `port`. Supply a JSON
scalar literal as the `value` string. Strings compare after decoding, numbers
by their literal spelling. The file must be a UTF-8 JSON object of at most
1 MiB. Capture verifies the value and records the file digest. On recall a
missing key, different value or changed type is stale. An unreadable or invalid
object or a duplicate target key gives unknown applicability. Other keys may
change independently. A denied source path returns `policy_denied` at capture.
Shared claim responses omit the JSON literal from support and dependency details.
A matched value verifies that particular predicate.
Ordinary file dependencies verify the bytes of the declared files.

`{"kind":"attempt","ref":"problem/attempt"}` in `support` identifies a completed
SIM observation in the same project, including a failed trial. Evidence retains
its original artifact digest and identifies the observation worktree in
`stored.evidence_worktree` (or `refs[].detail.evidence_worktree` in `read`). It provides the recorded prediction and outcome
to its owning project. Give the new rule its own applicability dependencies.

Worktree-bound dependencies must pass at the origin and in the calling
worktree. A mismatch includes a calling-worktree reason and the origin's
`source_worktree` for same-project claims. A shared claim with worktree-bound
dependencies has unverified applicability in the recipient project. Evidence
checks describe the source; the overall verdict and reasons include the target.
Each claim used as a source must also be visible, active, undisputed and
applicable in the derivation worktree as well as the calling worktree. A missing or uncheckable premise blocks working recall. Traversal
has an eight-edge depth limit and a 10,000-entry request cache limit; an
unexamined premise gives unknown applicability. Descendants retain their own
dependency and expiry requirements. The count of independent support roots
describes provenance and may include historical evidence.

Support from injected memory or from claims sharing a derivation lineage counts
once. A summary (`derived_from`) is never independent corroboration. Search collapses repeated statements with the same evidence and applicability inputs; distinct facts from the same source remain visible.

### Task checkpoint fields

`objective`, `constraints[]`, `completed[]`, `remaining[]`, `blockers[]`,
`next_action`, `decisions[]` (claim IDs), `verification[]`
(`{"check":"…","outcome":"passed"|"failed"|"skipped","inputs":{"revision":"…","files":{"path":"sha256"}},"at":"…"}`).
States: `active`, `blocked`, `completed`, `cancelled`, `reopened`. Only an
explicit `transition` changes state; ingestion never does. A checkpoint from a
child session is stored as an unaccepted child conclusion of the parent task.

## Ingestion envelope `ichnora.event/1`

| Field                                             | Notes                                                                                                                                                |
| ------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------- |
| `harness`, `adapter_version`                      | `claude`, `codex`, `opencode`; adapter semantic version.                                                                                             |
| `native_id`, `id_basis`                           | Native event ID, or `fallback`: SHA-256 of session ID, line digest and occurrence.                                                                   |
| `session`, `parent_session`, `child`              | Native session IDs; child sessions keep their own identity and parent link.                                                                          |
| `project_id`, `worktree_id`, `task_id`            | Attribution per event from its recorded working directory; unresolved stays empty and is reported as a gap.                                          |
| `kind`                                            | `user`, `assistant`, `tool_call`, `tool_result`, `compaction`, `session_start`, `resume`, `session_end`, `subagent_start`, `subagent_stop`, `other`. |
| `seq`, `event_time`, `ingested_at`                | Native order and time when known, else null; never fabricated.                                                                                       |
| `source`, `source_digest`                         | Transcript locator (path digest and byte offset, or plugin message ID) and SHA-256 of the raw line.                                                  |
| `coverage`, `redactions`, `truncated`, `injected` | Flags for missing fields, redacted spans, truncated text and Ichnora-injected context.                                                               |

Stored fields: user and assistant text (≤4096 bytes each, credential patterns
redacted), tool name, call ID, outcome and literal command name. Tool arguments
and tool outputs are excluded. Hidden reasoning is never available. Events are
grouped into turns (≤16384 bytes) that start at a user message; turns are the
FTS5 projection and carry neighbouring turn IDs.

## Limits

| Limit                                 | Default                                      |
| ------------------------------------- | -------------------------------------------- |
| Request body                          | 1 MiB                                        |
| Transcript bytes per ingestion call   | 4 MiB                                        |
| Transcript line                       | 1 MiB (longer lines are skipped and counted) |
| Writer queue                          | 64 operations                                |
| Reader connections                    | 4                                            |
| SQLite busy timeout                   | 5 s                                          |
| Page cache per connection             | 8 MiB                                        |
| Database size before ingestion pauses | 1 GiB (`max_db_bytes`)                       |
| Capture reserve beyond that           | 32 MiB, then `storage_full`                  |
| Hook client timeout                   | 3 s                                          |
| External tool timeout / output        | 5 s / 256 KiB                                |
