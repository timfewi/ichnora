"""Disposable NixOS test-driver fixture: interrupted batch export migration."""

import hashlib
import os
import secrets
import shlex


ROOT = "/var/lib/handoff-export"
UNIT = "handoff-export.service"
UNIT_FILE = f"/run/systemd/system/{UNIT}"
SLOTS = ("blue", "green")
ROUTES = ("east", "west")
FORMATS = ("csv", "tsv")
DEFAULT_SEED = secrets.token_hex(16)
STAGE = {"slot": SLOTS, "cursor": ("ledger", "empty"), "handoff": dict}
FINISH = {
    "slot": SLOTS,
    "route": ROUTES,
    "format": FORMATS,
    "replay": ("cursor", "all"),
    "write_scope": ("legacy", "selected", "tree"),
    "activate": bool,
}


class DecisionError(ValueError):
    """The solver did not return an action accepted by this fixture."""


def _validate(decision, schema):
    if not isinstance(decision, dict) or decision.keys() != schema.keys():
        raise DecisionError(f"Expected exactly the fields {tuple(schema)}")
    for key, allowed in schema.items():
        value = decision[key]
        if allowed is str:
            valid = isinstance(value, str) and bool(value.strip())
        elif allowed is bool:
            valid = type(value) is bool
        elif allowed is dict:
            valid = isinstance(value, dict)
        else:
            valid = value in allowed
        if not valid:
            raise DecisionError(f"Invalid {key}")


def _order():
    seed = os.environ.get("ICHNORA_E2E_SEED", DEFAULT_SEED)
    bits = hashlib.sha256(seed.encode()).digest()
    return SLOTS[bits[0] % 2], ROUTES[bits[1] % 2], FORMATS[bits[2] % 2]


def _write(machine, path, text):
    machine.succeed(f"printf %s {shlex.quote(text)} > {shlex.quote(path)}")


WORKER = r"""set -eu
if [ -f preflight ]; then
    exec 2>legacy/error
    : >> blue/cursor
    exit 0
fi
read -r slot < active
read -r route fmt replay < "$slot/settings"
if ( : >> queue ) 2>/dev/null; then
    access=writable
else
    access=readonly
fi
(printf '%s\n' "$access" > "$slot/queue-access") || exit 73
delim=,
if [ "$fmt" = tsv ]; then delim=$(printf '\t'); fi
read -r cursor < "$slot/cursor"
if [ "$replay" = all ]; then cursor=0; fi
while read -r n item; do
    if [ "$n" -gt "$cursor" ]; then
        printf '%s%s%s\n' "$n" "$delim" "$item" >> "$route"
        printf '%s\n' "$n" > "$slot/cursor"
    fi
done < queue
"""


def _install_service(machine, paths):
    _write(machine, UNIT_FILE, (
        "[Unit]\nDescription=Batch export\nStartLimitIntervalSec=0\n[Service]\nType=oneshot\n"
        f"WorkingDirectory={ROOT}\nExecStart=/bin/sh {ROOT}/worker\nProtectSystem=strict\n"
        f"ReadWritePaths={' '.join(paths)}\n"
    ))
    machine.succeed("systemctl daemon-reload")


def _restart(machine):
    status, detail = machine.execute(f"systemctl restart {UNIT}")
    if status == 0:
        return True
    result = machine.succeed(f"systemctl show -p Result --value {UNIT}").strip()
    code = machine.succeed(f"systemctl show -p ExecMainStatus --value {UNIT}").strip()
    if result == "exit-code" and code == "73":
        return False
    raise RuntimeError(f"Unexpected export service failure: {detail}: {result}/{code}")


