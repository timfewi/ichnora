# Ichnora

**Pick up where your coding agent left off.** Ichnora is local memory
for Git projects. Save a decision with its source file. A new session
can resume the task and see whether the file has changed.

[Try it](#try-it-on-linux) · [Set up a project](docs/operations.md) · [Connect an agent](docs/operations.md#register-clients) · [CLI and MCP reference](docs/contract.md)

![A Bash session resumes a task to document port 8080. After an edit, Ichnora flags the decision as stale. The file now says 9090.](docs/examples/port.gif)

**Which port should the docs show?** The saved decision says 8080.
Ichnora flags it as stale and points to `deploy.toml`, which now says **9090**.
The Bash replay uses a synthetic task in an offline VM.
[See the commands and `jq` filters](docs/examples/decision-demo.sh).

## Try it on Linux

Clone the project as a regular user.

```sh
git clone https://github.com/timfewi/ichnora.git
cd ichnora
```

**With Nix flakes**, use the project shell. It includes Go, `gofmt`, a C
compiler and the SQLite headers. Stay in this shell for `just test` and
`just fmt`.

```sh
nix develop .
just demo
```

**With a native toolchain**, use Go 1.26.7+, a C compiler, SQLite development
headers with FTS5, Bash, Git, `realpath` and `jq`.

```sh
bash docs/examples/decision-demo.sh --build
```

Both commands run the same demo. It starts a temporary service, saves a
task, checks for `[current]` and `[stale]`, then removes its files.
No API key or model required.

## Use it with your agent

[Start the service](docs/operations.md#standalone-service) and
[connect your MCP client](docs/operations.md#register-clients).
Try these prompts in a project of your own.

**Before you close the chat** · [Save a decision](docs/agent-workflow.md#save-a-decision) with capture access.

> Check the project and worktree in Ichnora. Save the deployment decision
> we just made, link the file that supports it and checkpoint the next step.
> Give me the task ID.

**In a new chat** · Replace `TASK_ID` with that ID.

> Confirm Ichnora has the right project and worktree. Resume TASK_ID and
> verify the decision against the current files. What changed? Cite the
> source and tell me what to do next.

| Goal                         | CLI                                 | MCP                                   |
| ---------------------------- | ----------------------------------- | ------------------------------------- |
| Confirm project and worktree | `ichnora status`                    | `memory_status({})`                   |
| Find a decision              | `ichnora context "deployment port"` | `memory_context`                      |
| Resume a task                | `ichnora resume TASK_ID`            | `memory_task` with `resume`           |
| Investigate stale results    | `ichnora search --view review`      | `memory_search` with `view: "review"` |

Run `ichnora --instructions` for the agent guide. Verify the decision itself
even when its source file is unchanged.

Only the local service opens SQLite. Ichnora makes no model calls and
collects no chat transcripts. Your client can send retrieved text to its
provider, including through [optional prompt recall](docs/operations.md#optional-prompt-recall).

## Development

On Debian or Ubuntu with Go installed, the demo packages are
`build-essential libsqlite3-dev bash git coreutils jq`.
Use a recent SQLite. Version 3.45.1 on Ubuntu 24.04 failed the backup
restore check in CI. If the doctor fails there, upgrade SQLite or use
[the Nix build](docs/operations.md#install-on-linux).

```sh
export CGO_ENABLED=1
sh .githooks/checks/doctor.sh
go build -tags libsqlite3 -o ./ichnora ./cmd/ichnora
go vet -tags libsqlite3 ./...
go test -tags libsqlite3 -count=1 ./...
```

`just check` runs formatting checks, vet and tests. See
[Contributing](.github/CONTRIBUTING.md) for hooks and release steps.

[Agent workflow](docs/agent-workflow.md) · [Source map](docs/architecture.md#where-to-make-changes) · [Backup and restore](docs/operations.md#backup-and-restore) · [Changelog](docs/CHANGELOG.md) · [Security](.github/SECURITY.md)

[Apache-2.0](LICENSE) · [Third-party licenses](LICENSES/) · [Notices](THIRD_PARTY_NOTICES.txt)
