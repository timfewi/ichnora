set shell := ["bash", ".just-shell"]
set positional-arguments

# Show available recipes.
default:
    @just --list

# Run declared fast checks; accepts project-check options such as --json.
lint *args:
    @project-check fast "$@"

# Run the declared full gate; accepts project-check options such as --json.
verify *args:
    @project-check full "$@"

# Format supported repository files using pinned tools.
fmt:
    @python3 .project-format.py write default

# Check formatting without changing files.
fmt-check:
    @python3 .project-format.py check default

# Alias for the declared fast gate.
check *args:
    @project-check fast "$@"

# Run the service with a configuration file (default: $ICHNORA_CONFIG).
start *args:
    @go run -tags libsqlite3 ./cmd/ichnora serve "$@"

# Run the Go tests against the linked Nix SQLite with live progress; accepts go test flags.
test *args:
    @python3 .test-report.py "$@"

# Compile all packages without writing artifacts.
build *args:
    @go build -tags libsqlite3 "$@" ./...

# Refresh and open the local Tabula overview.
tabula-view:
    @tabula view . --open

# Raise the package and CLI versions together.
bump level="patch":
    @python3 .bump-version.py "$1"
