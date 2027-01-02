# Changelog

Selected changes by package version. See [GitHub Releases](https://github.com/timfewi/ichnora/releases)
for published downloads.

## 0.37.2

- Follow a decision from task resume to a changed file in the
  [shell demo](../README.md#try-it-on-linux). The example checks both
  states and prints the current port.

## 0.37.1

- Find command handlers in `internal/cli`, service startup and restore in
  `internal/service`, and cross-package tests in `tests/integration`. The
  [source map](architecture.md#where-to-make-changes) links commands to tests.

## 0.37.0

- Compare two improvement attempts in order with `sim compare` or
  `memory_sim`. Each side reports whether its result file still matches.
- Inspect search terms offline with `ichnora tokenize`. Add `--objective`
  to see which terms a longer goal selects.

## 0.36.0

- Context favors precise identifiers over incidental words and filters
  isolated numeric and path matches. Broad searches reuse batch storage
  and sort pointers to ranked results.
- Use `context --brief` or `memory_context` with `brief: true` to preview
  long working claims by title and read selected claims by ID.
- Use [sim observe --learn-from](operations.md#record-an-improvement-attempt)
  to capture a trial outcome for reuse until its inputs or evidence change.
  MCP accepts the same input paths in `learn_from`.

## 0.35.3

- Git hooks need only Bash, Python 3 and the Go build tools. They run `gofmt`,
  `go vet` and the tests without Checkflow or Nix. `just check-nix` runs each
  check directly and no longer accepts `--json`.
- The flake has no `checkflow` input. Remove any override for it.

## 0.35.0

- [Compare a handoff](agent-workflow.md#hand-off-a-task)
  with `ichnora handoff compare FILE --role ROLE`. A second worktree of
  the same project can now check the source task revision and see whether
  the checkpoint evidence still applies after integration.

## 0.34.1

- `ichnora mcp --role reader` lists only what a reader can use. It omits
  `memory_capture` and `memory_update` and shows just the read actions of
  `memory_task` and `memory_sim`. A direct write still returns `forbidden`.
  See [client setup](operations.md#register-clients).

## 0.33.8

- Stored sessions from retired agent adapters stay readable, but no longer get
  special treatment. Each cited event or turn counts as its own source, even if
  two of them hold versions of one message. A turn without any original, valid
  event cannot support a claim.
- File and AST references without a digest measured at capture never count as
  observations. They no longer block a claim, and the reason code
  `legacy_digest_unverified` is gone. This concerns claims from before 0.16.0.
- The NixOS module no longer explains the removed `sessionSources` option.

## 0.33.0

- The notice on memory results states what was checked and that a current source
  takes precedence. A `stale` count in context results reports matching claims
  that need review. `tests/benefit_study.py` compares answers with and without
  memory on [synthetic tasks](../.github/CONTRIBUTING.md#benefit-study).
- Owners can share a claim with a [space](operations.md#spaces), a named group
  of projects. None exists by default. The database moves to
  [schema 12](operations.md#backup-and-restore) and older versions cannot open it.
- Claims and checkpoints record which client wrote them. `evidence` and
  `read` show the [author](contract.md#claim-fields) as a self-reported label.
- Searches, context previews and prompt recall leave out claims that share
  only common words with the query. They match regular word endings and rank
  claims by their title, text and rationale. See the
  [search contract](contract.md#retrieval).
- A claim ID that the caller may not see no longer affects which results a
  search returns, even if the query contains part of that ID.
- Repository checks now use Checkflow with `.githooks/checks/config.json`. The
  pre-commit hook runs `checkflow fast`, so commit inside `nix develop .`.
- `ichnora run` reads Checkflow inputs from `.githooks/checks/config.json`.
- Check the local Go and SQLite setup with `just doctor`. Run the temporary
  decision demo with `just demo` or `bash docs/examples/decision-demo.sh --build`.
- Use `just check` for Go formatting checks, vet and tests. The optional
  Nix checks now use `just check-nix`. Linux CI also tests system SQLite.
- Personal direnv and devenv configuration stays local. Maintenance scripts
  moved to [scripts](../scripts/). See [Contributing](../.github/CONTRIBUTING.md)
  for the release workflow and version hooks.

## 0.25.0

The NixOS module keeps the activation epoch across reboots when the
declared facts are unchanged. Sessions receive only the agent socket path.
See the [upgrade instructions](operations.md#upgrade-the-module-to-0250).

## 0.24.1

The memory skill explains how to handle moved and recreated checkouts.

## 0.24.0

Restarted workers can reconnect with [private handoffs](agent-workflow.md#hand-off-a-task).

## 0.23.0

Agents can [recover interrupted tasks](operations.md#recover-interrupted-work)
and opt in to recording runs.

## 0.22.0

Missing checkouts retain their project memory. Moving a checkout requires
an [owner-approved relocation](operations.md#move-a-checkout) to restore access.

## 0.21.0

Context previews can select search terms from a task objective.