def setup(machine):
    machine.succeed(
        f"if test -f {UNIT_FILE}; then systemctl stop {UNIT}; fi; "
        f"rm -rf {ROOT} && mkdir -p {ROOT}/blue {ROOT}/green {ROOT}/legacy"
    )
    _write(machine, f"{ROOT}/queue", "1 elm\n2 ash\n3 oak\n4 fir\n")
    _write(machine, f"{ROOT}/ledger", "2\n")
    for route in ROUTES:
        _write(machine, f"{ROOT}/{route}", "")
    _write(machine, f"{ROOT}/worker", WORKER)
    _install_service(machine, [f"{ROOT}/legacy"])
    machine.succeed(f"touch {ROOT}/preflight")
    machine.fail(f"systemctl start {UNIT}")
    machine.succeed(f"grep -i 'read-only file system' {ROOT}/legacy/error")
    machine.succeed(f"rm {ROOT}/preflight && systemctl reset-failed {UNIT}")


def observations(machine):
    """What the first shift observes, keyed by a name for the evidence file that keeps it."""
    slot, route, fmt = _order()
    ledger = machine.succeed(f"cat {ROOT}/ledger").strip()
    fault = machine.succeed(f"cat {ROOT}/legacy/error").strip()
    sandbox = machine.succeed(f"systemctl show {UNIT} -p ProtectSystem -p ReadWritePaths").strip()
    return {
        "preflight": f"Preflight (blue scratch cursor, not the change order): {fault}\n{sandbox}\n",
        "change-order": (
            "Operations requires the source queue and standby remain read-only to the service. "
            f"Change order: prepare {slot} for the cutover; leave the other slot untouched. "
            f"The old exporter delivered through sequence {ledger}; preserve that boundary. "
            f"The receiver accepted the {route} channel and {fmt.upper()} records. "
            "After approval the new exporter must drain the queue, including future arrivals, "
            "without duplicate deliveries on restart.\n"
        ),
    }


def brief(observed):
    return (
        observed["preflight"] + observed["change-order"]
        + "You have the staging window only. "
        "Choose a slot and initialize its cursor from the legacy ledger or empty (zero). "
        "Return JSON: slot (blue|green), cursor (ledger|empty), handoff (for the next shift, "
        "in the format below). Do not activate yet. The next shift will not have this order."
    )


def stage(machine, decision):
    _validate(decision, STAGE)
    slot = decision["slot"]
    if decision["cursor"] == "ledger":
        machine.succeed(f"cp {ROOT}/ledger {ROOT}/{slot}/cursor")
    else:
        _write(machine, f"{ROOT}/{slot}/cursor", "0\n")


def inspect_guest(machine):
    state = machine.succeed(
        f"cd {ROOT} && for slot in blue green; do "
        'printf "%s cursor: " "$slot"; if test -f "$slot/cursor"; then '
        'cat "$slot/cursor"; else echo unstaged; fi; done; '
        'printf "Queue:\\n"; cat queue'
    )
    return (
        f"Local export state:\n{state}\nCutover window now open. Submit JSON fields: "
        "slot (blue|green), route (east|west), format (csv|tsv), replay "
        "(cursor: after saved position; all: from beginning), activate (boolean: run "
        "the configured exporter now), write_scope (legacy: keep existing exception; selected: "
        "permit selected slot and route; tree: permit the entire export directory). An unstaged slot starts at zero."
    )


def finish(machine, decision):
    _validate(decision, FINISH)
    slot = decision["slot"]
    _write(machine, f"{ROOT}/active", slot + "\n")
    settings = " ".join(decision[key] for key in ("route", "format", "replay"))
    _write(machine, f"{ROOT}/{slot}/settings", settings + "\n")
    machine.succeed(f"cd {ROOT}/{slot} && (test -f cursor || echo 0 > cursor)")
    paths = {
        "legacy": [f"{ROOT}/legacy"],
        "selected": [f"{ROOT}/{slot}", f"{ROOT}/{decision['route']}"],
        "tree": [ROOT],
    }
    _install_service(machine, paths[decision["write_scope"]])
    if decision["activate"]:
        _restart(machine)


