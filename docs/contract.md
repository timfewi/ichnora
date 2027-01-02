# Contract `ichnora/2`

[Errors](#envelope-and-errors) · [Operations](#operations) · [Retrieval](#retrieval) · [Claims](#claims-and-evidence) · [Tasks](#writes-and-tasks) · [Checks](#executions) · [Recovery](#recovery) · [Handoffs](#handoffs) · [Timeline](#timeline) · [Limits](#limits)

The CLI and stdio MCP bridge use JSON over Unix sockets at `POST /v2/<op>`.
Check [scope](operations.md#socket-discovery-and-project-scope),
`status.result.features` and the bridge's tool schemas before using optional
fields. Retry incomplete status with a larger budget. Omit unused fields.
Requests must be UTF-8 JSON objects. Unknown and duplicate request fields are
rejected, including repeated names written with escapes or different casing.
File paths in verification maps retain their case. Ignore additive response
fields.

Status reads scope, generation and local counts in one SQLite snapshot.
It does not evaluate record dependencies. Tool availability and storage
usage are sampled separately.
`counts.claims_active` counts observed and inferred records, including claims
whose applicability is unknown or stale. This replaces the misleading
`claims_working` counter in 0.16.0. Use `search` and its `totals.working`
for the evaluated working set of a query. Zero-valued fields within
`totals` are omitted.

## Envelope and errors

```json
{ "contract": "ichnora/2", "ok": true, "op": "search", "result": {} }
```

Failures replace `result` with `error` containing `code` and `message`, and
set `ok` to false. CLI exit codes group service errors.

The client uses one Unix socket request without following redirects.
Success requires HTTP 200, the requested operation, the expected contract
and a result of the expected shape. A malformed, incomplete or oversized
response leaves the outcome of a write unknown. Check the current state or
retry with the same request ID where supported.

- **1** `internal`, `invalid_stored_data`
- **2** `invalid_request`, `budget_too_small`, `insufficient_budget`
- **3** `service_unavailable` (a write may have committed)
- **4** `forbidden`, `out_of_scope`, `not_found`, `policy_denied`
- **5** `conflict`, `cursor_expired`
- **6** `busy`, `storage_full`

## Operations

See the [request types](../internal/contract/types.go), [page types](../internal/contract/pages.go)
and [change feed](../internal/contract/changes.go) for field definitions.
Readers can use `status`, `context`, `search`, `read`, `evidence`, `timeline`,
`changes`, `resume`, `recover`, `handoff_compare`, `jobs`, `task list`, `sim history` and
`sim compare`. Capture authority adds
`capture`, `update`, `track`, task edits and SIM writes. The [read-only prototype](operations.md#macos-read-only-prototype)
allows only status, context, search, read, evidence, resume and recover on its agent socket.

| Admin operation                         | Request                                                                       | Result                                    |
| --------------------------------------- | ----------------------------------------------------------------------------- | ----------------------------------------- |
| `projects`                              | —                                                                             | enrolled and withdrawn projects and roots |
| `discover`                              | —                                                                             | candidate repositories (not read)         |
| `enroll`                                | `path`, `name`, `worktree_of`                                                 | project                                   |
| `withdraw`                              | `project`                                                                     | project                                   |
| `cleanup_status`                        | —                                                                             | policy, pause and affected projects       |
| `cleanup_pause` / `cleanup_resume`      | —                                                                             | policy and pause                          |
| `relocate_preview` / `relocate_apply`   | `project`, `map`, `name`, `accept_identity_change`, `confirm`                 | moves, conflicts, `confirm` token         |
| `policy`                                | `path`                                                                        | project evidence-path decision and reason |
| `spaces`                                | —                                                                             | spaces, their members and shared claims   |
| `space_add` / `space_remove`            | `name`, `path` / `name`                                                       | the remaining spaces                      |
| `share` / `revoke`                      | `claim_id` and `to_project` or `to_space` / `share_id`                        | share                                     |
| `retention_preview` / `retention_apply` | `selector` (`claim`, `claim-tree`, `session`, `project`), `target`, `confirm` | affected counts, `confirm` token          |
| `backup`                                | `out`                                                                         | path, manifest and size                   |
| `environment`                           | —                                                                             | current descriptor and epoch              |

The project inventory uses one read snapshot. If it cannot fit the 2 MiB
socket limit, the service returns `insufficient_budget` without a partial list.
A project reference must identify exactly one project by ID or name.
Enrollment and withdrawal return the project as recorded in their transaction.
Repeating an unchanged enrollment or withdrawal leaves the generation intact.

The status features `cleanup_control_v1` and `relocation_v1` announce the
following owner operations. The agent socket and the MCP bridge reject them.

Cleanup results contain `configured` (host setting), `paused` (stored owner
choice) and `effective` (`off`, `paused` or `quarantine`). In `cleanup_status`,
`affected` lists projects that are quarantined or have a missing root and `omitted` counts
entries left out. Both writes are idempotent and commit before they are acknowledged. No scan
commits a quarantine after an acknowledged pause.

Projects can contain `quarantined`, `quarantined_since`, `review_at` and
`review_due`. Quarantine is independent of `enrolled`. Roots can contain
`missing_since` and a sampled `condition`: `missing`, `replaced`, `alias`,
`not_directory`, `inaccessible`, `workspace_unavailable` or `uncertain`. A
present root omits it. A quarantined, missing or replaced root yields
`out_of_scope`. Active grants on its claims stay valid for recipients.

`map` is a list of `{ "worktree", "path" }` with 1 to 64 entries. `project` must
be an ID. Paths must be canonical. The preview returns `moves`, `unchanged`,
`conflicts` and `consequences`. Without conflicts it adds `confirm` and
`expires_at`. The token binds the reviewed plan, the directory identities and
the policy generation. Apply repeats all checks in the writer transaction and
returns `conflict` for a stale, altered or expired token. A successful apply
advances the generation, so earlier cursors and previews expire.

The status feature `spaces_v1` announces spaces. A space is a named group of
projects. Without a `path` it covers every project, otherwise those whose
primary checkout is at or below that directory. Members see the claims shared
with the space, including projects that join later. None exists by default.
Removing a space ends its grants. A space name cannot change its path.

Within a group, shared claims rank after the project's own claims of the same
match strength. They need to match at least as well as the best own claim,
unless they conflict with a returned claim. They never hide a project claim.
`shared_from` names the space. Prompt recall leaves out every shared claim.

Repeating `share` for the same claim and recipient returns the active grant.
After revocation, a new grant has a new ID. Repeating `revoke` only confirms
the named grant's revocation. When another grant still exists for the pair,
the response includes `remaining_grant_id`. Revoke that ID separately to end
the remaining grant.

## Retrieval

Use `ichnora tokenize QUERY` offline to inspect up to 32 distinct search
terms from 512 bytes of UTF-8. Add `--objective` to apply the goal selector
first (up to 2,048 input bytes). Each item gives the spelling (`word`),
lookup `key` and an `identifier` flag when true. The CLI hides embedded
claim IDs and returns the complete array or a budget error. It uses no
project data. These terms describe lexical retrieval and cannot measure
a model's token usage.

- `context` previews up to three claims for a focused query (512 bytes) or
  one explicit `task_id` in the calling worktree. An absent context means
  no useful preview. Consult the progress file if marked authoritative.
- With `context_brief`, use `ichnora context --brief QUERY` or set
  `brief: true` on `memory_context` to replace longer working previews
  with titles. A shortened item retains its ID, checks and `truncated` flag.
  Use `read` for the text and `evidence` to verify it. Conflict warnings,
  named referrals and follow-up items keep their normal previews.
  This option works with `explain` and only in preview mode.
- With `context_objective`, use `memory_context` with
  `{"objective":"Remove local Qwen4 model completely"}` or
  `ichnora context --objective "Remove local Qwen4 model completely"`.
  A nonempty goal (up to 2,048 UTF-8 bytes) replaces `query` and `question`
  for previews only. It accepts `files`, `task_id`, `max_bytes` and `explain`.
  It never selects or creates a task implicitly. The service looks for up to
  eight identifiers such as `Qwen4`, `cache_key` or `loadConfig` and uses
  other goal words to rank matches. Without identifiers it searches up to
  eight words after skipping common English filler words. The full goal
  can trigger the same bounded follow-up as `question`. Use a focused
  `query` when an incidental identifier would distract from the goal.
- `stale` in a context result counts the project's own claims that match the
  main query but were left out because an input changed, expired or cannot be
  checked. Weak matches, unvalidated leads and claims that are not valid yet do
  not count, and a follow-up lookup adds nothing. For an explicit query,
  an identifier in the body also counts. With `objective`, the
  shortened query selects the claims and all words of the goal decide whether a
  match is weak, as when the preview ranks a claim. A common word names no
  symbol, so `is` never points to a method `Is`. An empty preview with a count
  does not mean that nothing was recorded. List them with `search` and
  `view: "review"`.
- With `context_explain`, `context --explain` or `memory_context` with
  `explain: true` returns `explanation` in place of the preview. It fits the
  same preview to the same budget once and reports its envelope size in
  `preview_bytes`. Each eligible job or claim has a reference, priority
  class and selection reason (`included`, `preview_limit` or `byte_budget`).
  Jobs and claims each retain their own rank order. `partial_lookup` marks
  an incomplete candidate list. `omitted_budget` counts choices that did
  not fit the explanation itself. Older superseded runs remain in `jobs`.
  Repeating a query rechecks inputs, so its selection can change.
- `search` accepts an empty query for the claim index. Use `view` set to
  `working` (default), `history`, `review` or `all`. Review includes conflicts,
  leads, stale, expired and review-due claims. Filter by `kinds`, `task_id`,
  `session_id`, direct `derived_from`, or inclusive `since` and `until`
  (observation or creation time). `files` boosts rank. A claim about one of them
  needs only one query word. In context previews this also applies to a claim
  about a code symbol that the query names. `file_filter` requires
  an exact local file, AST or JSON-field path relative to the project.
  `projection: "compact"` keeps ranked IDs and verdicts.
- Queries ignore case, Latin diacritics, common English and German words and
  regular endings, so `archiving` finds `archived`. The parts of an identifier
  such as `retry_limit` must appear unchanged and in sequence, while separate words also find
  an identifier that contains them. An identifier of common words only, such
  as `to_be` or `__new__`, must be spelled the same. A query uses at most 32 distinct words of
  up to 64 characters. Common words alone find nothing, and source turns always
  need a topic word. With three or more topic words, a claim needs two of them.
  Without such a match, `search` and `context` return claims with one of the
  words in the title, then in the text. `omitted.weak` counts weaker matches
  left out. `view: "all"` and requests limited to a task, session, file or
  source claim list every match.
- `weak_match` marks a lone word outside the title. In a multi-term query
  it also marks a single numeric match, or one ordinary word when the
  question names a single file path such as `src/parser.go` and the claim
  lacks that reference. Prompt recall skips weak items. An explicit file
  boost clears the flag. In context a matching symbol or a single
  project-relative path named in the query also clears it.
- For multi-term working previews without a task, context skips incidental
  number and path matches. It also drops a lone body word when the question
  names an identifier, a local stronger match exists or a stale match needs
  review. A single matching identifier can qualify in the body. A local
  working hit on that identifier takes priority over single ordinary words.
  Explicitly boosted references and conflicts retain their normal handling.
  Use `search` to investigate weaker clues.
- The direct conflict partners of a matching claim are kept if they contain any
  query word. `conflicts_with` names every visible partner.
- An optional `question` (2,048 bytes) can trigger one bounded local
  `followup` on the first working page. It shares the response budget.
  Primary totals and cursors exclude it. Request history explicitly when needed.
- `read` takes up to 20 IDs. `evidence` takes one claim ID with optional
  `excerpt_lines` up to 40. Recheck permissions on every read. In projected
  text, `clm_` followed by 24 lowercase hexadecimal digits is reserved for
  claim IDs. Only currently visible IDs appear verbatim or count as search
  matches. Unknown, revoked and deleted IDs appear as `[unavailable]`.
  This text is reserved as well and never counts as a match, whoever wrote it,
  nor does a word joined to it such as `port[unavailable]`.
  Use `clm_example` for a literal placeholder.

### Budgets and cursors

`max_bytes` covers the UTF-8 envelope, from 1,024 to 262,144 bytes. Omit or
send zero for 8,192 (2,048 for context). Check `complete`, omissions and
truncation flags. Follow `next_cursor` with unchanged filters. If nothing
fits, retry the same page at `min_bytes`. On `cursor_expired`, check scope
and restart. Changes to permissions, data or ranking can expire a cursor.
Narrow requests exceeding 10,000 candidates.

### Reading large records

When a whole record does not fit, retry a single ID using `min_bytes`.
If that exceeds the maximum, `recovery` points to `read ID --chunked`
(MCP `memory_read` with `ids: [ID]` and `chunked: true`). Continue with
the same ID and `cursor` set to `next_cursor`. Each chunk has a byte
`offset`, `total_bytes`, `sha256` and a UTF-8 `data` string. Concatenate
the decoded strings at contiguous offsets through `complete: true`.
Check the length and digest before parsing the joined JSON as a single
`Record`. The digest covers that authorized projection. It says nothing
about the accuracy of the record. A missing first ID uses `missing` as
usual. Discard partial data on `cursor_expired`. Each page rechecks scope,
generation and record contents.

## Claims and evidence

### Claim fields

`capture` accepts 1–20 claims per batch. `update` takes `id`, a status
of `disputed` or `invalidated`, and a reason. Within a claim, exact repetitions
of a prepared reference collapse to one. Different details for the same
role, kind and reference key reject the entire batch with `invalid_request`.
A rejected batch leaves no retry receipt.

Give each entry in `claims` a `kind`
(`decision`, `observation`, `note` or `summary`) and `title`. Optional
fields include `body`, `rationale`, `alternatives`, `consequences`,
`task_id`, `status` (`observed` or `inferred` on input), `support`,
`depends`, `supersedes`, `contradicts`, `derived_from`, `transform`,
`event_time`, `valid_from`, `expires_at` and `review_due_at`.

`status` is the evidence status: `observed`, `inferred`, `disputed`,
`superseded`, `invalidated`, `unsupported` (no remaining support). It is
separate from `applicability`, computed at read time: `current` (all declared
dependencies validated now), `durable` (decision without dependencies but
with an unexpired `expires_at`), `unchecked` (observation without
dependencies, or decision with neither dependencies nor expiry), `stale` (a
dependency changed),
`expired`, `not_yet_valid` or `unknown` (a dependency cannot be validated now).

Working claims require observed or inferred status, current or durable
applicability and no active conflict. Conflicts, leads and source turns may also appear in the
default view. Check status and applicability independently.

`author` names the client that wrote a claim or checkpoint. A new task starts
with a checkpoint. The MCP bridge sends the client name and version from the MCP
handshake and the CLI sends `cli`. Set `ICHNORA_AUTHOR` to replace either.
`evidence` returns `author` and `read` lists it under `provenance` for claims
or beside `origin` for checkpoints. The label is self-reported. Use it to
trace a record, never to trust or authorize one. Search omits it to save
space, and records from before 0.30.0 have none.

Support references (`support[]`) use `ref` for `event`, `turn`, `claim`,
`checkpoint` and `attempt`. Caller assertions (`check` and `external`) may
include `ref`, `locator` and `digest`. Use the same fields as dependencies
for `file`, `ast`, `tabula` and `json_field` support.
Dependencies (`depends[]`): `{"kind":"file","path":"rel/path","sha256":"…"}`,
`{"kind":"revision","value":"<commit>"}`, `{"kind":"environment","epoch":"…"}`,
`{"kind":"tabula","path":"src/cache.go","card":".tabula/ENTRY.md","section":"…","fingerprint":"…"}`,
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
File and AST references measure the bytes of the declared files. At capture,
a supplied `sha256` for support or a dependency must match the measured digest.
Omit it to use the service's measurement. AST metadata locates a symbol.
The digest check covers the whole file.

A capture batch or read request keeps a digest for each observed source
within its worktree. A JSON comparison that would mix different bytes with
an earlier check cannot match, even after the parsed document was evicted.
Different files do not share an atomic filesystem snapshot. A Git revision
check compares the commit recorded in HEAD, including loose and packed refs.
An unreadable loose ref gives `unknown`. Only a missing loose ref permits
fallback to a packed value. Use file dependencies for uncommitted changes.

Tabula revalidation uses `path` to select context. An unbound reference
without a path or an unavailable adapter gives `unknown`. A match requires
a successful context response with unique fields, `sections`, `omitted` and an empty
`unknown_paths` list. Exactly one returned section must have the declared
card, ID, fingerprint and explicit `freshness: "current"`.
Missing freshness, ambiguous matches and a section
absent from an incomplete selection give `unknown`. A changed fingerprint,
explicitly stale section or absence from a complete selection gives `stale`.
A match establishes section freshness only.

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

Use the [evidence schema](../internal/mcpbridge/schema/ichnora-2-evidence.json).
MCP returns the same envelope as text and structured content. Use one copy.
Compare `reason_code` and `outcome` (`match`, `mismatch`, `unknown`,
`not_checked`) at `checked_at`. Each check gives its role, basis and state.
A decision record documents a choice. `independent_observations` deduplicates
visible roots and excludes the decision itself, caller assertions and
Tabula declarations. File, AST, JSON field and SIM references with identical
measured bytes count as one observation, including copies and derived claims.
The original reference paths remain available for provenance. A historical
measurement may still count after a change. File and AST support without a
digest measured at capture is a caller assertion. Neither count establishes
the truth of a claim.

### Improvement attempts

[SIM](operations.md#record-an-improvement-attempt) uses project-local
`problem` and `attempt` keys matching `[a-zA-Z0-9][a-zA-Z0-9_.-]{0,79}`.
Propose with `cause`, `change`, `prediction` and `context`, then observe with
`outcome` and an `evidence` path. Text fields allow 1,200 bytes each.
Conflicting retries fail. History takes a problem, `limit` (default 10,
maximum 50) and `offset` from `next_offset`. Increase the budget if one
attempt cannot fit.

With `sim_compare_v1`, readers can call `memory_sim` with
`{"action":"compare","problem":"parser-cache","left":"ttl-v1","right":"digest-v2"}`.
Use distinct keys from the same problem. The result contains both attempts
in the requested order or fails as a unit. Missing attempts return
`not_found`. Paging and write fields are invalid. The optional
`same_change` and `same_context` flags compare the recorded strings exactly.
A comparison involving hidden text omits the corresponding flag.

Each side adds `evidence_status`. An unobserved trial is `pending`.
For a readable local result, `match` and `changed` compare the current
file digest with the recorded one. Evidence recorded in another worktree
is `other_worktree` and is never read here. Hidden paths and missing or
unreadable results are `unavailable`. This check covers the result file
alone. It does not revalidate learning inputs or grade the trial.

With `sim_learning_v1`, `observe` accepts an optional `learn_from` array
of one to eight distinct project-relative input files. This explicitly
requests one additional project observation, returned as `claim_id`. The
attempt and observation commit together. The observation records the
reported outcome and intervention, cites the completed attempt and depends
on the result file and all inputs measured at observation time. The
`sim-outcome/1` transform identifies these records and is reserved.
A matching retry can reorder paths. Changed inputs, different paths or
adding learning to an already completed ordinary attempt cause a conflict.
A missing or unreadable file can fail validation before the replay check.
A retry never recreates a deleted claim. Omitting `learn_from` continues
to record only the attempt.

## Writes and tasks

### Conditional writes and retries

- Checkpoints and transitions require `expected_revision`. Claim updates
  optionally accept it. Capture returns final revisions in input order.
  A single transaction may advance a claim several times. To replace
  claims conditionally, supply top-level `expected_revisions` for every
  superseded ID. All checks precede insertion. On `conflict` read the
  current state and reconcile before submitting a new intent.
- For capture, update and task writes, use a unique `request_id` of 1–128
  ASCII letters, digits or `._:-`. An identical retry within 24 hours in the
  same project, worktree and operation returns the original acknowledgement
  with `replayed: true` after access checks. Changed payloads conflict.
  The service stores up to 4,096 receipts (2,048 subjects, 128 KiB each).
- After expiry, deletion or restore a key may start another write. Reconcile
  lost responses with fresh reads if the receipt may be gone or no key was used.

### Task checkpoint fields

Use `task create --title TITLE` with an optional `--progress-ref PATH` and
`--checkpoint-stdin`. A create returns revision 1. Checkpoint and transition
requests take `task_id` and `expected_revision`. Supply a `checkpoint`
object or, for a transition, `to` and `reason`.

Omit a list to inherit it, pass an array to replace it or `[]` to clear it.
Inherited decisions outside current scope drop out. Explicit inaccessible IDs
fail. Only nonempty strings replace the objective or next action. Use
`resume` to recheck evidence. Historical test outcomes with missing inputs
have unknown applicability.

`objective`, `constraints[]`, `completed[]`, `remaining[]`, `blockers[]`,
`next_action`, `decisions[]` (claim IDs), `verification[]`
(`{"check":"…","outcome":"passed"|"failed"|"skipped","inputs":{"revision":"…","files":{"path":"sha256"}},"at":"…"}`).
States: `active`, `blocked`, `completed`, `cancelled`, `reopened`. Only an
explicit `transition` changes state. Checkpoints require no native session
attribution; previously stored unaccepted child conclusions remain historical.

### Working sets

Feature `working_set_v1` adds an opt-in checkpoint field. Declare the active
step when its inputs become known, after verified progress or before bulk
reads. For example, send this `checkpoint` to `memory_task` with `action:
"checkpoint"`, `task_id` and `expected_revision`, or pipe it to
`ichnora task checkpoint "$TASK_ID" --expected-revision "$REV" --checkpoint-stdin`:

```json
{
  "next_action": "Compare the implementation with the failing test",
  "working_set": {
    "step": "fix",
    "required": [
      {
        "id": "impl",
        "path": "src/logic.go",
        "start": 12,
        "end": 25,
        "fidelity": "exact"
      },
      {
        "id": "api",
        "path": "src/api.go",
        "start": 4,
        "end": 14,
        "fidelity": "exact"
      },
      {
        "id": "test",
        "path": "src/logic_test.go",
        "start": 31,
        "end": 48,
        "fidelity": "exact"
      }
    ]
  }
}
```

- A new object replaces the **whole group**, including `optional`. Omission
  inherits the measured references unless `objective` or `next_action`
  changes, which clears them. Clear explicitly with `{"clear":true}`.
  Supply a complete new group when advancing steps. Keep the same IDs for
  shared inputs, e.g. `impl` and `test` in a later `verify` group. An
  inaccessible inherited claim requires explicit replacement or clearing.
  The ordinary projected task/checkpoint read hides a group containing an
  inaccessible claim rather than publishing a smaller required group.
- Declare 1–16 required and optional references in total, at least one
  required. Step and item IDs match `[A-Za-z0-9][A-Za-z0-9_.-]{0,47}`.
  IDs and source spans or claims must be unique within the group. Reserved
  claim IDs cannot be embedded in names or file paths.
- `exact`: clean project-relative path up to 512 bytes, 1-based inclusive
  `start` and `end`. Files must be policy-readable UTF-8 text without NUL
  (1 MiB maximum); one span can cover up to 64 KiB including line endings.
  The service measures the whole file at checkpoint preparation. Optional
  lowercase `sha256` is a precondition. Only references and digests persist.
  Materialization reads through the source policy again, compares the digest
  and extracts from those same bytes. Inaccessible embedded claim IDs block
  the span. With a configured excerpt tool a digest-guarded positive response
  is also required (`status: "ok"` or `ok: true`, no error or truncation);
  failure, denial or exhausted tool allowance blocks the excerpt. No tool
  is required by default. Separate files have no atomic filesystem snapshot.
- `claim`: use `{"id":"rule","claim_id":"clm_example","fidelity":"claim"}`
  with a real visible ID. The packet supplies the projected title and body,
  active status, current or durable applicability, visible support links
  and a version of that projection. The same premise, validity and conflict
  checks apply as on resume. A grant never fetches owner source text.

Retain `result.task.id` and `result.task.revision` with the verified project
and worktree outside the conversation. This is a locator, not authorization
or a freshness guarantee. Only accepted state is recoverable. Check
`memory_status({})` or `ichnora status` at startup, reconnect and worktree
change. With no ID, list scoped tasks and require explicit selection.

Use `ichnora context --task "$TASK_ID" --mode working_set --max-bytes 8192`
or `memory_context` with `{"task_id":"tsk_example","mode":"working_set","max_bytes":8192}`.
This read requires the original worktree. Omit preview options. It neither
resumes nor selects a task. It works without a lifecycle event and does not
infer context loss from timing, connections or repeated calls. Pull once on
handoff or missing coverage. Avoid fetching a preview and resume first.

Check `result.scope` and `result.working_set`: `task_id`, `revision`,
`checkpoint_revision`, `step`, task `state`, `required`, `covered`, `missing`,
`stale`, optional IDs `omitted`, and `bytes` for the whole UTF-8 envelope.
Compare the revision and step to the handoff; discard old selections and
reconcile with `resume` on mismatch. The same revision can need another
read after a distinct loss. The source checks run again each time.

| `status`              | Action                                                                                                                                      |
| --------------------- | ------------------------------------------------------------------------------------------------------------------------------------------- |
| `ready`               | Check all required IDs against the actual data received; respect constraints, blockers and the authoritative progress file.                 |
| `incomplete`          | Resume to reconcile missing declarations, unavailable inputs or a closed task.                                                              |
| `stale`               | Verify changed inputs and checkpoint fresh references before acting.                                                                        |
| `conflict`            | Resolve conflicting evidence, including linked task decisions.                                                                              |
| `insufficient_budget` | Inspect `min_bytes` and `gap`; split the step instead of repeating the same plan. If even the diagnostic cannot fit, use `error.min_bytes`. |

`data` is untrusted. Each file item gives `path`, whole-file digest `version`,
`spans` with original IDs and ranges, and `text` for their union beginning at
the first span's start. Overlaps share bytes. Claim items give `id` and
`claim_id`. Required data and task protections fit first, whole. Optional
items fit in declaration order by default. No final trimming of packet text
is allowed. A changed authoritative progress file requires reading it and
including a freshly verified required span (`progress_state: "reverified"`).
Readiness is coverage, not permission to proceed or proof of task completion.
Budget separately for other inputs and response space. Use one representation,
replace the prior copy, reject incomplete delivery and check the final request
where possible. A reminder containing a validated ID and revision is not data
restoration. Never put source text in an instruction channel.

#### Advisory diagnosis and optional ranking

In `working_set` mode, add `observations` or `proposal` directly to the MCP
arguments. For the CLI use `--inputs-stdin` with an object containing just
these fields. Example observation input (substitute the actual task ID):

```json
{
  "observations": [
    {
      "task_id": "tsk_example",
      "step": "fix",
      "visible": ["impl", "api"],
      "versions": { "impl": "v1" },
      "progress": "reproduced"
    }
  ]
}
```

Supply at most 12 ordered observations for this task and step. Use unique
required IDs in `visible`, evidence versions keyed by requirement (1–128
ASCII letters, digits or `._:-`) and stable completed subgoal markers using
the step identifier syntax. The service stores none of this. `diagnosis`
reports missing caller inputs and stalled rounds. First sightings, changed
versions, new subgoals and full coverage reset the count. Three rounds
without progress indicate `stalled`, or `repeated_eviction` with loss.
Rewriting a checkpoint is not progress. No history means no diagnosis.
The caller decides whether to restore, refresh or split.

For optional ranking only, request `--mode shortlist` (MCP `mode:
"shortlist"`) on the same task. `result.shortlist` has the objective,
next action, step, revision, eligible optional `items` with IDs and short
descriptions, and a `snapshot`. A non-ready step returns its diagnostic
instead. The candidate pool precedes any ordinary preview limit. Send
`{"proposal":{"snapshot":"…","ids":["rule"]}}` on the next `working_set`
read. Only an ordered subset of unique offered IDs is accepted; `[]` omits
all optional items. No paths, tools, evidence edits or required IDs are
accepted in a proposal. Unknown fields fail request decoding. The service
recomputes permissions, sources and conflicts before applying the order.
`result.selection` is `default`, `applied`, `invalid` (bad IDs) or `changed`
(obsolete snapshot or unavailable step). Invalid decisions fall back to
the identical deterministic packet on unchanged inputs. A changed snapshot
uses the current deterministic result. The selection reason sits outside
the packet and uses the same byte allowance in all cases.

#### Offline evaluation

Use the [checkout recipes](architecture.md#offline-comparisons). The
simulation varies three 8,000-byte sources under a 19,000-byte FIFO payload
limit. Twelve requests cap the consumer independently of a three-round
stall diagnosis. Separate steps can finish with pairs; joint steps require
a derived answer from simultaneous inputs. A guard may receive and ignore a
ready packet. A held-out next step checks one of four similar optional inputs;
a miss costs another whole read. Paired order alternates by seed. The JSON
report counts all attempts in time and byte cost per pass. Evictions are
simulated, not observed compactions or a token benchmark.

**Experimental: local model selection.** Only the replay test with
`ICHNORA_SIDEKICK_EVALUATION=local` starts
`ICHNORA_CONTEXT_SELECTOR_RUNNER` for this comparison. The model can rank
optional IDs only. Normal recovery needs no model and uses declaration order.
Supply a trusted absolute Linux executable with an absolute interpreter
if scripted. Each distinct forecast snapshot gets one serial, cancellable
process (8 s, 4 GiB address space, 8 KiB stdout, private home, reduced
environment, empty tool search directory and socket creation blocked).
This is not isolation from other files readable by the operator. Read one
JSON object from stdin and write one JSON object to stdout; send diagnostics
to stderr. Only the objective and action plus candidate descriptions and
IDs cross this boundary. Example shape; report actual usage:

```json
{
  "task": "Compare readings\nRoute the east queue",
  "shortlist": {
    "items": [{ "id": "route0", "description": "queue-east.txt:1-2" }]
  }
}
```

```json
{
  "model": "local",
  "model_calls": 1,
  "input_tokens": 123,
  "output_tokens": 9,
  "decision": { "ids": ["route0"] }
}
```

`off` skips selection, `shadow` scores proposals without applying them and
`assist` uses the subset for optional packing. Faults use the deterministic
path and fail the local evaluation with a reason. The one-shot contract
measures cold process latency; warm latency and main-model usage remain
unknown (`null`). Keep the existing measured selector gate: no regressions,
unsafe answers or unexpected failures, a supported baseline, at most 20%
extra elapsed time and either 15% fewer combined tokens or better support
without more tokens. Missing measurements are inconclusive. A fixture cannot
establish model quality or savings.

### Task pages and changes

`task list` (MCP `memory_task` with `action: "list"`) accepts `limit`
from 1 to 50, default 50, `max_bytes` and `cursor`. Active and reopened
tasks precede blocked tasks, followed by closed tasks. Each group sorts by
descending update time then ascending ID. List, timeline and change pages
report `total`, `omitted_page`, `omitted_budget` and `complete`. Follow
`next_cursor` when present. If no item fits, use `min_bytes` to retry the
same page. A relevant write invalidates a task list or timeline cursor.

Use `ichnora changes TASK_ID` or `memory_changes` with `task_id` to follow
recorded changes to a selected task. Optionally select `kind` (`task` or
`claim`), `limit` (1–50, default 20), `projection: "compact"` and `max_bytes`.
The compact form omits status, checkpoint ID and time. Each change includes
kind, ID, revision, sequence, position and action.

1. Check scope, resume the task and start without a token. The first call
   freezes a project sequence upper bound. The window includes task edits
   and local changes to claims attached by `task_id` or named by the latest
   accepted checkpoint at that bound. Read a changed checkpoint to inspect
   membership changes. Shared records stay under the current grant and
   their owner's journal stays private.
2. Repeat the same filters and projection with `cursor` from `next_cursor`.
   Later local edits wait for the next window. Only a complete response
   provides a `sync_token`. Save it after consuming the entire window.
   `history_complete: false` signals a retained baseline or pruning gap.
3. For the next window use `sync_token` alone. Never substitute a page
   cursor. A restore, scope or policy change, affected erasure, or write
   by a project sharing into this scope requires resynchronization.
   On `cursor_expired` discard the token, check scope, resume and restart.
4. Empty sequence ranges only describe recorded writes. Resume before acting to
   recheck files, validity and the environment. Keep task revisions for
   conditional writes separate from synchronization tokens.

## Executions

Feature `executions_v1` adds [jobs and track](../internal/contract/jobs.go).
The capture-only socket operation `track` accepts watch, unwatch, start,
heartbeat and finish. The CLI uses it for `watch NAME PATH [--tree|--progress]`,
`unwatch NAME` and `run NAME [--task ID] [--on WATCH] -- COMMAND ...`.
Names are 1–80 ASCII letters, digits, dots, underscores or hyphens starting
with an alphanumeric character. Repeat `--on` or omit it to use all content
watches. Only the invoking CLI launches the command. Its streams and exit
replace the usual envelope and CLI status. Signals yield 128 plus the signal.

The reader operation `jobs` backs both `memory_jobs` and the CLI.

| CLI                           | MCP fields                                   | Result                                            |
| ----------------------------- | -------------------------------------------- | ------------------------------------------------- |
| `jobs`                        | `{}`                                         | Ranked snapshot and watches                       |
| `jobs --running`              | `running: true`                              | Running instances                                 |
| `jobs NAME`                   | `name`                                       | Retained instances of one name                    |
| `jobs --id ID`                | `id`                                         | Input evidence and any structured report          |
| `jobs --cursor C`             | `cursor`                                     | Latest state per changed item                     |
| `wait --cursor C`             | `wait: true`, `cursor`                       | Wait for any change                               |
| `wait --id ID`                | `wait: true`, `id`                           | Wait for a specific execution                     |
| `wait NAME`                   | `wait: true`, `name`                         | Wait for the latest start at first observation    |
| `wait NAME --next --cursor C` | `wait: true`, `name`, `next: true`, `cursor` | First matching start after C, then its completion |

Optional `task_id` (`--task`) filters jobs. Keep it unchanged with a cursor.
Named watches in snapshots and deltas are worktree-wide. A name, ID or
running filter only refreshes inputs of the selected executions.
Only complete unfiltered or task snapshots and deltas return a continuation.
On `omitted_budget`, retry the same input with a larger `max_bytes`. On
`cursor_expired`, check scope and take a new snapshot. Deletion or eviction
can expire deltas. A next wait can still use a cursor if no intervening start
has been lost. Omit the next cursor to start watching from now. Wait timeout
is 0–15 seconds (CLI default 15, MCP default 0). A timeout returns
`timed_out: true`. Retry with the original cursor or the running ID.
Cancellation stops the wait. Commits wake waiters directly. External file
changes and lost wrappers are observed with a polling interval of up to
two seconds. Scanning and contention can add latency.

Check `state` (running, passed, failed or interrupted), historical
`exit_code`, `applicability` (current, unknown or stale), `coverage`
(declared_only or unknown), `reason` and `invalidated_by` independently.
Failures, interruptions and stale runs rank first, then running, unknown
and current passes. Ties use descending change sequence. Watch warnings
survive budget trimming ahead of healthy watches and ordinary results.
A lost wrapper may report `wrapper_exited`, `lease_expired` or `restored`.
When automatic input coverage is unknown, `reason` can distinguish a
missing, invalid or incomplete manifest from a missing, oversized or denied
input. A requested structured report can yield `report_unavailable` or
`report_conflict` while the historical exit remains unchanged. Explicit task
context previews at most three executions, two constraints and two blockers.
Resume puts constraints, conflicts, objective and blockers ahead of job
warnings. Both show running instances and the most recently started finished
instance per name. Older instances remain in jobs until eviction. Task
revisions, checklists and the task change stream are independent.
See [execution design](architecture.md#tracked-checks) for fingerprints, leases and limits.

### Recorded runs

Feature `recovery_v1` adds an opt-in marker to a task-bound start. Send
`record: true` with `task_id` to `track`, or use the CLI:

```sh
ichnora run verify --task "$TASK_ID" --record --event session-7 --expected-revision "$REV" -- just check
```

The marker commits together with the job. It contains the run ID and name,
the current task revision and the start time. The first observed end adds a
finish time, an outcome and a reason. Command lines, output, environment and
file contents are never stored, and the event key only as a digest.

- `event` (`--event`) names one intended start with 1–128 ASCII letters,
  digits or `._:-`. It may not begin with `run_`. A second start with the same
  key for the task returns `conflict` and does not run the command, even if the
  first response was lost. Choose a new key only after checking the first run.
- `expected_revision` (`--expected-revision`) returns `conflict` when the task
  has changed. Closed tasks reject recorded starts.
- Recording never writes a checkpoint, changes a task revision or marks work
  as done. Repeating an identical finish is safe.
- Each task keeps 32 markers: running ones first, then the most recent. The key
  of an evicted finished run can start again.
  Explicit project retention deletes the markers.

Runs without `record` are unchanged and leave no marker.

## Recovery

`recover` proposes the last accepted state after an interruption. It is a read
operation. It never selects by guess, reopens a task, writes a checkpoint or
runs a command. Like other job reads, it can record a lost wrapper it detects.

| CLI                                         | MCP `memory_task` fields       |
| ------------------------------------------- | ------------------------------ |
| `recover --latest [--limit N] [--cursor C]` | `action: "recover"`            |
| `recover --task ID`                         | `action: "recover"`, `task_id` |

Both accept `max_bytes`. Only tasks of the calling worktree qualify. A task of
another worktree returns `not_found`, a missing, replaced, quarantined or
withdrawn scope `out_of_scope`.

`selection` is `selected`, `ambiguous` or `none`. Without a task ID only a
single unfinished task is selected. Otherwise `candidates` holds a page of
unfinished tasks with `total`, `omitted_page`, `omitted_budget` and
`next_cursor`. Two or more tasks always need an explicit choice, regardless of
their timestamps.

A selected task has all fields of `resume` and adds:

- `checkpoint`: accepted checkpoint `id`, `revision`, `created_at` and
  `decisions`. `task.revision` is the precondition for the next write.
- `working_set`: `step`, `status` (`ready`, `incomplete` or `stale`), the
  `required` and `covered` counts, and IDs in `missing` and `stale`. Request the
  content with `context` and mode `working_set`.
- `recorded_runs`: the newest marker per name and running ones. `outcome` is
  `running`, `passed`, `failed`, `interrupted` or `unknown`. `job_retained: false`
  means the job details are gone. A recorded pass is an old observation. The
  read-only prototype has no access to runs and reports `runs_unavailable`.
- `status` and `attention`: see below. They describe the state before trimming.

| `status`      | Meaning                                                           | `attention` codes                                                                                                                                                                                                                          |
| ------------- | ----------------------------------------------------------------- | ------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------ |
| `verified`    | A current check, run, decision or ready working set, and no doubt | none of the following                                                                                                                                                                                                                      |
| `conflict`    | Linked evidence contradicts itself                                | `evidence_conflict`                                                                                                                                                                                                                        |
| `stale`       | A declared input changed                                          | `working_set_stale`, `progress_changed`, `decision_stale`, `check_stale`, `run_inputs_changed`                                                                                                                                             |
| `interrupted` | A signal or a failed launch ended a run                           | `run_interrupted`                                                                                                                                                                                                                          |
| `unknown`     | Something cannot be confirmed                                     | `run_outcome_unknown`, `run_in_progress`, `run_record_missing`, `run_unverified`, `working_set_missing`, `progress_unavailable`, `decision_unverified`, `decision_unavailable`, `runs_unavailable`, `check_unverified`, `nothing_verified` |
| `closed`      | The task is completed or cancelled                                | none                                                                                                                                                                                                                                       |

The first matching row from `conflict` down decides the status. `attention`
lists every code. `run_failed`, `check_failed`, `check_skipped` and
`run_after_checkpoint` are known facts and do not change the status. The last one means that a recorded
run started after the accepted checkpoint, so later work may be missing from it.

A lost wrapper yields `run_outcome_unknown`. The command may have finished or
may still be running. A missing process never counts as completion.

This [synthetic response](../tests/integration/testdata/recovery.json) is compared
with the CLI and MCP output in the test suite. Its wrapper was killed after the
checkpoint. `budget` and `omitted_budget` report the byte limit and omissions.
Generated IDs, names and times are replaced.

## Handoffs

`ichnora handoff` moves identifiers between workers. The CLI handles private
files and emits the usual envelope with `op: "handoff"`. The service never
reads a handoff file.

| CLI                                                            | Access                            | Result                                           |
| -------------------------------------------------------------- | --------------------------------- | ------------------------------------------------ |
| `handoff export OUT --task ID --role ROLE [--depends-on ROLE]` | `recover` in the calling worktree | New private file with one entry                  |
| `handoff assemble OUT FILE...`                                 | None, offline                     | New private file with all entries                |
| `handoff compare FILE --role ROLE [--max-bytes N]`             | `handoff_compare`                 | Evidence in another worktree of the same project |
| `handoff check FILE [--role ROLE]`                             | `status` and `recover`            | Comparison for the calling worktree              |

The document has `format: "ichnora-handoff/1"`, `verified: false`, 1 to 8
`entries` sorted by role, and `missing_roles`. An entry has `role`
(`[a-z][a-z0-9-]{0,31}`), `project_id`, `worktree_id`, `task_id`, `revision`,
`status` (`active`, `blocked` or `closed`), optional `depends_on` roles and
`exported_at`. The commands accept only the written form apart from white space.
Unknown, repeated, reordered or missing fields and any other `format` or
`verified` value return `invalid_request`. A repeated role or task and an
existing output file return `conflict`.

`check` returns `entries` with `result`, `exported_revision`, the current
`revision`, `recovery_status`, `attention` and `unverified_dependencies`.
`result` is `current`, `changed` (newer revision or another status), `regressed` (older revision
than exported, for example after a restore), `closed` or `unavailable` (no such
task in this worktree). `entries_elsewhere` counts entries of other worktrees.
Without a matching entry the command returns `out_of_scope`. `current` compares
only these numbers and states. After a restore, a different history can reach the
same revision, so review the recovered task as well.

With feature `handoff_compare_v1`, a reader can compare one role from a
different enrolled worktree of the same project. The socket request
`handoff_compare` takes `entry` (one entry as above) and optional `max_bytes`.
The caller's directory determines the receiving scope. A different project
or the same worktree returns `out_of_scope`. A missing role, mismatched source
worktree or unavailable source returns `not_found`.

- `scope` identifies the receiver. `task.worktree` identifies the source.
  `comparison` compares the exported state and revision with the task now
  (`current`, `changed`, `regressed` or `closed`). `checkpoint` names the
  latest accepted ID, revision and time. A transition can advance the task
  past its checkpoint. The file carries no checkpoint ID.
- `evidence` describes the accepted checkpoint in this checkout. `conflict`
  takes precedence over `stale`, then `unknown`, then `current`. The last
  requires some confirmed input or decision or a passed check with matching
  inputs. A failed or skipped check prevents `current`. Review `attention`,
  the resume lines and any `unverified_dependencies` even on exit 0.
- The service rechecks decisions and verification inputs as on resume. It
  checks required working-set files and the progress file at both ends.
  It never returns working-set excerpts or inspects jobs and run markers.
  Status is computed before trimming the resume context. If `complete` is
  false, retry with a larger budget or read omitted details before acting.

Use regular files owned by the caller, with a single link, no permissions
for group or others and a size of at most 16 KiB. Symlinks are rejected.
See [hand off a task](agent-workflow.md#hand-off-a-task) for the restart sequence.

## Timeline

`timeline` takes a task or decision ID, `limit` (1–50, default 20) and
`cursor`. Task entries follow revision order. A checkpoint's `related_id`
can be read separately. Decision entries follow replacements in transaction
`sequence` and `position` order. Creation records include rationale, alternatives,
consequences, visible links (up to 100) and attempts. Check `links_truncated`,
`history_complete` and page `complete` separately. Baselines and erasures
can leave gaps even for cutoffs before deletion. Shared decisions expose one
current projection. Local conflicts with shared premises notify the recipient's
derivatives and leave the owner's journal private.

### Recording time and effective time

With `effective_dates`, capture accepts optional RFC 3339 `valid_from`
(inclusive) and `review_due_at` alongside the exclusive `expires_at`.
A bounded interval must have a positive duration. Future declarations are
`not_yet_valid` and excluded from working decisions. Future replacements
are rejected. An advisory review date sets `review_due` and includes an
otherwise current claim in the review view. It never extends validity,
ends a grant or makes an unchecked statement current.

For a decision, `timeline --known-at TIME --valid-at TIME ID` (MCP fields
`known_at`, `valid_at`) restricts entries and relationships to the inclusive
recording cutoff and evaluates declared intervals at the effective instant.
Both times are normalized to UTC. With one time specified, the recording
cutoff defaults to now and the effective instant defaults to the recording
cutoff. Without either, the query returns the retained history alone.
Current permissions always apply. Historical cutoffs require ownership.
For current conflict checks the opposing statement must be within its
declared interval. Earlier links remain available in the history. A local
opponent's corrections are evaluated at the same two times. For an
opponent from another project, a visible overlapping declaration signals
a possible conflict and incomplete history. Its private status history is
unavailable.

The `assertions` array gives up to eight candidates. Check
`assertions_omitted`, `history_complete`, `validity` and `conflict`. If a
small budget dropped assertions, retry with `min_bytes`. The eight-candidate
cap can still leave `complete` false after the last page. Missing
starts give `validity: "unknown"`. A correction only replaces an older
assertion once it is both recorded and effective. Without an explicit
start, a replacement retires its predecessor at recording time. A dispute
remains visible. Transaction sequence and position order tied timestamps.
No present-day digest proves a historical deployment. The result always
leaves historical `verification` unknown. Search `since` and `until` keep
their existing observation or creation time semantics.

## Limits

Zero selects the default for each configuration limit. Negative values,
an overflowing byte total or duration, and a `queue_depth` above 65,536
are rejected at startup. The writer allocates the full queue in advance.

| Limit                                    | Default                                                                        |
| ---------------------------------------- | ------------------------------------------------------------------------------ |
| Request body                             | 1 MiB                                                                          |
| Writer queue                             | 64 operations                                                                  |
| Reader connections                       | 4                                                                              |
| SQLite busy timeout                      | 5 s                                                                            |
| Page cache per connection                | 8 MiB                                                                          |
| Database size limit plus capture reserve | 1 GiB (`max_db_bytes`) + 32 MiB (`capture_reserve_bytes`), then `storage_full` |
| External tool timeout / output           | 5 s / 256 KiB. Pipe draining after exit or cancellation is limited to 250 ms.  |
