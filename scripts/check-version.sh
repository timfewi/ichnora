#!/usr/bin/env bash
# Require every non-merge commit in a revision range to raise `version` in
# flake.nix above its first parent. Usage: scripts/check-version.sh REVISION_RANGE
set -euo pipefail
shopt -s inherit_errexit

flake_version() {
  local revision=$1
  local versions
  versions=$(git show "$revision:flake.nix" | sed -En 's/^ *version = "([0-9]+\.[0-9]+\.[0-9]+)";$/\1/p')
  if [[ -z $versions || $versions == *$'\n'* ]]; then
    printf 'version-bumps: %s:flake.nix must declare exactly one version = "X.Y.Z";\n' "$revision" >&2
    return 1
  fi
  printf '%s\n' "$versions"
}

is_raised() {
  local previous=$1 candidate=$2
  local highest
  highest=$(printf '%s\n%s\n' "$previous" "$candidate" | sort -V | tail -n 1)
  [[ $candidate != "$previous" && $highest == "$candidate" ]]
}

main() {
  if [[ $# -ne 1 ]]; then
    printf 'usage: scripts/check-version.sh REVISION_RANGE\n' >&2
    return 2
  fi
  local commits
  commits=$(git rev-list --no-merges "$1")
  local failed=0 commit parent_version commit_version
  for commit in $commits; do
    parent_version=$(flake_version "$commit^")
    commit_version=$(flake_version "$commit")
    if ! is_raised "$parent_version" "$commit_version"; then
      printf 'version-bumps: %s does not raise version (%s -> %s)\n' \
        "$(git log -1 --format='%h "%s"' "$commit")" "$parent_version" "$commit_version" >&2
      failed=1
    fi
  done
  if ((failed)); then
    printf 'Raise version in flake.nix in every commit: the minor level for new behavior, otherwise the patch level.\n' >&2
  fi
  return "$failed"
}

main "$@"
