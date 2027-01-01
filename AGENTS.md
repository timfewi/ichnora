# Working on Ichnora

Ichnora is one Go executable with a CLI, an MCP bridge and a local service
that keeps project memory in SQLite.

## Before you edit

- Find the package that owns the behavior in the
  [source map](docs/architecture.md#where-to-make-changes) and change it there.
- Read the [contract](docs/contract.md) before changing an operation, field,
  limit or error, and [operations](docs/operations.md) before changing
  configuration, sockets, backups or the NixOS module.
- Read [contributing](.github/CONTRIBUTING.md) before changing dependencies,
  hashes, licenses, hooks or CI.
- Preserve unrelated work in the checkout.

## Commands

Run these from the checkout root with `CGO_ENABLED=1`. Always pass the tag.

| Task                     | Command                                                  |
| ------------------------ | -------------------------------------------------------- |
| Diagnose the toolchain   | `sh .githooks/checks/doctor.sh`                          |
| Format Go                | `gofmt -w cmd internal`                                  |
| Run matching tests       | `go test -tags libsqlite3 -run TestReleaseVersion ./...` |
| Vet                      | `go vet -tags libsqlite3 ./...`                          |
| Run all tests            | `go test -tags libsqlite3 -count=1 ./...`                |
| Check Nix and formatting | `nix develop . -c just check-nix`                        |

With Just, `just fmt` formats Go and `just check` runs the format check, vet
and all tests. Nix is only needed for the last row.

## Boundaries

- **Database:** Only the service opens it. The CLI and MCP bridge use Unix
  sockets without a fallback.
- **Dependencies:** Use CGo, `github.com/mattn/go-sqlite3` and system SQLite
  with FTS5. Add no second driver, ORM, web framework, model client or Node.js.
- **Agent independence:** Behavior follows the operation, role and checkout,
  never the client's name. Add no agent SDK, detection or configuration, and
  keep translations for one agent outside this repository. The `prompt-hook`
  format of `recall` is the one exception.
- **Scope and provenance:** Preserve both on every read and write. Checkouts
  are eligible only below configured workspace roots. Prompt recall requires a
  registered hook. Claims and tasks require explicit writes. Never collect or
  read native transcripts.
- **Roles:** They cannot isolate processes that share a UID. Never describe
  them as a security boundary.
- **Private data:** Use synthetic fixtures. Keep real sessions, credentials,
  deployment identities, measurements, runtime data and local reports out of
  Git and the Nix store. Follow the
  [sharing policy](docs/operations.md#curated-cross-project-sharing-pilot)
  before any sharing work.
- **Setup:** Building, testing and committing must work with the tools in the
  [README](README.md#development). Keep personal tools out and
  list their files in `.git/info/exclude`.

## Finish a change

1. Cover changed behavior with a test and update the affected documentation.
   Write in English.
2. Format, vet and run all tests. Report what ran, what failed and what you
   skipped. Checks with live tools do not prove that every harness works.
3. Get authorization before any Git change, publication, installation,
   activation or private data access, and before `just verify`.
4. Work on a feature branch and open a pull request to `main`. Merge only
   through the pull request. Never push to `main` directly.
5. Raise the version in every non-merge commit. The pre-commit hook raises the
   patch level in `flake.nix` and `internal/contract/contract.go`. Set
   `ICHNORA_BUMP=minor` for new behavior. Amend a commit that missed it.

## Project memory

These rules apply if you have `memory_*` tools.

- Skip recall for self-contained work.
- Check `memory_status({})` before lookup and after reconnects or checkout
  changes. On a scope mismatch, use local sources.
- With `working_set_v1`, checkpoint inputs early and recover lost ones once.
  Refresh stale evidence and split the step on `insufficient_budget`.
