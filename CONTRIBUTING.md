# Contributing to Ichnora

Use [GitHub Issues](https://github.com/timfewi/ichnora/issues) for bugs and feature
requests. For bugs, include the Ichnora version, the affected client or adapter,
and steps to reproduce the behavior with synthetic data. Use the
[security reporting process](SECURITY.md) for potential vulnerabilities.

Start with the [README](README.md), the [operations guide](docs/operations.md),
and the [project policy](AGENTS.md) for development conventions. From the root
of your checkout, run:

```sh
nix develop .
just fmt
just check
```

## Automatic version bumps

Enable the hooks once per clone with `git config core.hooksPath .githooks`.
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

## Continuous integration

The `verify` job checks `go.mod` and `flake.lock` with the pinned supply
chain scanner. It downloads the Go advisory database as needed and matches
packages locally. CI prints an advisory count and keeps full scanner
diagnostics out of the log. Scan errors and blocking findings fail the job.
To reproduce the check from the repository root, run

```sh
scanner=$(nix build --no-link --print-out-paths --no-update-lock-file --inputs-from . project-check#supply-chain)
"$scanner/bin/check-supply-chain" go.mod flake.lock
```

The job also runs `zizmor`, `govulncheck` and `just check` in parallel
with the Linux package and NixOS VM job. Successful `verify` runs on pushes
to `main` cache the compiled `project-check` core and its runtime dependencies
in GitHub Actions. The key includes the Nix store path, so changing a build
input invalidates the cache. On a miss, Nix rebuilds the tool. A cache
hit never skips a check.

Keep pull requests focused. Describe the user-visible change, report which
checks you ran, and update the affected documentation when behavior changes.
Use synthetic fixtures in tests, examples, and reports. Keep real session
transcripts, runtime databases, and credentials out of GitHub.

## Weekly Go checks

Run the Weekly Go checks workflow manually or let it run on Mondays at
04:17 UTC. Separate jobs run the race detector, fuzz each target for one
minute and compare synthetic search and resume latency. The benchmark job
runs the first-parent revision from seven days ago and the current checkout
on the same runner. It fails if either median of five runs rises by more
than 25%. Repeat a failure to rule out runner noise. To reproduce locally
in the same Go-only shell, run `nix develop .#go` and then
`python3 tests/compare_benchmarks.py PATH` with a separate baseline checkout
at `PATH`.
