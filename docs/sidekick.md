# Local Sidekick comparison

On Linux, follow the [development setup](../README.md#development) and run each demo separately.
Use the optional `just` runner for these commands.

```sh
ICHNORA_SIDEKICK_EVALUATION=fixture ICHNORA_SIDEKICK_MODE=assist \
  ICHNORA_SIDEKICK_REVISION="$(git rev-parse HEAD)" \
  just test -v -timeout=75s -run '^TestSidekick(FIFO|Replay|Delivery|Signals|Progress|Protocol)$'
just test -v -timeout=75s -run '^TestSidekick(Handoff|Envelope|Policy.*|Claim.*|Selections.*)$'
```

Replay prints graded passes for four arms and a private `metrics.json` path.
Expect pairwise steps to pass in every arm, joint recovery to pass when the
packet fits, and undersized steps to remain incomplete. Smoke checks fresh
CLI → MCP and MCP → CLI handoffs. Both use temporary repositories, homes,
services and sockets. They clean up automatically. Delete just the printed
metrics file and its empty parent directory when finished.

The default comparison uses a synthetic selector. `ICHNORA_SIDEKICK_MODE=off`
disables suggestions. `shadow` scores them without applying them.

## Experimental: local model selection

Working-set recovery is deterministic by default. A local model can rank
**optional** inputs in an offline experiment. The synthetic comparison does
not establish a model benefit. To try it, supply an
[offline executable](contract.md#offline-evaluation) and start with
`shadow` to evaluate suggestions before applying them in `assist`.

```sh
export ICHNORA_CONTEXT_SELECTOR_RUNNER=/absolute/path/to/local-selector
ICHNORA_SIDEKICK_EVALUATION=local ICHNORA_SIDEKICK_MODE=shadow \
  ICHNORA_SIDEKICK_REVISION="$(git rev-parse HEAD)" \
  just test -v -timeout=75s -run '^TestSidekickReplay$'
unset ICHNORA_CONTEXT_SELECTOR_RUNNER
```

Omit `proposal` for deterministic service selection. No model is installed
or invoked by the service, CLI or MCP bridge.
