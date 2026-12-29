# Execution design

| Capability   | Existing Ichnora                              | Juggler                              | Integration decision                                              |
| ------------ | --------------------------------------------- | ------------------------------------ | ----------------------------------------------------------------- |
| Identity     | Enrolled Git project and worktree from peer   | Root, session and focus              | Reuse verified worktree, optional explicit task                   |
| Progress     | Revisioned checkpoint, decisions, constraints | Notes and pins                       | Keep one checkpoint writer, treat constraints as pins             |
| Verification | Recompute declared file SHA or revision       | Remember first difference            | Keep old digests, latch differences for new runs                  |
| Concurrency  | One queued writer                             | Immediate transaction and job lock   | Observe outside SQL, serialize per worktree, lease each execution |
| Retrieval    | Bounded envelopes, task journal               | Soft snapshot budget, delta and wait | Hard byte cap, independent coalesced worktree changes             |
| Authority    | Reader and capture over local sockets         | Optional file access in MCP          | Only CLI launches commands, only capture declares watches         |
| Tooling      | checkflow runs declared checks                | Generic job wrapper                  | Consume structured reports, leave plans and scaffolding upstream  |

A task revision describes a human or agent edit. Recording an exit against it
would create spurious conflicts and could replace an entire verification list.
Executions therefore point to tasks. They expire independently. Their sequence
is separate from project-wide claim edits because even the existence of a
running command belongs to one worktree. Tabula still owns source freshness.

## Observations

Existing checkpoint and claim file hashes remain SHA-256 of bytes. Watch
fingerprints have a separate domain. SHA-256 starts with the ASCII line
`ichnora/1 KIND` and LF. Each node contributes decimal basename byte count,
raw basename and decimal Linux mode (including type), each followed by a
colon. For files append decimal size, a colon and exactly those bytes. For
directories append decimal child count, a colon and child records in raw
basename byte order. The fingerprint is KIND followed by `/v1:` and lowercase
hex. The root basename participates. Timestamps alone do not invalidate
content. Progress uses an independent metadata fingerprint including inode,
size and modification time. It never reads log bytes.

Declared paths are clean, relative to the worktree root and at most 1,024
bytes in the stored JSON string, excluding the surrounding quotes.
Linux openat2 pins the root, rejects links and mount crossings, and checks
types before opening data. The service needs procfs to reopen pinned inodes.
A tree includes hidden and ignored files. Any excluded file, nested checkout,
unsupported entry, failed read or concurrent metadata change makes the
observation unusable. Limits per observation are 4,096 descendants, 32 levels
and 16 MiB of file contents. Select narrow trees. Registration can report a
missing or oversized input. A run requiring an unhealthy explicit input
fails before starting the child.

A scan is sequential. Changes and reversions between observations can escape
detection. Start, heartbeat, finish and targeted reads sample only relevant
inputs. A handoff samples running instances and the latest finished instance
of each name for the selected task. A complete `jobs` snapshot or delta
also samples all named watches, including progress. Filtering that snapshot
by task limits execution history. Watches still belong to the worktree.

Each operation reads a given path and kind once and applies the observation
to all aliases and dependent runs in the worktree. A committed mismatch,
missing file, unavailable input or removal of a watch permanently invalidates
the run. The first difference in declaration order wins. Rerun to obtain
fresh evidence. Old checkpoint checks continue to compare current contents
to recorded digests.

## Waiting

The service serializes observations within each worktree. It rechecks scope
and project history before accepting a snapshot or committing maintenance.
A waiter subscribes to the next change before releasing the worktree lock.
A committed start, finish or invalidation wakes subscribers. Renewing a
lease alone leaves them asleep. At most 28 job queries may compete for
the 32 request slots. This leaves at least four slots for other operations.
If a burst of completions fills every slot, a job query within the limit
waits up to 200 ms for admission before returning `busy`. Cursors
bind project, worktree, optional task, policy, restore and erasure epochs.
They exclude shared claim revisions because execution data stays local to
the worktree.

External edits and lost wrappers still need observations. During an idle
wait the interval starts at 250 ms, doubles up to two seconds and is capped
by the remaining timeout. A waiter can share checks committed since its
previous poll. The first, final and completed polls only share checks
started during that poll. Direct reads and handoffs recheck their own
inputs. The service keeps observation times only while requests overlap.
It holds no transaction or worktree lock during the wait.

## Persistence and recovery

Migration 8 adds one bounded execution state row per worktree. The row
contains independent runs, immutable start observations and named watches.
This allows one atomic update across every dependent run and caps the amount
decoded per read. It costs a row rewrite on renewal or any observed change.
The limit is 32 runs, 16 named watches and 16 inputs per run, with a 2 MiB
row ceiling. At capacity, starting another run drops the oldest started
finished run. All slots running returns busy. Project retention removes
execution state and invalidates earlier cursors. The normal migration and
backup procedures apply. Older binaries reject the new schema.

