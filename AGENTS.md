# Working on Ichnora

Read `.tabula/ENTRY.md` before editing if present. Follow the relevant
[architecture](docs/architecture.md), [contract](docs/contract.md) or
[operations](docs/operations.md) sections. Keep local reports out of the repo.

## Boundaries

- One Go executable uses CGo and `github.com/mattn/go-sqlite3` with system SQLite/FTS5.
  No second driver, ORM, web framework, model client or Node.js dependency.
- Only the service opens the database. CLI and MCP clients use Unix sockets
  without fallbacks. Roles cannot isolate processes sharing a UID.
- Stay independent of agents. Behavior follows the operation, role and
  checkout, never the name of a client. Add no agent SDK, agent detection or
  agent-specific configuration, and keep translations for one agent outside
  this repository. The `prompt-hook` format of `recall` is the one exception.
- Preserve checkout scope and evidence provenance. Workspace roots opt in
  eligible checkouts. Prompt recall requires a registered hook. Claims and
  tasks require explicit writes. Never collect or read native transcripts.
- Use synthetic fixtures only. Keep real sessions, credentials, deployment
  identities, measurements and runtime data out of Git and the Nix store.
  Follow the [sharing policy](docs/operations.md#curated-cross-project-sharing-pilot) before any sharing work.
- Skip recall for self-contained work. Check `memory_status({})` before lookup and
  after reconnects or checkout changes. On scope mismatch use local sources.
  With `working_set_v1`, checkpoint inputs early, recover lost inputs once,
  refresh stale evidence and split work on `insufficient_budget`.

## Changes

- Preserve unrelated work. Obtain authorization for Git changes, publication,
  installation, activation and private data access. Write in English.
- Work on a feature branch and open a pull request targeting `main`.
  Merge through the pull request. Never push directly to `main`.
- Follow [contribution rules](.github/CONTRIBUTING.md) for licenses, dependency
  hashes and checks. Raise both versions in each non-merge commit, minor for
  new behavior and patch otherwise. Amend a missed bump.
- Run `just fmt` and `just check` when authorized. Nix adds `just fmt-all`
  and `just check-nix`. Run `just verify` only with authorization. Live tool
  checks alone cannot establish full harness coverage.
- With Tabula installed and a local guide present, run `tabula check .` after card or source edits.
  Review affected sections before `tabula update .`, then check again.
  Review all cards before a first baseline. Keep `.tabula/` local.
