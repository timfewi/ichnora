set shell := ["sh", "-eu", "-c"]
set positional-arguments
export CGO_ENABLED := "1"

[private]
default:
    @printf '%s  ·  just <recipe>\n' "${PWD##*/}"
    @just --list --unsorted --list-heading ''

# ── Development ───────────────────────────────────────────────────────────────

# Check Go, Git, CGo and SQLite with FTS5.
[group('Development')]
doctor:
    @sh .githooks/checks/doctor.sh

# Build and run the Linux example in a temporary project.
[group('Development')]
demo:
    @bash docs/examples/decision-demo.sh --build

# Compile all packages without writing a binary.
[group('Development')]
build *args:
    @go build -tags libsqlite3 "$@" ./...

# Start the service with --config PATH or ICHNORA_CONFIG.
[group('Development')]
start *args:
    @go run -tags libsqlite3 ./cmd/ichnora serve "$@"

# Run all Go tests with optional go test flags.
[group('Development')]
test *args:
    @go test -tags libsqlite3 -count=1 "$@" ./...

# Show live test progress and package summaries with Python 3.
[group('Development')]
test-report *args:
    @python3 scripts/test-report.py "$@"

# ── Checks ────────────────────────────────────────────────────────────────────

# Check Go formatting, run go vet and run the test suite.
[group('Checks')]
check: lint test

# Check Go formatting and run go vet.
[group('Checks')]
lint: fmt-check
    @go vet -tags libsqlite3 ./...

# ── Formatting ────────────────────────────────────────────────────────────────

# Format Go source files.
[group('Formatting')]
fmt:
    @gofmt -w cmd internal tests

# List unformatted Go files and fail if any need changes.
[group('Formatting')]
fmt-check:
    @files="$(gofmt -l cmd internal tests)"; if [ -n "$files" ]; then printf '%s\n' "$files" >&2; exit 1; fi

# ── Nix ───────────────────────────────────────────────────────────────────────

# Check all formatting, vet, test, lint Nix files and evaluate the flake.
[group('Nix')]
check-nix: fmt-check-all check
    @statix check .
    @deadnix --fail .
    @nix flake check --offline --all-systems --no-build --no-write-lock-file .

# Run the full Nix build and test gate.
[group('Nix')]
verify:
    @nix flake check --all-systems --no-write-lock-file .

# Format all supported files with the pinned tools.
[group('Nix')]
fmt-all:
    @python3 .githooks/checks/format.py write default

# Check all supported files with the pinned tools.
[group('Nix')]
fmt-check-all:
    @python3 .githooks/checks/format.py check default

# ── Maintenance ───────────────────────────────────────────────────────────────

# Raise the package and CLI versions together with Python 3.
[group('Maintenance')]
bump level="patch":
    @python3 scripts/bump-version.py "$1"