A random execution ID and private renewal token distinguish concurrent
wrappers, including same-name jobs. The service stores only the token hash.
On Linux with `SO_PEERPIDFD`, the service obtains a kernel handle to the
connecting wrapper. Its next observation can detect wrapper exit without
waiting for a lease to expire. No numeric PID, process command or process
handle is written to storage. The service keeps up to 256 handles. A
handle can detect loss but grants no authority to finish a run.

A 10-second heartbeat renews a 45-second lease. This also covers unsupported
kernels, descriptor limits and service restarts. On the first observation
after expiry, clock rollback beyond tolerance or restore, an unfinished run
becomes interrupted. A service restart within the lease allows completion
and the next heartbeat can reattach the handle.
The recorded finish time for lost wrappers is detection time. Actual duration
and exit are unknown. Loss of contact can outlast the lease even for a
healthy child. A killed wrapper can leave the child alive. Repeating an
identical finish is safe while retained. Conflicting or late finishes fail.
After a lost start response the CLI cannot launch the child. Wrapper exit
or lease expiry ends the reservation. A completion error prints a warning
and preserves the child status.

With `--record`, a [marker](contract.md#recorded-runs) for the task commits in
the same transaction as the start and outlives eviction from this row. The end
of the run updates only that marker.

Only trusted local capture clients should submit execution metadata. It is
self-reported. A passing exit can describe any command, even a no-op. Use
safe names and paths. Names, paths, fingerprints, times, per-check summaries
and outcomes go into local state and backups. Arguments, environment and
terminal output are excluded. Reader calls may trigger service maintenance
of existing observations and leases. They cannot declare paths or run commands.

## Checkflow

At the checkout root, `run NAME -- checkflow fast` and `full` also
inspect the matching profile of a v2 or v3 manifest (up to 1 MiB).
The old command name `project-check` remains recognized. The service checks
`.husky/checks/config.json`, `.checkflow/config.json` and `.project-checks.json`
in that order. Adding a higher priority file invalidates earlier results.
Files
and trailing-slash directories in `input_paths` augment explicit inputs for
that run only. The manifest itself participates. The service shares up to
16 distinct automatic observations per refresh. Invalid, inaccessible,
missing, excessive or absent declarations leave coverage unknown. A reason
code distinguishes manifest errors from input errors. For example,
`manifest_incomplete` indicates missing declarations and `input_denied`
indicates a rejected input. Rejected paths stay out of the execution record.
The runner still owns validation, prerequisites, baselines, diagnostics and
execution. Even complete declarations are only advisory. They can miss
indirect dependencies, environment changes or checks added by the runner.
Repeated JSON fields in a manifest leave its coverage unknown. The same
ambiguity in a structured report makes the report unavailable.

Use `checkflow fast --json` for individual results. The CLI forwards
stdout and decodes up to 1 MiB of version 1 JSON in memory, retaining only
the verdict and up to 64 check names, statuses, durations and return codes.
Flags can precede or follow the profile. Summary mode works on runners
that offer it. An unusable report, a pass without a successful check,
a passing check with a nonzero return code or disagreement with the
process status makes applicability unknown unless already stale. Plain
runs preserve human output and record the process outcome. Plans do not
supply structured verification results.

## Offline comparison

Use a scratch directory outside both repositories. Run in the pinned shell
with Go modules cached and an existing release build of Juggler. The fixture
creates its own checkout, sockets and state. No model or deployment is needed.

```sh
d=$(mktemp -d)
mkdir "$d/base"
git archive bdb733d | tar -x -C "$d/base"
(cd "$d/base" && go build -tags libsqlite3 -o "$d/old" ./cmd/ichnora)
go build -tags libsqlite3 -o "$d/new" ./cmd/ichnora
python3 tests/execution_benchmark.py "$d/old" ../juggler/target/release/juggler "$d/new" --wait
go test -tags libsqlite3 ./internal/policy -run '^$' -bench TreeObservation -benchmem
```

The fixture compares a 32-file checkpoint, Juggler snapshot and integrated
task resume. All include a constraint, objective, next action and result.
Nine-sample medians include client startup. Tracking subtracts bare command
time. The baseline includes manual digest generation and checkpoint submission.
Observation cost is estimated by subtracting an empty handoff from an observed
one, including the added record processing. Growth counts closed database
file sizes, excluding WAL and free-page reuse effects. Tokens use four bytes
per token rounded up. Calls count handoff reads after setup with known scope.
The freshness oracle requires a rerun after any change. It checks clean,
edited, observed revert, new tree member and unseen revert. Recovery measures
time from wrapper loss until an observer sees interruption.

With `--wait`, a second fixture distributes the same byte count over 1,024
files. A worker blocks on stdin while one, four and then one client wait
three seconds each. CPU measurements combine terminated clients with the
temporary service's user and kernel CPU ticks, expressed as a percentage of
one core. The resident wrapper's CPU is excluded. The fixture also times
an unrelated task resume and the response after releasing stdin 1.1 seconds
into a new wait. That single timing depends on the polling phase. The
baseline has no execution waits. Pass `--previous PATH` to also compare
another execution-enabled Ichnora build. The separate Go benchmark measures
traversal time and allocations over 2 MiB in one, 32 and 1,024 files.
