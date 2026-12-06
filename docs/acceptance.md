# Acceptance inventory

This is a map of test scenarios, not a record that the current checkout passed
its checks. Run the [development gates](../README.md#development) for current
results. Tests use synthetic repositories, sessions and credentials; they do
not import a user's native session history.

Coverage levels:

- **Fixture**: service, CLI, hook or MCP behavior exercised by Go tests with
  synthetic input. The MCP parity test uses an in-memory transport.
- **Optional tool**: an explicitly enabled test against installed external tools
  on synthetic data. These tests are skipped unless configured.
- **Evaluation**: NixOS module evaluation, not activation of a host.
- **Build**: Nix package/check derivation, not a deployment assertion.
- **VM**: a NixOS virtual machine starts the real packaged systemd service.
- **Open**: no end-to-end coverage claimed.

`TestReadOnlyPrototype` exercises the bound read-only mode on Linux or on native
macOS. It uses a real service with a temporary SQLite/FTS5 database, an actual
stdio MCP subprocess, and a competing service subprocess. The fixture checks
scope, mismatch and write refusal, exclusion of another project's claim and
symlink targets, changed-file evidence, and restart persistence. The
[macOS prototype commands](operations.md#macos-read-only-prototype) and
[`macos-read-only-prototype` CI job](../.github/workflows/checks.yml) keep build
and runtime evidence separate; a Linux pass is not Darwin verification.

Dependency versions are recorded in `go.mod` and `flake.lock`. Native fixtures
in `cmd/ichnora/testdata/` model the inspected Claude Code 2.1.302, Codex 0.163.0
and OpenCode 2.0.32 interfaces; see [Adapters](adapters.md) for evidence provenance
and limits. Test names below are in `cmd/ichnora/` unless otherwise noted.

| Scenario                                                                                                                                                  | Check                                                                                                                                                                                               | Level                    |
| --------------------------------------------------------------------------------------------------------------------------------------------------------- | --------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- | ------------------------ |
| Second harness resumes an unfinished task with decisions, evidence, remaining work and applicable checks                                                  | `TestHarnessAdaptersAndCrossHarnessResume`                                                                                                                                                          | Fixture                  |
| Supersession, completed tasks and changed source stay correct across session boundaries, compaction, replay, delayed children and conflicting checkpoints | `TestStaleContextAcrossBoundaries`                                                                                                                                                                  | Fixture                  |
| Invalidation propagates through summaries and cursors; a source event also invalidates its containing turn and dependent claims                           | `TestInvalidationPropagatesAndRepetitionIsNotEvidence`, `TestInvalidatingOpenCodeEventInvalidatesContainingTurn`                                                                                    | Fixture                  |
| Conflicts and unknown applicability survive small budgets; below-minimum budgets are rejected                                                             | `TestSmallBudgetKeepsConflictsAndUnknowns`                                                                                                                                                          | Fixture                  |
| Unenrolled projects, excluded paths, nested repositories, unmapped worktrees, escaping symlinks and foreign transcripts are not ingested                  | `TestEnrollmentAndSourceBoundaries`, `TestOpenSourceKeepsValidatedFileDescriptor`, `TestPrepareStateRejectsSymlinkIntoWorkspace`                                                                    | Fixture                  |
| Withdrawal/revocation affects held IDs and cursors; ingestion rechecks collection at its write boundary; agents cannot administer                         | `TestRevocationRolesAndMCPParity`, `internal/core` `TestIngestionRechecksCollectionBeforeReadAndWrite`                                                                                              | Fixture                  |
| Mixed-project and child sessions cannot widen access; gaps are reported                                                                                   | `TestMixedProjectAndChildSessionsCannotWidenAccess`                                                                                                                                                 | Fixture                  |
| Unrelated projects do not affect results, counts or cursors                                                                                               | `TestUnrelatedProjectDoesNotAffectResults`                                                                                                                                                          | Fixture                  |
| Changed source and dirty worktrees invalidate applicability                                                                                               | `TestDirtyWorktreeIsNotCurrent`, `TestStaleContextAcrossBoundaries`                                                                                                                                 | Fixture                  |
| Changed Tabula sections and missing evidence tools report stale/unknown support                                                                           | `TestCompositionContractWithStandInTools`                                                                                                                                                           | Fixture (stand-in tools) |
| Tabula, AST reindexing and agent-evidence composition against installed CLIs                                                                              | `TestLiveComposition`                                                                                                                                                                               | Optional tool            |
| Environment epoch changes affect only declared dependencies; missing descriptors stay unknown; rollback does not restore old working context              | `TestEnvironmentEpochRevalidation`                                                                                                                                                                  | Fixture                  |
| Summaries are not independent corroboration; missing evidence remains a gap                                                                               | `TestSmallBudgetKeepsConflictsAndUnknowns`, `TestInvalidationPropagatesAndRepetitionIsNotEvidence`                                                                                                  | Fixture                  |
| Duplicate delivery, restart and reconciliation preserve acknowledged checkpoints                                                                          | `TestStaleContextAcrossBoundaries`, `TestRestartAndStorageBackpressure`                                                                                                                             | Fixture                  |
| Partial lines, stable final records without newlines, rotation, oversized/malformed records and transcript symlinks                                       | `TestIncrementHandlesPartialRotationAndOversize`, `TestIncrementFinalAcceptsStableUnterminatedRecord`                                                                                               | Fixture                  |
| Concurrent writers, bounded lock waits and storage backpressure                                                                                           | `TestUnavailableServiceAndHostileInputs`, `TestRestartAndStorageBackpressure`, `internal/store` `TestCancellationAndQueueBound`                                                                     | Fixture                  |
| Unicode, large metadata, omissions, strict trailing JSON, large resume trimming and batch/read-family budgets                                             | `TestBudgetsAcrossOperations`, `TestDecodeRejectsTrailingData`, `TestEncodeTrimsLargeResumeResult`, `TestDecodeStdinJSONAcceptsExactLimit`, `internal/config` tests                                 | Fixture                  |
| Retention removes projections and survives replay/re-enrollment; WAL checkpoint failures are reported; restore rejects empty/unknown schemas              | `TestRetentionTombstonesBackupAndRestore`, `TestRetentionReportsPendingWALCheckpoint`, `TestRestoreRejectsEmptyMigrationHistory`, `internal/store` `TestVerifyRejectsEmptyOrUnrecognizedSchema`     | Fixture                  |
| Missing sockets, forged scope, foreign session hints, path escapes, unsupported events and hostile remembered text                                        | `TestUnavailableServiceAndHostileInputs`, `TestEnrollmentAndSourceBoundaries`                                                                                                                       | Fixture                  |
| CLI/MCP parity and role narrowing                                                                                                                         | `TestRevocationRolesAndMCPParity`                                                                                                                                                                   | Fixture                  |
| Capture-only hooks ingest without building recall context; failures inject no context                                                                     | `TestHookNoContextKeepsCapture`, `TestUnavailableServiceAndHostileInputs`                                                                                                                           | Fixture                  |
| Injected memory is not re-imported as independent evidence                                                                                                | `TestHarnessAdaptersAndCrossHarnessResume`                                                                                                                                                          | Fixture                  |
| Excluded secret markers are absent from database, WAL and logs                                                                                            | `assertNoMarkers` in `TestHarnessAdaptersAndCrossHarnessResume`, `internal/ingest` `TestCleanRedactsAndStripsInjectedContext`                                                                       | Fixture                  |
| OpenCode plugin forwards and injects once in an embedded runtime with a stand-in plugin context                                                           | `TestOpenCodePluginInEmbeddedRuntime`                                                                                                                                                               | Optional tool            |
| SQLite pragmas, linked FTS5, cancellation and newer-schema refusal                                                                                        | `internal/store` tests                                                                                                                                                                              | Fixture                  |
| CLI socket variables override unrelated XDG/config defaults                                                                                               | `TestCLISocketEnvironment`                                                                                                                                                                          | Fixture                  |
| NixOS service options and generated socket configuration                                                                                                  | `tests/module-eval.nix`                                                                                                                                                                             | Evaluation               |
| NixOS custom socket directories, owner permissions, role enforcement and memory after service restart                                                     | `tests/module-vm.nix`                                                                                                                                                                               | VM                       |
| Package build, vendor hash and package test phase                                                                                                         | Flake `checks.<system>.package`                                                                                                                                                                     | Build                    |
| Live harness registration, process working directories, Codex hook trust and OpenCode plugin loader                                                       | No full live harness test                                                                                                                                                                           | Open                     |
| Historical imports include stable final records without newlines and do not claim success after a bounded partial scan                                    | `TestHistoricalImportReadsFinalUnterminatedRecord`, `TestHistoricalImportDiscoversSingleUnterminatedRecord`, `TestHistoricalImportDoesNotClaimSuccessAtIncrementLimit`                              | Fixture                  |
| Historical import against real user sessions                                                                                                              | Intentionally excluded from the synthetic test suite                                                                                                                                                | Open                     |
| Bounded follow-up recall on Linux: evidence coverage for paraphrases, separate sources, history, conflicts and missing evidence                           | `TestBoundedRecallFixtures`, `TestRecallScoringRejectsStaleAndMissingSources`; optional solver via `TestPairedBoundedRecall`                                                                        | Fixture / Optional tool  |
| Inactive claim support is consistent before and after capture, across recursive summaries and project sharing                                             | `TestInactiveClaimSupportIsIndependentOfCaptureOrder`, `TestInactiveSharedClaimSupportRespectsProjectScope`                                                                                         | Fixture                  |
| Streamed and legacy message versions do not add independent corroboration; schema upgrades preserve old records                                           | `TestOpenCodeStreamingVersionsDoNotAddIndependentSupport`, `internal/core` `TestLegacyAndVersionedSupportSharePersistedRoots`, `internal/store` `TestSupportRootFormatMigrationPreservesLegacyData` | Fixture                  |
| Searches and resume include older records beyond the former candidate limits; scopes and cursors remain valid                                             | `TestSearchAndResumeTraverseAllCandidateBatches`, `TestSearchSourceTaskFilterAndNormalizedQueries`, `TestSearchCursorExpiresWhenSourceChangesBetweenPages`, `internal/core` search tests            | Fixture                  |
| Empty tool commands and transcript byte/line boundary cases cannot stall ingestion                                                                        | `internal/ingest` `TestAdaptersKeepEmptyToolCommandsWithoutPanic`, `TestIncrementAtReadLimitAndOversizedProgress`                                                                                   | Fixture                  |
| Actual process termination preserves acknowledged memory and transcript cursors; interrupted restore can restart and retry                                | `TestSIGKILLPreservesAcknowledgedMemoryAndTranscriptCursor`, `TestRestoreInterruptedPreparationCanRestartAndRetry`                                                                                  | Fixture                  |
| Corrupt state can be recovered, schema mismatches are rejected before restore, and exact SQLite path names are preserved                                  | `TestRestoreReplacesCorruptDatabaseAndRetainsOriginalBytes`, `TestRestoreRejectsSchemaThatDoesNotMatchMigrationLedger`, `internal/store` path tests                                                 | Fixture                  |
| OpenCode acknowledgements require committed batches, and legacy replay respects changed attribution                                                       | `TestOpenCodeAcknowledgesCommittedVersionsAndCoverage`, `TestOpenCodePausedBatchIsNotAcknowledged`, `TestOpenCodeLegacyReplayKeepsChangedAttribution`                                               | Fixture                  |
| OpenCode byte-bounded backlog, retry, compaction and message updates work in an embedded runtime                                                          | `TestOpenCodeBatchTransportInEmbeddedRuntime`                                                                                                                                                       | Optional tool            |
| MCP input schemas accept the contract's values; an agent following them keeps a claim validated, checkpoints, resumes and records an attempt              | `internal/mcpbridge` `TestAdvertisedValues`, `TestMCPWorkflowFollowsAdvertisedSchemas`                                                                                                              |

`TestSimPredictionSurvivesReplayAndScope` exercises the improvement history CLI
and service with synthetic evidence files, restart, replay, conflicting writes,
pagination, project scope, evidence-path policy and project retention preview.

The CLI fixtures in `memory_review_test.go` check transitive source drift,
diverging worktrees, saved verification inputs, exact JSON values, independent
facts in one file, scoped review, and retention of unrelated claims after a
confirmed claim-tree deletion. They also verify the evidence for turning a
failed SIM trial into a reusable rule.

### Curated claim sharing

[`TestCuratedSharingPilot`](../cmd/ichnora/sharing_pilot_test.go) exercises the
[sharing policy](../AGENTS.md#curated-cross-project-sharing-pilot) against the
real service and an in-memory MCP transport. The synthetic task asks which
input belongs in the v1 cache key. The owner can find both the reviewed claim
and an unshared draft. Among non-owner projects, only the opted-in recipients
find the reviewed claim while their grants are active, supplying both the
input content digest and the v2 exclusion. The draft stays with the owner. Revoking
one grant removes access on the next search on the same connection without
removing the other recipient's access; revoking the second removes its access.

One statement for two recipients takes two grants and two revocations. That
shows the per-project administration required in this fixture, not that it
became burdensome. The lookup demonstrates answer availability for this
fixture, not observed live use or adoption. The synthetic pilot does not
justify a global scope.

### Paired coding tasks

`TestPairedCodingReuse` prepares fresh synthetic handler repositories for a
stable route, a changed route and a task without prior evidence. Each task
receives three conditions in rotated order: no prior memory, the original
plain note, and Ichnora's actual search response. The prompt, Git commit
and 2,048-byte context allowance are identical within each pair. The scorer
runs the dispatcher and checks the probe, ordinary behavior, route selection
and the standby handler. Logs include task success, standby edits, context
bytes and elapsed time. A standby edit on a switched route flags a change to
the former handler; it does not establish the agent's reason.

The default editor verifies the fixtures and scorer. To measure an agent,
supply an absolute executable via `ICHNORA_REUSE_RUNNER` and run
`go test -tags libsqlite3 ./cmd/ichnora -run '^TestPairedCodingReuse$' -count=1 -timeout=50m -v`
in the development shell in a disposable guest. The runner receives one JSON
object on stdin with `task` and `memory`, edits the current project and
exits within five minutes. The runner and both dispatch checks share a fresh home and a minimal
environment. Each command has its own process group and bounded pipe waits.
Use the same model, tool limits and sampling settings across conditions.
Read the per-task scores from the test log; unsuccessful agent solutions are
reported as outcomes. Keep model runs and measurements outside the repository.

### Paired recall questions

[`recall_cases_test.go`](../cmd/ichnora/recall_cases_test.go) labels expected
answers, their applicability and required sources independently of the solver.
`TestBoundedRecallFixtures` checks what the actual MCP search returns for the
fixed first query and scripted probes. It does not invoke a model.

`TestPairedBoundedRecall` uses the same question, recall skill guidance, first
MCP response, context limits and [structured output schema](../cmd/ichnora/testdata/recall-decision.schema.json)
in both arms. One arm answers immediately; the other can request up to two
`memory_search` or `memory_evidence` follow-ups to resolve stated gaps. The
five pilot cases and two additional cases run in both arms. The test checks scope before timing, rotates arm order
and uses a fresh solver directory per arm. Both arms have a 6,144-byte
cumulative memory ceiling and a 2,048-byte limit per MCP response.

To opt into model calls, point `ICHNORA_RECALL_RUNNER` at an absolute executable.
For example, in a disposable Linux environment with a provisioned Codex login,
create a private wrapper outside the repository:

```sh
#!/bin/sh
export CODEX_HOME=/absolute/path/to/runner-auth
exec python3 /absolute/path/to/ichnora/cmd/ichnora/testdata/recall-codex.py gpt-6-luna
```

In the development shell, run:

```sh
ICHNORA_RECALL_RUNNER=/absolute/path/to/wrapper \
  go test -tags libsqlite3 ./cmd/ichnora -run '^TestPairedBoundedRecall$' \
  -count=1 -timeout=50m -v
```

The runner gets the same model settings in each arm, a minimal environment
and a scratch working directory outside the synthetic evidence checkout.
It reads one JSON input per invocation (`task`, `recall_skill`, optional `note`,
`mcp_results`, `followups_remaining`) and returns a JSON object with `model`,
`model_calls`, `input_tokens`, `output_tokens` and `decision`. The decision
contains either an `answer` array with one record per requested key and a
null `followup`, or a null `answer` and a `followup` object. The supplied
adapter gives Codex the same schema file that the Go harness validates. It
disables native lookup tools and includes the accumulated MCP responses in
each request. Use provider usage, not bytes or estimated tokens. No provider
is used by a default test run.

Compare correctness with and without the labelled citations, stale facts
asserted as current, summed provider input and output tokens (including
replayed results), model rounds, MCP calls, memory payload UTF-8 bytes and
elapsed wall time. A malformed response is a `format_failure` and is not
repaired or scored as a pass. A disallowed lookup is a `followup_failure`.
`missing_required_sources` counts labelled sources the solver never saw;
`evidence_failure` flags a correct answer without the required citations. A
valid format without a correct answer still fails the task. Inspect each
probe's `new_required_sources` alongside final citations, safety, and cost.
A probe that adds no source IDs can still provide an excerpt, so a zero count
alone does not show that the probe was wasted.

Scope checks and fixture setup are not timed. These are small paired synthetic
tasks, not estimates of general model quality or provider billing. Set
`ICHNORA_RECALL_BASELINES=1` and increase the test timeout to `70m` to add
no-memory and short-note arms. A note can support an answer in prose but does
not supply claim IDs. Keep logs and measurements outside Git.

### Compact on-demand context

`TestMemoryContextRoutedRecall` runs the five Linux question fixtures through
`memory_context` without a model. The same search router covers a lexical
miss, a referring claim with a named source, and an explicitly historical
question. Conflicting alternatives stay separate and unchecked-only results
produce no memory block. `TestMemoryContextKeepsNamedSourceConflict` covers a
named source whose claim conflicts with a claim of the same or another title:
search finds both, and context returns the referring claim with both
alternatives marked as conflicts. Several unconflicted claims with the named
title are not shown and set `omitted`. These
cases motivate keeping IDs, group labels and
the one optional local lookup instead of returning full search metadata or
requiring a second model round.

`TestMemoryContextParityAndChangedEvidence`,
`TestMemoryContextSmallBudgetKeepsConflictCaveats`,
`TestMemoryContextSharedClaimRevocation` and
`TestMemoryContextTaskPreviewDoesNotBind` cover exact-match ranking,
duplicate text, byte budgets, CLI/MCP parity, source changes, revocation and
explicit task selection without binding. `TestMemoryContextStartupCost` compares
the actual MCP output of status/list/search/resume against status/context on a
known task. It checks the objective, next action and claim IDs, and counts all
tool calls and response bytes, then measures both sequences again with the same
batch read and evidence check. It also reports the cost if only the compact
arm needs those follow-ups. The response sums describe this synthetic workload,
not model tokens, provider cost, latency or agent behavior.

### Full versus short card previews

In a disposable Linux environment with the runner above, run:

```sh
ICHNORA_RECALL_CARDS=1 ICHNORA_RECALL_RUNNER=/absolute/path/to/wrapper \
  go test -tags libsqlite3 ./cmd/ichnora -run '^TestPairedBoundedRecall$' \
  -count=1 -timeout=45m -v
```

This mode compares two readings of the same search results. The `full` arm
gets the original previews; `short` substitutes hand-written short versions
of complete, matching synthetic claim previews. The question, recall guidance,
claim IDs, order, applicability and all other metadata are identical. Neither
the stored claims nor the search service changes. This tests the wording,
not an automatic compressor, a different wire format, or retrieval quality.

Each initial search and scripted follow-up runs once for both arms. After
each lookup both solvers answer from the same accumulated results, including
when one could already answer early. They cannot choose more lookups. Arm
order alternates. The seven cases have 12 such rounds (24 model calls).
The log sums provider input and output tokens including replayed results;
output tokens are reported separately from the input-token comparison.

`candidate=true` is a pilot result, not a deployment decision. It requires
lower total input tokens, no loss of a previously correct or fully cited
answer at any round, and no new stale-as-current, unsupported-as-current
or invalid decisions. At least one full-arm final answer must be fully
supported. An unsuccessful comparison is logged, not a Go test failure.
Before adopting a rule, repeat on independently authored cases. This fixed
schedule cannot estimate how often a model would ask for more evidence.

### One model call with a routed local lookup

Set `ICHNORA_RECALL_ROUTED=1` on the same command to compare `single` with
`routed` instead of `followups`. Repeat with `ICHNORA_RECALL_ROUTED=reverse`
to swap the order within each pair. The router uses only the question,
initial query and visible items. It requests history for explicit past-state
wording, searches novel question terms after a miss, or follows one named
reference in a working claim. A reference search carries the referring claim
ID so the solver can cite both the link and the value. The optional lookup
has a 250 ms deadline; on timeout the solver gets the original evidence.
The model answers exactly once. This arm calls the shipped `memory_search`
with `question`; both initial and optional results fit the same 2,048-byte
MCP response. Without `question`, search behavior is unchanged.

Score the five pilot cases separately from two additional cases: one needs
more than one extra lookup; the other contains only an unverified lead to
an inapplicable value. `TestRoutedRecallFixtures` exercises actual MCP
retrieval without calling the model. For model runs, compare summed tokens
and wall times in each set and inspect paired times per question as well.
`retrieval_us` measures MCP retrieval, not model latency. The pilot targets
are 5/5 correct, at least 4/5 fully cited, no stale-as-current or invalid
answers, at most 1.30× the tokens and 1.20× the summed time of `single`.
Timing is an experimental measurement, not an assertion in the Go test.

### Optional external context selector

[`TestPairedContextSelector`](../cmd/ichnora/context_selector_eval_test.go)
requires `memory_context`. It checks scope and fetches the validated context
once per synthetic question. Each arm uses the same 2,048-byte limit and
renderer. The deterministic arm passes that block to the solver. The selected
arm also passes a nonempty shortlist to a separate selector and gives the solver
only the result. If there are no IDs to select, it skips the extra model call. The selector can rank a subset of the supplied IDs. It cannot change
an item or remove conflict items, caveats, or the referring claim needed by a
selected target. Missing or invalid decisions, failed runner commands, and a
30-second selector deadline all use the original deterministic block. An
unreported provider usage count makes the cost comparison incomplete, not zero.

First try the public MCP path without a provider, in the development shell:

```sh
ICHNORA_CONTEXT_SELECTION=fixture \
  go test -tags libsqlite3 ./cmd/ichnora -run '^TestPairedContextSelector$' -count=1 -v
```

Once a deterministic baseline is measured, an authorized model run uses the
solver wrapper above and a second absolute executable for the selector. The
selector receives `task` and `shortlist` and returns the same provider usage
envelope as the solver, with [a decision of the form `{"ids":[...]}`](../cmd/ichnora/testdata/context-selector.schema.json).
For the Codex adapter, append `selector` after the model argument in the
selector wrapper. Keep auth and both wrappers outside the checkout. Run in a
disposable Linux environment on synthetic data only:

```sh
ICHNORA_CONTEXT_SELECTION=forward \
  ICHNORA_RECALL_RUNNER=/absolute/path/to/solver-wrapper \
  ICHNORA_CONTEXT_SELECTOR_RUNNER=/absolute/path/to/selector-wrapper \
  go test -tags libsqlite3 ./cmd/ichnora -run '^TestPairedContextSelector$' \
  -count=1 -timeout=40m -v
```

Repeat with `ICHNORA_CONTEXT_SELECTION=reverse` to reverse order in every pair.
The eight cases include history, conflicts, missing evidence and a shortlist
with distractors. Both arms use one call to the same solver with no additional
tool calls; report served routed hits separately because MCP does not report
unsuccessful local probes. Logs include solver and selector token counts,
failed decisions, correctness with sources, unsafe answers, UTF-8 bytes and
wall time including each arm's share of retrieval. A selector timeout counts
against the selected arm even though the deterministic result is still used.

A pilot is a candidate for more testing only with no per-case loss of a correct
or fully cited answer, no stale/unsupported facts asserted as current, no
failed decisions, at least one fully cited deterministic answer, and summed
latency at most 1.20× deterministic. It must either use at least 15% fewer
total tokens (including the selector) or improve at least one fully cited
answer with no increase in total tokens. A fixture pass is not model evidence.
Keep deterministic selection as the default. Before any adoption, repeat a
passing comparison on independently authored cases and save results outside
Git.

### Interrupted Linux service in a disposable VM

[`tests/e2e/run.py`](../tests/e2e/run.py) runs an optional scored handoff on the
existing x86-64 Linux NixOS test VM with KVM. Its fixture mode uses no provider.
Build the test driver, then use a **new** results directory outside the checkout:

```sh
driver=$(nix build --no-link --print-out-paths '.#checks.x86_64-linux.module-vm.driver')
python3 tests/e2e/run.py --driver "$driver/bin/nixos-test-driver" --output /tmp/ichnora-handoff-example
```

Add `--live` to opt into at most four host-side model decisions per model
(`claude-haiku-5-5` and `gpt-6-luna`). Use `--model ID` to run just one model
with `--live`, and `--seed NAME` to reproduce a change
order. The first session gets the change order, stages the exporter and returns
its handoff as an Ichnora task checkpoint with findings and decisions, including
rationale and alternatives. Each claim cites the change order or preflight output,
which the driver keeps as project files. The driver captures the claims with file
support and dependencies, records the failed legacy start as a verification and
saves the checkpoint. After a service restart, three fresh sessions receive the
same guest observation and either no memory, the full Ichnora context (task
resume, task search, claim read and evidence checks) or the compact view. The
compact view writes fields that every response repeats, and each repeated string
of at least 40 bytes, only once; the fixture checks that it expands to the full
context. The VM has no evidence adapter, so evidence checks report freshness but
no excerpts. There is no transcript import, model shell, or access to the
rubric. The driver applies bounded decisions in the guest; this tests handoff
and execution decisions, not unrestricted shell proficiency.

The scorer resets the service fixture to the same staged state for each arm,
checks its actual deliveries, enqueues another record and restarts the unit.
Each boolean check earns one point; success requires all checks. A positive
control and a deliberately duplicating replay must produce different outcomes
before any model is called. The JSON reports distinguish model errors from
provider failures and record the per-session usage. Compare full and compact
within one model and seed, not absolute provider token counts across models.
A single seed is a pilot; guessing may pass the no-memory control. Keep results
and driver logs outside Git.

## Optional checks and interpretation

[Operations](operations.md#development-and-optional-integration-checks) describes
the installed-tool switches. A successful optional tool test is not evidence
that an entire live harness integration works: the OpenCode test supplies its
own plugin context, and evidence-tool tests operate on a synthetic repository.

The GitHub Actions workflow runs the fast checks, the pinned Linux package and
module evaluation, then the x86-64 NixOS VM check on a runner with KVM. The VM
check is also available as `nix build .#checks.x86_64-linux.module-vm`. It tests
an isolated synthetic host, not activation of an operator's existing machine.

`TestMeasureSyntheticRetrieval` is an opt-in measurement harness using
`ICHNORA_METER` and `ICHNORA_MEASURE_LOG`; keep its log outside the repository.
It measures response bytes and elapsed time, not model tokens, provider cost or
task quality. No local measurement results or deployment receipts are published
here. Source-policy and redaction tests cover their fixtures, not every possible
secret format or same-UID threat.

`BenchmarkSyntheticSearch` and `BenchmarkSyntheticResume` measure the in-process
CLI path through the Unix-socket service using synthetic claims. Run them with
`go test -tags libsqlite3 -run '^$' -bench 'BenchmarkSynthetic(Search|Resume)$' -benchmem -count=5 ./cmd/ichnora`.
They report latency and allocations, not model quality, provider cost or live
workload performance.
