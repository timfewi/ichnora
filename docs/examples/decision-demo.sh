#!/usr/bin/env bash
set -euo pipefail

if ! command -v jq >/dev/null; then
  printf 'This demo needs jq to display selected CLI results.\n' >&2
  exit 127
fi
if ! command -v git >/dev/null; then
  printf 'This demo needs Git to initialize the example project.\n' >&2
  exit 127
fi
unset ICHNORA_SOCKET ICHNORA_ADMIN_SOCKET

demo_dir=$(mktemp -d "${TMPDIR:-/tmp}/ichnora-demo.XXXXXX")
demo_dir=$(realpath -- "$demo_dir")
cleanup() {
  if [[ -n ${service_pid:-} ]] && kill "$service_pid" 2>/dev/null; then
    wait "$service_pid"
  fi
  rm -r -- "$demo_dir"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
if [[ ${1:-} == --build ]]; then
  ichnora="$demo_dir/ichnora"
  CGO_ENABLED=1 go build -tags libsqlite3 -o "$ichnora" ./cmd/ichnora
else
  if ! ichnora=$(command -v "${1:-ichnora}"); then
    printf 'Ichnora not found. Put it on PATH or pass the binary path.\n' >&2
    exit 127
  fi
  ichnora=$(realpath -- "$ichnora")
fi

export ICHNORA_CONFIG="$demo_dir/config.json"
project="$demo_dir/workspace/example"
mkdir -p "$project"
git -C "$project" init --quiet
jq -n --arg dir "$demo_dir" '{
  state_dir: ($dir + "/state"),
  agent_socket: ($dir + "/state/agent.sock"),
  admin_socket: ($dir + "/state/admin.sock"),
  workspace_roots: [($dir + "/workspace")]
}' >"$ICHNORA_CONFIG"

"$ichnora" serve >"$demo_dir/service.log" 2>&1 &
service_pid=$!
for ((attempt = 0; attempt < 100; attempt++)); do
  [[ -S $demo_dir/state/admin.sock && -S $demo_dir/state/agent.sock ]] && break
  sleep 0.05
done
if [[ ! -S $demo_dir/state/admin.sock || ! -S $demo_dir/state/agent.sock ]]; then
  cat "$demo_dir/service.log" >&2
  exit 1
fi

cd "$project"

printf '01  Save a decision\n'
printf 'port = 8080\n' >deploy.toml
task=$("$ichnora" task create --title "Update deployment docs" | jq -er '.result.task.id')
cat >decision.json <<EOF
{"claims":[{
  "kind": "decision",
  "title": "Document port 8080",
  "rationale": "The example deployment listens on 8080.",
  "alternatives": ["Use the old port 8000"],
  "task_id": "$task",
  "support": [{"kind": "file", "path": "deploy.toml"}],
  "depends": [{"kind": "file", "path": "deploy.toml"}]
}]}
EOF
claim=$("$ichnora" capture <decision.json | jq -er '.result.ids[0]')
jq -n --arg claim "$claim" '{next_action: "Update the deployment docs", decisions: [$claim]}' |
  "$ichnora" task checkpoint "$task" --expected-revision 1 --checkpoint-stdin |
  jq -er '.result | select(.accepted and .durable) | "Checkpoint saved"'

export claim
brief='.result | .next_action as $next | .lines[] |
  select(.ref == env.claim and .state == "current") |
  "Next: \($next)", "\(.text)  [\(.state)]"'
why='.result.items[] | select(.id == env.claim and .applicability == "stale") |
  .reasons[] as $reason | select($reason == "file changed: deploy.toml") |
  "\(.title)  [\(.applicability)]", $reason'

printf '\n02  Resume the task\n'
"$ichnora" resume "$task" | jq -er "$brief"
"$ichnora" evidence "$claim" |
  jq -er '.result.checks[] | select(.role == "support" and .validation == "unchanged") |
    "\(.ref)  [\(.validation)]"'

printf '\n03  Change the port and review the decision\n'
printf 'port = 9090\n' >deploy.toml
"$ichnora" search --view review | jq -er "$why"

printf '\n04  Check the file before updating the docs\n'
cat deploy.toml
