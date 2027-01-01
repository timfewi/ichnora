#!/usr/bin/env bash
# Exercise real commits in a disposable repository with synthetic version files.
set -euo pipefail
tmp=$(mktemp -d)
trap 'rm -rf "$tmp" "$tmp.leak"' EXIT
mkdir -p "$tmp/internal/contract"
cp -R .githooks "$tmp/"
mkdir "$tmp/bin"
cat >"$tmp/bin/go" <<'EOF'
#!/bin/sh
# Packages run their tests in subdirectories, which must not find the checkout.
if env | grep '^GIT_' | grep -v '^GIT_CEILING_DIRECTORIES=' || git -C internal/contract rev-parse --git-dir 2>/dev/null; then
  touch "$LEAK"
  exit 1
fi
test "$1" != "${FAIL_CHECK:-}"
EOF
cat >"$tmp/bin/gofmt" <<'EOF'
#!/bin/sh
printf '%s' "${UNFORMATTED:-}"
EOF
chmod +x "$tmp/bin/go" "$tmp/bin/gofmt"
export PATH="$tmp/bin:$PATH" LEAK="$tmp.leak"
mkdir "$tmp/scripts"
cp scripts/bump-version.py scripts/check-version.sh "$tmp/scripts/"
cd "$tmp"
unset GIT_DIR GIT_INDEX_FILE GIT_WORK_TREE ICHNORA_BUMP
git init -q -b main
git config user.name Tester
git config user.email test@example.invalid
git config commit.gpgsign false
git config core.hooksPath .githooks

check_version() {
  git show HEAD:flake.nix | grep -Fx "version = \"$1\";"
  git show HEAD:internal/contract/contract.go | grep -Fx "ReleaseVersion = \"$1\""
  test -z "$(git status --porcelain)"
}

echo 'version = "1.2.3";' >flake.nix
echo 'ReleaseVersion = "1.2.3"' >internal/contract/contract.go
git add .
git -c core.hooksPath=/dev/null commit -qm Initial
base=$(git rev-parse HEAD)
echo first >change
git add change
if FAIL_CHECK=vet git commit -qm Rejected; then exit 1; fi
if FAIL_CHECK=test git commit -qm Rejected; then exit 1; fi
if UNFORMATTED=cmd/main.go git commit -qm Rejected; then exit 1; fi
test "$(git rev-parse HEAD)" = "$base"
git diff --exit-code HEAD -- flake.nix internal/contract/contract.go
git commit -qm Patch
check_version 1.2.4
test ! -e "$LEAK"
echo second >change
git add change
ICHNORA_BUMP=minor git commit -qm Feature
check_version 1.3.0
python3 scripts/bump-version.py patch
git add flake.nix internal/contract/contract.go
git commit -qm Explicit
check_version 1.3.1
./scripts/check-version.sh "$base..HEAD"

echo third >change
git add change
echo '# local edit' >>flake.nix
if git commit -qm Partial; then exit 1; fi
grep -Fx '# local edit' flake.nix
git diff --cached --exit-code -- flake.nix internal/contract/contract.go
git restore flake.nix
git switch -qc topic
git commit -qm Topic
check_version 1.3.2
git switch -q main
git merge -q --no-ff -m Merge topic
check_version 1.3.2

# Git separates ceiling directories with colons.
git clone -q . "$tmp/a:b"
cd "$tmp/a:b"
if output=$(git -c core.hooksPath=.githooks -c user.name=Tester -c user.email=test@example.invalid \
  commit -q --allow-empty -m Rejected 2>&1); then exit 1; fi
grep -F 'without a colon' <<<"$output"
