#!/bin/sh
# Run from the checkout root. The store test uses a disposable database.
set -eu

required=0
for tool in go git; do
  if ! command -v "$tool" >/dev/null; then
    printf 'Missing %s (required for development).\n' "$tool" >&2
    required=1
  fi
done
for tool in bash jq realpath; do
  if ! command -v "$tool" >/dev/null; then
    printf 'Optional: install %s to run the Linux demo.\n' "$tool"
  fi
done
if [ "$required" -ne 0 ]; then
  exit 1
fi

export CGO_ENABLED=1
go version
git --version
printf 'Checking CGo, system SQLite with FTS5 and backup restoration...\n'
if ! go test -tags libsqlite3 -count=1 -run '^Test(LinkedSQLiteAndPragmas|RestoreMigratesKnownSchemaPrefixes)$' ./internal/store; then
  printf 'Check Go, your C compiler and SQLite. For FTS integrity errors, see the SQLite compatibility note in README.md.\n' >&2
  exit 1
fi
printf 'Ready for Go development.\n'
