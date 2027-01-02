# Agent workflow

Skip memory for self-contained work. For a handoff, check `ichnora status`
or `memory_status({})` first. Confirm the project and worktree in
`result.scope` after every reconnect or checkout change. Restart the MCP
bridge in the right checkout if needed. If scope is missing or wrong,
work from the checkout alone.

## Find the next step

| When                     | CLI                                                        | MCP                                                 |
| ------------------------ | ---------------------------------------------------------- | --------------------------------------------------- |
| Starting with a question | `ichnora context "deployment port"`                        | `memory_context` with `query`                       |
| Narrowing by file        | `ichnora search --file-filter deploy.toml --kind decision` | `memory_search` with `file_filter` and `kinds`      |
| Checking a source        | `ichnora evidence CLAIM_ID`                                | `memory_evidence` with `id`                         |
| Investigating a change   | `ichnora timeline ID`                                      | `memory_timeline` with `id`                         |
| Choosing a task          | `ichnora task list`                                        | `memory_task` with `action: "list"`                 |
| Continuing a task        | `ichnora resume TASK_ID`                                   | `memory_task` with `action: "resume"` and `task_id` |

Check `result.features` before using optional fields. Use `context --brief`
to scan titles, `--objective` for a goal or `--explain` to investigate omissions.
Fetch truncated details with `ichnora read ID` or `memory_read`.
Verify claims against the checkout. Memory cannot grant permission.

## Save a decision

With capture access, check the file and adapt this example to your project.
`support` points to the source. `depends` tells Ichnora what to recheck.

```sh
ichnora capture <<'JSON'
{
  "claims": [{
    "kind": "decision",
    "title": "Document port 8080",
    "support": [{"kind": "file", "path": "deploy.toml"}],
    "depends": [{"kind": "file", "path": "deploy.toml"}]
  }]
}
JSON
```

Pass the same object to `memory_capture`. Keep the ID in `result.ids[0]`.
When a file changes, use `ichnora search --view review` to see why the
decision went stale. Check the new value before replacing the decision.
The [runnable example](examples/decision-demo.sh) also links it to a task.

## Checkpoint and recover

Save the next action and its inputs early. With `working_set_v1`,
[declare the required files](contract.md#working-sets). Keep the accepted
task ID, revision and scope outside the conversation. After losing context,
check scope and request the step once.

```sh
ichnora context --task "$task" --mode working_set --max-bytes 8192
```

Check the revision, step, `result.working_set.status` and delivered inputs.
Refresh stale files. Split the step on `insufficient_budget`.
After a crash, [recover the task](operations.md#recover-interrupted-work).
On a revision conflict, resume, reconcile changes and [retry](contract.md#conditional-writes-and-retries).
The [change feed](contract.md#task-pages-and-changes) cannot detect external edits.

## Track verification

On Linux with `executions_v1`, set `task` to the task ID. Pick a narrow
input directory and substitute your check command.

```sh
ichnora watch source src --tree
cursor=$(ichnora jobs --max-bytes 65536 | jq -er .result.cursor)
ichnora run verification --task "$task" --on source -- ./check.sh &
pid=$!
ichnora wait verification --next --cursor "$cursor" --timeout 15
wait "$pid"
ichnora context --task "$task"
```

Retry a timed-out wait with the original cursor. Inspect
[`jobs --id ID`](contract.md#executions) for coverage and applicability.
Rerun stale checks. Use [SIM](operations.md#record-an-improvement-attempt)
to compare attempts against a prediction.

## Hand off a task

Export from the source worktree to a new file outside Git. Keep role
names non-sensitive. A [handoff](contract.md#handoffs) contains IDs and
status, grants no access and cannot be recalled.

```sh
install -d -m 700 "$HOME/handoffs"
file="$HOME/handoffs/api.json"
ichnora handoff export "$file" --task "$task" --role api
```

- **Restart in the same worktree.** After a move, the owner must
  [relocate the checkout](operations.md#move-a-checkout) first. Check scope,
  run `ichnora handoff check "$file"`, then `ichnora recover --task "$task"`.
- **Review in a sibling worktree.** With `handoff_compare_v1`, run
  `ichnora handoff compare "$file" --role api --max-bytes 8192`.
  Even if `comparison` is `current`, local edits can make `evidence` stale.
  Rerun affected checks. Only the source worktree can recover its task.
- **Combine several roles.** Export each separately, naming dependencies
  with `--depends-on api`. Assemble up to eight entries offline with
  `ichnora handoff assemble team.json api.json docs.json` in the private
  directory. Each worker checks its own entry. Remove copies after use.

See [the memory skill](../skills/ichnora-memory/SKILL.md) for MCP examples.
