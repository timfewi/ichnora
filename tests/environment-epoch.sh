#!/usr/bin/env bash
# Exercise the activation epoch program on synthetic facts. Run it without root
# privileges because the permission cases need them.
# Usage: environment-epoch.sh PROGRAM
set -euo pipefail
shopt -s inherit_errexit

program=$1
umask 077
tmp=$(mktemp -d)
cleanup() {
  chmod -R u+rwx "$tmp"
  rm -rf "$tmp"
}
trap cleanup EXIT

state=$tmp/state
record=$state/environment.json
descriptor=$tmp/run/environment.json
mkdir "$state" "$tmp/run"
echo '{"format":"ichnora.environment/1","system_identity":"fixture","harness_versions":{"a":"1","b":"1"}}' >"$tmp/a.json"
echo '{"harness_versions": {"b": "1", "a": "1"}, "system_identity": "fixture", "format": "ichnora.environment/1"}' >"$tmp/a-reordered.json"
echo '{"format":"ichnora.environment/1","system_identity":"fixture","harness_versions":{"a":"2","b":"1"}}' >"$tmp/b.json"

fail() {
  printf 'environment-epoch: %s\n' "$1" >&2
  exit 1
}

publish() {
  "$program" "$tmp/$1.json" "$record" "$descriptor" >"$tmp/log" 2>&1
}

epoch() {
  jq -er '.activation_epoch' "$descriptor"
}

declare -A seen=()

expect_new() {
  local facts=$1 case=$2 current
  publish "$facts" || fail "$case: $(cat "$tmp/log")"
  current=$(epoch)
  [[ -z ${seen[$current]:-} ]] || fail "$case: an earlier epoch returned"
  seen[$current]=1
  cmp "$record" "$descriptor" || fail "$case: record and descriptor differ"
  [[ ! -L $record && $(stat -c %a "$record") == 600 ]] || fail "$case: the record is not a private file"
  [[ $(jq -S 'del(.activation_epoch)' "$descriptor") == "$(jq -S . "$tmp/$facts.json")" ]] ||
    fail "$case: the published facts differ"
}

expect_kept() {
  local facts=$1 case=$2 before
  before=$(cat "$record")
  publish "$facts" || fail "$case: $(cat "$tmp/log")"
  [[ $(cat "$descriptor") == "$before" && $(cat "$record") == "$before" ]] || fail "$case: the epoch changed"
}

expect_failure() {
  local facts=$1 case=$2
  if publish "$facts"; then
    fail "$case: the program succeeded"
  fi
  [[ ! -e $descriptor ]] || fail "$case: a descriptor remained after the error"
}

expect_new a "first start"
expect_kept a "restart"
rm "$descriptor"
expect_kept a "reboot"
expect_kept a-reordered "equal facts in another order"
expect_new b "changed facts"
expect_new a "return to earlier facts"

rm "$record"
expect_new a "explicit reset"

valid=$(cat "$record")
invalid_records=(
  ""
  "{"
  "null"
  "[]"
  '{"activation_epoch":"fixed"}'
  "$valid$valid"
  "${valid%\}},\"activation_epoch\":\"$(epoch)\"}"
  "${valid%\}},\"extra\":true}"
  "${valid/$(epoch)/fixed}"
)
for invalid in "${invalid_records[@]}"; do
  printf '%s' "$invalid" >"$record"
  expect_new a "invalid record '$invalid'"
done

mv "$record" "$tmp/elsewhere.json"
ln -s "$tmp/elsewhere.json" "$record"
expect_new a "symbolic link as record"

echo partial >"$record.tmp"
expect_kept a "leftover from an interrupted write"
expect_new b "leftover before a change"
expect_new a "change after a leftover"

chmod 000 "$record"
expect_failure a "unreadable record"
chmod 600 "$record"
expect_kept a "readable again"

chmod 500 "$state"
expect_kept a "unchanged facts on read-only state"
expect_failure b "changed facts on read-only state"
chmod 700 "$state"
expect_kept a "change that was never published"

mkdir -p "$record.tmp/blocked"
expect_failure b "interrupted change"
rm -r "$record.tmp"
expect_new a "earlier facts after an interrupted change"

echo '{' >"$tmp/broken.json"
expect_failure broken "invalid facts"
expect_kept a "record after invalid facts"

rm "$record"
mkdir "$record"
expect_failure a "directory as record"
rmdir "$record"
mv "$state" "$tmp/detached"
expect_failure a "missing state directory"
[[ ! -e $state ]] || fail "the program created the state directory"

echo "environment-epoch: ${#seen[@]} distinct epochs, all cases passed"
