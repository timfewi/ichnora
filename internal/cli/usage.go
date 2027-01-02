//go:build (linux && !android) || (darwin && !ios)

package cli

const usage = `usage: ichnora <command> [flags] [args]

Agent commands (agent socket):
  watch NAME PATH         register an input (--tree or --progress), unwatch NAME removes it
  run NAME [--task ID] [--on WATCH] -- COMMAND ...    preserve child streams and status
      --record [--event KEY] [--expected-revision REV]   keep a recovery marker for the task
  jobs [NAME]             snapshot, delta (--cursor), or evidence (--id, --task, --running)
  wait NAME               wait up to 15 seconds (--id ID instead of NAME, --next, --cursor, --timeout)
  context QUERY           compact read-only context (--task, --file, --question, --max-bytes, --explain)
  context --objective GOAL  derive a focused preview query locally
  context --task ID --mode working_set|shortlist [--inputs-stdin] [--max-bytes N]
  search QUERY            scoped retrieval (--view, --derived-from, --task, --session, --kind, --file, --file-filter, --projection, --since, --until, --limit, --cursor)
  read ID...              batch details or one record (--chunked, --cursor)
  changes TASK_ID         task changes (--sync-token, --cursor, --kind, --projection, --limit)
  timeline ID             decision or task history (--cursor, --limit, --known-at, --valid-at)
  evidence CLAIM_ID       validate support and dependencies (--lines)
  sim propose|observe|history   record and retrieve problem-specific attempts (see docs/operations.md)
  sim compare PROBLEM LEFT RIGHT   compare attempts and recheck result files
  capture                 record claims; JSON CaptureRequest on stdin
  update ID               --status disputed|invalidated --reason TEXT
  task list|create|checkpoint|transition   (see docs/contract.md)
  resume TASK_ID          working context of an explicitly selected task
  recover --latest|--task ID   review the last accepted state after an interruption (--limit, --cursor)
  handoff export OUT --task ID --role ROLE [--depends-on ROLE]   write IDs and status to a private file
  handoff check FILE [--role ROLE]   compare entries for this worktree with their current tasks
  handoff compare FILE --role ROLE   recheck a sibling task in this worktree (--max-bytes N)
  handoff assemble OUT FILE...       merge private exports offline
  status                  health, scope, storage and historical boundaries (--detail includes zero counts)
  mcp                     stdio MCP bridge (--role reader|reader,capture)
  recall                  hook lookup in the caller's project (JSON on stdin; --format json|prompt-hook)

Owner commands (admin socket):
  projects | discover | enroll PATH | withdraw PROJECT | policy PATH
  cleanup status|pause|resume   inspect or pause automatic quarantine of missing checkouts
  relocate preview|apply PROJECT_ID --map WORKTREE_ID=ABSOLUTE_PATH ... [--name NAME]
                          [--accept-identity-change] [--confirm TOKEN]   keep identity after a move
  share CLAIM_ID --to PROJECT | --space NAME | revoke SHARE_ID
  space list | add NAME [--path DIR] | remove NAME   groups of projects that see the claims shared with them
  retention preview|apply --selector claim|claim-tree|session|project --target ID [--confirm TOKEN]
  backup OUT | environment

Service and maintenance:
  serve [--config PATH]   run the service (owns the database)
  restore --config PATH BACKUP   replace the database while the service is stopped
  tokenize [--objective] QUERY
  version
  --instructions            print the offline agent guide

Read commands accept --max-bytes. Output is the contract JSON; exit codes follow docs/contract.md.
`
