# NixOS module

The module in `nix/module.nix` generates the service configuration and the
systemd units. It exports only the agent socket path to sessions. The owner
names the admin socket for each admin command. File modes and the UID check in
the [server](../internal/server/server.go) form the boundary, not the hidden path.

## Activation epoch

The epoch program in `nix/environment.nix` publishes the declared facts for
the service, which only reads that descriptor. It keeps the last published
copy as `environment.json` in the state directory and reuses the epoch only
for equal facts. It removes the old record before writing a new one. An error
leaves no descriptor, so `environment` dependencies become unknown. Database
[restore](../cmd/ichnora/restore.go) never touches the record.

## Module checks

The evaluation check in `tests/module-eval.nix` also runs the
epoch cases in `tests/environment-epoch.sh` for reuse, rotation and errors.
The VM check in `tests/module-vm.nix` covers reboots, a changed system, owner
commands, foreign UIDs and restore. See the
[operations guide](../docs/operations.md#optional-nixos-module) for migration.
