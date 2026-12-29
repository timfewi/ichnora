# Contributing to Ichnora

Use [GitHub Issues](https://github.com/timfewi/ichnora/issues) for bugs and feature
requests. For bugs, include the Ichnora version, the affected client or adapter,
and steps to reproduce the behavior with synthetic data. Use the
[security reporting process](SECURITY.md) for potential vulnerabilities.

Start with the [README](../README.md), the [operations guide](../docs/operations.md),
and the [project policy](../AGENTS.md) for development conventions. Follow the
[development setup](../README.md#development) for Go, CGo and system SQLite
with FTS5. If you use `just`, run these commands from the checkout root.

```sh
just doctor
just fmt
just check
```

Use `just lint` to skip tests or `just test -run TestReleaseVersion` to
select tests. For live progress and package summaries, use
`just test-report` with Python 3.

Without Just, run `sh .githooks/checks/doctor.sh` and the [Go commands](../README.md#development).
The doctor checks the linked SQLite library, including FTS5 and restoration
of synthetic backups for each known schema version. For a guided example,
use `just demo` or `bash docs/examples/decision-demo.sh --build`.

See the [architecture](../docs/architecture.md) for the request path and
the [Sidekick experiments](../docs/sidekick.md) for optional offline trials.

## Optional Nix checks

Enter the pinned shell with `nix develop .`.
Run `just fmt-all` to format all supported files or `just fmt-check-all`
to check them without writing. Run `just check-nix` for the fast CI checks
including repository formatting, Go vet and tests, statix, deadnix and
offline flake evaluation. Pass `--json` to `just check-nix` for structured
checkflow output. Use `just verify` for the full Nix build and test gate.

## Git hooks and automatic version bumps

Enable the hooks once per clone with `git config core.hooksPath .githooks`.
Commit inside `nix develop .` so the pre-commit hook can run `checkflow fast`
on the working tree using [`.githooks/checks/config.json`](../.githooks/checks/config.json).
If a check fails, the commit stops before the version changes.

The Python 3 pre-commit hook raises both the package and CLI patch version
for a normal staged commit. For new behavior, run
`ICHNORA_BUMP=minor git commit`. A minor bump resets the patch to zero.
Merge commits keep their version. Stage files with `git add` before committing
and leave path arguments off `git commit`.

The hook preserves an already staged increase and stops if the versions
disagree or an automatic edit would include unstaged changes. To choose
the version explicitly or work without hooks, use `just bump minor` or
`just bump` and stage both `flake.nix` and `internal/contract/contract.go`.
The post-commit hook and pull request CI check each non-merge commit.

## Dependencies and licensing

After changing `go.mod` or `go.sum`, run `go mod vendor` and
`nix hash path vendor` in a scratch copy. Update `vendorHash` in
[`nix/package.nix`](../nix/package.nix). Keep the vendor tree out of Git.
Original contributions use Apache-2.0. Preserve upstream licenses and
update [notices](../THIRD_PARTY_NOTICES.txt) and [license texts](../LICENSES/)
when dependency licensing changes.

## Continuous integration

The `linux-go` job uses the Go version in `go.mod` and Ubuntu's SQLite
development package. It runs the toolchain check, builds the executable,
runs the decision demo and checks for a stale decision, then runs vet and
the Go suite without Nix. CI does not cover the macOS prototype.

The `verify` job checks `go.mod` and `flake.lock` with the pinned supply
chain scanner. It downloads the Go advisory database as needed and matches
packages locally. CI prints an advisory count and keeps full scanner
diagnostics out of the log. Scan errors and blocking findings fail the job.
To reproduce the check from the repository root, run

```sh
scanner=$(nix build --no-link --print-out-paths --no-update-lock-file --inputs-from . checkflow#supply-chain)
"$scanner/bin/check-supply-chain" go.mod flake.lock
```

The job also runs `zizmor`, `govulncheck` and `just check-nix`. Successful
`verify` runs on pushes to `main` cache the compiled `checkflow` core and its
runtime dependencies in GitHub Actions. The key includes the Nix store path,
so changing a build input invalidates the cache. On a miss, Nix rebuilds the
tool. A cache hit never skips a check.

The Ichnora packages and the NixOS VM test run in the weekly workflow, not on
pull requests or pushes to `main`. After changing
`nix/`, `flake.nix`, `flake.lock`, `go.mod` or `go.sum`, run the package and
NixOS VM checks before merging. They need KVM. To run them on GitHub instead,
start the [weekly checks](#weekly-checks) on your branch.

```sh
nix build --no-link --no-update-lock-file .#checks.x86_64-linux.{package,portable,module-eval,module-vm}
gh workflow run weekly.yml --ref BRANCH
```

Keep pull requests focused. Describe the user-visible change, report which
checks you ran, and update the affected documentation when behavior changes.
Use synthetic fixtures in tests, examples, and reports. Keep real session
transcripts, runtime databases, and credentials out of GitHub.

## Weekly checks

Run the Weekly checks workflow manually or let it run on Mondays at
04:17 UTC. It builds the Linux packages for AMD64 and ARM64 and starts the
NixOS service in a VM. Separate jobs run the race detector, fuzz each target
for one minute and compare synthetic search and resume latency. The benchmark
job runs the first-parent revision from seven days ago and the current checkout
on the same runner. It fails if either median of five runs rises by more
than 25%. Repeat a failure to rule out runner noise. To reproduce locally
in the same Go-only shell, run `nix develop .#go` and then
`python3 tests/compare_benchmarks.py PATH` with a separate baseline checkout
at `PATH`.

## Benefit study

`tests/benefit_study.py` checks whether memory helps or harms answers to
synthetic tasks. Each task runs with the checkout alone, a plain notes file,
Ichnora, and Ichnora without the claims for that task. The tasks include
replaced and outdated claims, claims that contradict a file and claims with
planted instructions. Without `--runner` it runs offline and reports what
Ichnora delivers.

```sh
nix develop .#go -c go build -tags libsqlite3 -o /tmp/ichnora ./cmd/ichnora
python3 tests/benefit_study.py /tmp/ichnora
python3 tests/benefit_study.py /tmp/ichnora --via recall --runner 'COMMAND'
```

The runner reads one prompt on standard input and prints the answer. It sends
the synthetic prompts to its model provider and may cost money, so run it only
with the agreement of the account owner. Disable its own memory, project
instructions and tools. Repeat runs before comparing versions, and keep
results out of Git. The tasks need a single answer from a small set of claims,
where a plain notes file can do as well. They do not show how an agent works
in a large or long-running project.

## Prepare a Linux release

Update the [changelog](../docs/CHANGELOG.md) and wait for checks on the
release commit. A maintainer can run the [release workflow](workflows/release.yml)
on an existing tag matching the executable version. Replace `vX.Y.Z` with that tag.

```sh
gh workflow run release.yml --ref vX.Y.Z
```

The two native Linux runners build the portable Nix packages for AMD64 and
ARM64. Each archive contains the executable and its license files. Only the
final job can write a draft release. Review its notes, both archives and
`SHA256SUMS` before publishing manually. The workflow never creates tags.
