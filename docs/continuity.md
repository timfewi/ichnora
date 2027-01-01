# Continuity after moves and interruptions

This guide connects the operator steps for moved checkouts, interrupted agent
sessions and small teams. All names, paths and IDs are synthetic. For details,
see [operations](operations.md) and the [contract](contract.md).

Ichnora keeps identity, history and the last accepted checkpoint. It does not
move files, repair Git links, restore lost edits, start agents or repeat
commands.

## First installation and later control

Host configuration sets a limit once. Everything after that is a runtime
command for the owner and needs no rebuild, edited configuration or restart.

| Step               | When                         | How                                                                |
| ------------------ | ---------------------------- | ------------------------------------------------------------------ |
| Install or upgrade | Once per version             | Package or [NixOS module](operations.md#optional-nixos-module)     |
| Allow quarantine   | Once, optional               | `prune_missing_projects` or `pruneMissingProjects`, off by default |
| Pause or resume    | Any time, effective at once  | `ichnora cleanup pause`, `resume`, `status`                        |
| Move a checkout    | Any time                     | `ichnora relocate preview`, then `apply`                           |
| Recover a task     | After an interruption        | `ichnora recover --latest` or `--task ID`                          |
| Reconnect a team   | After a restart of a team    | `ichnora handoff export`, `assemble`, `check`                      |
| Erase memory       | Only by an explicit decision | [Retention](operations.md#retention) preview and apply             |

With the host setting off, `cleanup resume` cannot enable scans. A pause
survives restarts. Status features `cleanup_control_v1`, `relocation_v1` and
`recovery_v1` show what a running service supports.

## Walkthrough: two workers and a manager

Project `shop` has a primary checkout and a linked worktree `shop-api`. Project
`docs` is independent. One worker uses `shop-api`, one uses `docs`. The manager
works in `/home/alice/team`, outside of both, and has no project scope.

### 1. Before the interruption

Each worker checkpoints its task and may record a run. Each one then exports a
handoff from its own checkout into a private directory:

```sh
install -d -m 700 /home/alice/team
cd /home/alice/code/shop-api
ichnora handoff export /home/alice/team/api.json --task tsk_… --role api
cd /home/alice/code/docs
ichnora handoff export /home/alice/team/docs.json --task tsk_… --role docs --depends-on api
```

The command prints what it wrote. Review it before sharing. An export contains
one entry:

```json
{
  "format": "ichnora-handoff/1",
  "verified": false,
  "entries": [
    {
      "role": "docs",
      "project_id": "prj_000000000000000000000001",
      "worktree_id": "wt_000000000000000000000002",
      "task_id": "tsk_000000000000000000000003",
      "revision": 4,
      "status": "active",
      "depends_on": ["api"],
      "exported_at": "2026-01-02T03:04:05Z"
    }
  ],
  "missing_roles": ["api"]
}
```

The manager merges the files. This works offline, without a service:

```sh
cd /home/alice/team
ichnora handoff assemble team.json api.json docs.json
```

### 2. Move the checkouts

```sh
ichnora cleanup pause
# Close clients, then move the directories.
mv /home/alice/code/shop /home/alice/code/store
mv /home/alice/code/shop-api /home/alice/code/store-api
git -C /home/alice/code/store worktree repair /home/alice/code/store-api
ichnora projects
ichnora relocate preview prj_… --map wt_…=/home/alice/code/store \
  --map wt_…=/home/alice/code/store-api
ichnora relocate apply prj_… --map wt_…=/home/alice/code/store \
  --map wt_…=/home/alice/code/store-api --confirm TOKEN
```

Preview before you open a client at the new path. If `docs` was moved without
preparation, start with `ichnora projects` and relocate it the same way.

### 3. Restart everyone

Start a new client in each checkout. An older client keeps the scope of its
original directory. The manager only passes on the file name. Each worker finds
its own entry:

```sh
cd /home/alice/code/store-api
ichnora status
ichnora handoff check /home/alice/team/team.json
ichnora recover --task tsk_…
```

`check` compares only entries of the calling worktree with the current tasks.
It reports `current`, `changed`, `regressed`, `closed` or `unavailable` and the
recovery status. `entries_elsewhere` counts the others. Run in the manager's
directory or an unrelated project it returns `out_of_scope`.

Then review the recovered task, refresh stale inputs, rerun checks that are not
current and write a new checkpoint. Finish with `ichnora cleanup resume` if
quarantine should continue.

## Review work from a sibling checkout

The integrator in `shop` can compare the API checkpoint from `shop-api`
before and after integrating changes. Run these commands in the receiving
checkout. Confirm that status shows the intended scope and feature
`handoff_compare_v1`.

```sh
ichnora status
ichnora handoff compare /home/alice/team/team.json --role api --max-bytes 8192
```

Look at [both results](contract.md#handoffs). The task revision can still
match (`comparison: current`) while an edit in `shop` changes the tested
files (`evidence: stale`). Inspect the identified files, resolve conflicts
and rerun affected checks against the integrated changes. Even a current
checkpoint says nothing about unrecorded edits or later runs. Review any
blockers and omissions. Continue with the receiving checkout's own task.

Comparison leaves the source task, checkpoint and ownership untouched.
Only `shop-api` can recover its task. The independent `docs` project cannot
compare the API checkpoint.

## Rules for handoff files

- A file is a hint. It grants no access, changes no task and starts nothing. The
  service decides access from the caller's directory each time.
- Titles, next actions, claims, evidence, paths, commands and output are never
  exported. A role is a short name of lowercase letters, digits and hyphens.
  Choose one that reveals nothing.
- Files must be regular, owned by the caller, closed to others and at most
  16 KiB. Symbolic and hard links, edited forms and other versions are rejected.
- A merge holds up to eight entries. A repeated role or task is a conflict. It
  never picks the newer entry. Outputs are never overwritten.
- `missing_roles` lists dependencies without an export, such as a worker that
  crashed first. Recover that task from its own checkout.
- Keep the files outside of repositories. Delete them when the restart is done.

A copy cannot be withdrawn. It stays readable after a task changes, a share is
revoked or a project is withdrawn. Use `check` at the source or `compare` in a sibling
checkout to see the current state. IDs in a copy reveal that a task exists, not its content.

## Failure matrix

| Situation                                   | What Ichnora reports                                        | What to do                                                                    |
| ------------------------------------------- | ----------------------------------------------------------- | ----------------------------------------------------------------------------- |
| Checkout missing, scan active               | `quarantined`, first-missing time                           | Relocate it, also after restoring the original path, or erase it explicitly   |
| Workspace unavailable or access denied      | `condition`, no quarantine                                  | Make it available again                                                       |
| Linked worktree still present               | Missing root only                                           | Relocate the missing root                                                     |
| Another directory at the old path           | `replaced`, `out_of_scope`                                  | Move it aside or confirm a reviewed copy                                      |
| A client opened the new path first          | `out_of_scope`, or conflict `destination_registered`        | [Resolve the collision](operations.md#resolve-conflicts). Both histories stay |
| Stale or altered relocation request         | `conflict`, nothing moved                                   | Preview again                                                                 |
| Service stopped during a relocation         | Either all old or all new mappings                          | Check `ichnora projects`                                                      |
| Session ended without a checkpoint          | Last accepted checkpoint                                    | Compare it with the checkout                                                  |
| Several unfinished tasks                    | `ambiguous` with candidates                                 | Choose a task ID                                                              |
| Wrapper killed or service lost during a run | `run_outcome_unknown`                                       | Check the effect of the command before repeating it                           |
| Same run event delivered twice              | `conflict`, command not started                             | Inspect the first run                                                         |
| File edited, truncated or removed           | `working_set_stale` or `working_set_missing`, `check_stale` | Read the file and rerun the check                                             |
| Two writers                                 | `conflict` with the current revision                        | Recover, merge and write again                                                |
| Outdated handoff                            | `changed`, `closed` or `regressed`                          | Use the recovered state                                                       |
| Task ID of another worktree in a handoff    | `unavailable`                                               | Discard the file                                                              |
| Share revoked after export                  | `decision_unavailable`                                      | Continue without the claim or ask its owner                                   |

## Behavior before and after

| Topic                            | Through 0.21                       | Now                                                                                                  |
| -------------------------------- | ---------------------------------- | ---------------------------------------------------------------------------------------------------- |
| `prune_missing_projects=true`    | Deletes memory of missing projects | Quarantines them, retention stays explicit                                                           |
| Runtime control                  | Edit configuration and restart     | Durable pause for the running service                                                                |
| Moved checkout                   | New project ID on first use        | Same directory: refused until relocated with its IDs. Copy or unobserved root: can get a new project |
| Replacement at a registered path | Inherits memory                    | Refused, see [limits](#limits) for filesystems without creation times                                |
| Withdrawal                       | Keeps history and disables access  | Unchanged, and independent of quarantine and moves                                                   |
| `resume`, `context`, plain `run` | —                                  | Unchanged                                                                                            |

Withdrawal is an owner's decision to stop using a project. Quarantine is a
temporary observation. Relocation changes neither decision. To move a
withdrawn project, relocate it. It stays withdrawn until you enroll it again.

## Backup, rollback and erasure

Before an upgrade, keep the old binary and make a backup with its manifest.
Rehearse the restore in a separate state directory with private sockets, as
described in [backup and restore](operations.md#backup-and-restore).

The upgrade adds tables and changes no existing record. Older binaries refuse
the new schema. A rollback therefore needs the old binary with its matching
backup and loses everything written since. Set `prune_missing_projects=false`
first, because releases through 0.21 delete missing projects.

A restore also brings back the pause and the mappings of the backup. Afterwards,
check `ichnora cleanup status` and `ichnora projects`, and preview pending moves
again.

Never restore or roll back the shared database to repair one project. Relocate
it, or preview and apply `project` retention if its memory should go. Erasure
includes run markers. It does not reach backups or handoff files.

## Limits

- A move is confirmed by the inode and creation time of the checkout and its
  Git directory. Copies, clones and other filesystems need explicit
  acceptance if the original directory was observed with both values. Otherwise
  the preview says `unobserved` and only your confirmation connects them.
  A filesystem without creation times cannot exclude a reused inode.
- Roots that disappeared before the first start of 0.22 were never observed.
  Only your confirmation connects them to the new path.
- Swapping two paths needs a temporary directory and three requests.
- Recovery cannot describe work that nobody checkpointed or prove the effect of
  a lost command. Checks count as current only while their declared inputs match.
- Run markers and event keys are bounded per task. See
  [recorded runs](contract.md#recorded-runs).
- Clients of the same system user share the service's trust boundary. Handoffs
  do not isolate them from each other.
- The read-only macOS prototype supports `recover` without run information. It
  does not support pause, relocation or recorded runs.
