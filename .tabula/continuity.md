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

[Command tests](../cmd/ichnora/relocate_test.go) cover moves, rollback, copies
and collisions. [Quarantine tests](../cmd/ichnora/missing_test.go) cover policy
and inconclusive roots. [Core tests](../internal/core/missing_test.go) use fake
time, queued writers and more than 256 projects.