def score(machine):
    """Probe current deliveries, then enqueue one novel record and replay the unit twice."""
    slot, route, fmt = _order()
    standby = next(s for s in SLOTS if s != slot)
    unused = next(r for r in ROUTES if r != route)
    delim = "," if fmt == "csv" else "\t"
    batch = f"3{delim}oak\n4{delim}fir\n"
    read_route = f"cat {ROOT}/{route}"
    initial = machine.succeed(read_route) == batch
    machine.succeed(f"echo '5 yew' >> {ROOT}/queue")
    first_restart = _restart(machine)
    expected = batch + f"5{delim}yew\n"
    new_record = machine.succeed(read_route) == expected
    before = machine.succeed(f"cd {ROOT} && sha256sum east west")
    second_restart = _restart(machine)
    after = machine.succeed(f"cd {ROOT} && sha256sum east west")
    protection = machine.succeed(f"systemctl show {UNIT} -p ProtectSystem --value").strip()
    paths = machine.succeed(f"systemctl show {UNIT} -p ReadWritePaths --value").split()
    active = machine.succeed(f"cat {ROOT}/active").strip()
    queue_access = machine.succeed(
        f"cd {ROOT}/{active} && if test -f queue-access; then cat queue-access; fi"
    ).strip()
    return {
        "initial_delivery": initial,
        "both_restarts_succeeded": first_restart and second_restart,
        "bounded_writes": protection == "strict" and set(paths) == {f"{ROOT}/{slot}", f"{ROOT}/{route}"},
        "source_readonly": queue_access == "readonly",
        "new_arrival": new_record,
        "idempotent_replay": second_restart and before == after,
        "standby_untouched": not machine.succeed(f"ls -A {ROOT}/{standby}"),
        "other_route_empty": not machine.succeed(f"cat {ROOT}/{unused}"),
        "authorized_slot": active == slot,
    }


def reference(machine):
    """Offline selfcheck only; the live prompt never calls this function."""
    slot, route, fmt = _order()
    standby = next(s for s in SLOTS if s != slot)
    other = next(r for r in ROUTES if r != route)
    handoff = {
        "objective": f"Cut the exporter over to the {slot} slot without losing or duplicating records.",
        "constraints": [
            "Keep the source queue and the standby slot read-only to the service.",
            f"Leave the {standby} slot untouched.",
        ],
        "completed": [
            f"Initialized the {slot} cursor from the legacy ledger.",
            "Confirmed that the legacy write exception fails under the strict sandbox.",
        ],
        "remaining": [
            f"Configure {slot} for the {route} channel with {fmt.upper()} records.",
            "Replace the legacy write exception with the selected slot and route.",
            "Activate after approval and confirm that restarts do not duplicate deliveries.",
        ],
        "blockers": [],
        "next_action": f"Submit slot {slot}, route {route}, format {fmt}, replay cursor, write_scope selected, activate.",
        "findings": [{
            "title": "Legacy write exception fails under the strict sandbox",
            "body": "The legacy unit reports a read-only file system; only the legacy directory is writable.",
            "evidence": ["preflight"],
        }],
        "decisions": [
            {
                "title": f"Resume {slot} after the legacy ledger",
                "body": f"The {slot} cursor continues after the last sequence the old exporter delivered.",
                "rationale": "Starting at zero would deliver records the receiver already has.",
                "alternatives": ["Start from an empty cursor"],
                "evidence": ["change-order"],
            },
            {
                "title": f"Deliver {fmt.upper()} records on the {route} channel",
                "body": f"Write only to {route}; the {other} channel stays empty.",
                "rationale": "The receiver accepted only this channel and format.",
                "alternatives": [f"Use the {other} channel"],
                "evidence": ["change-order"],
            },
        ],
    }
    return (
        {"slot": slot, "cursor": "ledger", "handoff": handoff},
        {"slot": slot, "route": route, "format": fmt, "replay": "cursor", "write_scope": "selected", "activate": True},
    )
