# Checkout continuity

A path is only a mapping. [Checkout identity](../internal/policy/identity.go)
records the inode and creation time of the checkout and its Git directory.
[Scope](../internal/core/enrollment.go) denies a replacement, and first use
never registers a moved checkout again. Evidence checks treat a replaced root
as unmapped.

[Maintenance](../internal/core/missing.go) only quarantines missing roots. The
writer transaction rechecks the host setting, the owner's pause and every root.
Startup marks roots that were already missing before their first observation.
[Relocation](../internal/core/relocate.go) runs one plan for preview and apply.
Its token binds the plan, the directory identities, the policy generation and
an expiry. Apply repeats the plan in the writer and changes all mappings or
none.

[Schema 10](../internal/store/migrations/0010_root_continuity.sql) adds the
pause, root identities and quarantine without changing existing records.
[Record checks](../internal/store/records.go) validate them in backups.

`cmd/ichnora/relocate_test.go` covers moves, rollback, copies and collisions.
`cmd/ichnora/missing_test.go` covers policy and inconclusive roots.
`internal/core/missing_test.go` uses fake time, queued writers and more than
256 projects.

## Recover interrupted work

[Recovery](../internal/core/recover.go) selects only a single unfinished task
of the worktree. It reads the accepted checkpoint, working-set evidence and
resume lines in one snapshot and derives the status before the budget trims
lines. Resume shares the same snapshot code.

Opted-in runs add a [marker](../internal/store/migrations/0011_run_markers.sql)
in the transaction that stores the job. Its event key prevents a second start.
The first observed end closes it. Neither step writes a checkpoint.
`cmd/ichnora/recover_test.go` uses real clients, lost wrappers and restores.

## Reconnect workers

The [handoff format](../internal/contract/handoff.go) holds IDs, a revision, a
coarse status and role dependencies. The [CLI](../cmd/ichnora/handoff.go)
assembles private files offline. Export and check use ordinary scoped recovery,
so a file never grants access. `cmd/ichnora/handoff_test.go` restarts two
workers after moves and rejects unsafe files.
