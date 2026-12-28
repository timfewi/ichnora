"""Persist and retrieve the first shift's handoff through the guest CLI."""

import json
import shlex


PROJECT = "/home/alice/code/example"
ADMIN_SOCKET = "/run/custom-memory/admin/owner.sock"
TITLE = "Exporter cutover handoff"
EVIDENCE_DIR = "ops"
READ_BYTES = "65536"
HANDOFF_BYTES = 16384
MAX_CLAIMS = 6
CHECKPOINT_TEXT = ("objective", "next_action")
CHECKPOINT_LISTS = ("constraints", "completed", "remaining", "blockers")
CLAIM_FIELDS = {
    "findings": ("title", "body", "evidence"),
    "decisions": ("title", "body", "rationale", "alternatives", "evidence"),
}
HANDOFF_FIELDS = {*CHECKPOINT_TEXT, *CHECKPOINT_LISTS, *CLAIM_FIELDS}
REPEATED_TEXT_BYTES = 40
LEGEND = 'An object {"$t": n} stands for texts[n]; "shared" holds fields that every response repeats.'


class InvalidHandoff(ValueError):
    """The first shift's handoff does not fit the checkpoint format."""


def _guest(machine, command):
    script = f"cd {PROJECT} && {command}"
    return machine.succeed("su - alice -c " + shlex.quote(script))


def _call(machine, *args, payload=None):
    command = shlex.join(["ichnora", *args])
    if payload is not None:
        command = "printf %s " + shlex.quote(json.dumps(payload)) + " | " + command
    return json.loads(_guest(machine, command))


def _cli(machine, *args, payload=None):
    response = _call(machine, *args, payload=payload)
    assert response["ok"], response.get("error")
    return response["result"]


def _submit(machine, *args, payload):
    """Ichnora enforces the content bounds; an invalid request is the handoff author's error."""
    response = _call(machine, *args, payload=payload)
    if not response["ok"] and response["error"]["code"] == "invalid_request":
        raise InvalidHandoff(response["error"]["message"])
    assert response["ok"], response.get("error")
    return response["result"]


def prepare(machine):
    machine.wait_for_unit("ichnora.service")
    machine.wait_until_succeeds(
        "su - alice -c " + shlex.quote(f'test -S "$ICHNORA_SOCKET" && test -S {ADMIN_SOCKET}')
    )
    _guest(machine, "git init -q")
    project = _cli(machine, "enroll", PROJECT, "--admin-socket", ADMIN_SOCKET)
    root, = [root for root in project["roots"] if root["path"] == PROJECT]
    scope = _cli(machine, "status")["scope"]
    assert scope["project_id"] == project["id"] and scope["worktree"] == root["worktree"]


def record_evidence(machine, observed: dict[str, str]) -> dict[str, str]:
    """Keep each observation as a project file and return its path by name."""
    paths = {name: f"{EVIDENCE_DIR}/{name}.txt" for name in observed}
    _guest(machine, f"umask 077 && mkdir -p {EVIDENCE_DIR}")
    for name, text in observed.items():
        _guest(machine, f"umask 077 && printf %s {shlex.quote(text)} > {shlex.quote(paths[name])}")
    return paths


def instructions(evidence: dict[str, str]) -> str:
    names = " or ".join(f'"{name}" ({path})' for name, path in evidence.items())
    return (
        'Handoff format, an Ichnora task checkpoint: {"objective": text, "constraints": [text], '
        '"completed": [text], "remaining": [text], "blockers": [text], "next_action": text, '
        '"findings": [{"title": text, "body": text, "evidence": [name]}], '
        '"decisions": [{"title": text, "body": text, "rationale": text, "alternatives": [text], "evidence": [name]}]}. '
        f"Each evidence name is {names}. Lists may be empty, except decisions and each evidence list. "
        f"Use at most {MAX_CLAIMS} findings and {MAX_CLAIMS} decisions, and keep the handoff within "
        f"{HANDOFF_BYTES} UTF-8 bytes."
    )


def _is_text(value):
    return isinstance(value, str) and bool(value.strip())


def _is_texts(value):
    return isinstance(value, list) and all(_is_text(item) for item in value)


def _claim_error(claim, fields, evidence):
    if not isinstance(claim, dict):
        return "is not an object"
    if claim.keys() != set(fields):
        return f"needs exactly the fields {list(fields)}"
    cited = claim["evidence"]
    if not (isinstance(cited, list) and cited and len(set(cited)) == len(cited)):
        return "needs a nonempty evidence list without repeats"
    if not set(cited) <= evidence.keys():
        return f"evidence must name {sorted(evidence)}"
    texts = [claim[field] for field in fields if field not in ("alternatives", "evidence")]
    if not all(_is_text(text) for text in texts) or not _is_texts(claim.get("alternatives", [])):
        return "needs text fields"
    return None


def validate(handoff, evidence: dict[str, str]):
    if not isinstance(handoff, dict) or handoff.keys() != HANDOFF_FIELDS:
        raise InvalidHandoff(f"Expected exactly the handoff fields {sorted(HANDOFF_FIELDS)}")
    if len(json.dumps(handoff, ensure_ascii=False).encode()) > HANDOFF_BYTES:
        raise InvalidHandoff(f"handoff exceeds {HANDOFF_BYTES} UTF-8 bytes")
    if not all(_is_text(handoff[key]) for key in CHECKPOINT_TEXT):
        raise InvalidHandoff("objective and next_action need text")
    if not all(_is_texts(handoff[key]) for key in CHECKPOINT_LISTS):
        raise InvalidHandoff("checkpoint lists hold text")
    for group, fields in CLAIM_FIELDS.items():
        claims = handoff[group]
        if not isinstance(claims, list) or len(claims) > MAX_CLAIMS:
            raise InvalidHandoff(f"{group} must be a list of at most {MAX_CLAIMS} entries")
        for position, claim in enumerate(claims):
            error = _claim_error(claim, fields, evidence)
            if error:
                raise InvalidHandoff(f"{group}[{position}] {error}")
    if not handoff["decisions"]:
        raise InvalidHandoff("handoff needs at least one decision")


def _claim(group, entry, evidence, task_id):
    files = [{"kind": "file", "path": evidence[name]} for name in entry["evidence"]]
    claim = {
        "kind": "decision" if group == "decisions" else "observation",
        "title": entry["title"],
        "body": entry["body"],
        "task_id": task_id,
        "support": files,
        "depends": files,
    }
    if group == "decisions":
        claim.update(rationale=entry["rationale"], alternatives=entry["alternatives"])
    return claim


def checkpoint(machine, handoff, evidence: dict[str, str], check: dict[str, str]) -> str:
    """Store the handoff as task claims and checkpoint; `check` names the evidence its result rests on."""
    validate(handoff, evidence)
    task = _cli(machine, "task", "create", "--title", TITLE)["task"]
    task_id = task["id"]
    claims = [_claim(group, entry, evidence, task_id) for group in CLAIM_FIELDS for entry in handoff[group]]
    ids = _submit(machine, "capture", payload={"claims": claims})["ids"]
    checked = evidence[check["evidence"]]
    digest = _guest(machine, f"sha256sum {shlex.quote(checked)}").split()[0]
    state = {key: handoff[key] for key in (*CHECKPOINT_TEXT, *CHECKPOINT_LISTS)}
    state["decisions"] = ids[len(handoff["findings"]):]
    state["verification"] = [{"check": check["check"], "outcome": check["outcome"], "inputs": {"files": {checked: digest}}}]
    saved = _submit(
        machine, "task", "checkpoint", task_id, "--expected-revision", str(task["revision"]),
        "--checkpoint-stdin", payload=state,
    )
    assert saved["accepted"] and saved["durable"] and saved["task"]["id"] == task_id
    return task_id


def context(machine, task_id) -> dict:
    """Resume the task, then list, read and check the evidence of its claims."""
    resume = _cli(machine, "resume", "--max-bytes", READ_BYTES, task_id)
    search = _cli(machine, "search", "--task", task_id, "--view", "all", "--limit", "20", "--max-bytes", READ_BYTES)
    ids = [item["id"] for item in search["items"]]
    read = _cli(machine, "read", "--max-bytes", READ_BYTES, *ids)
    evidence = {claim: _cli(machine, "evidence", "--lines", "20", "--max-bytes", READ_BYTES, claim) for claim in ids}
    assert resume["task"]["id"] == task_id and all(item["task_id"] == task_id for item in search["items"])
    assert resume["complete"] and search["complete"] and read["complete"] and not read.get("missing")
    return {"resume": resume, "search": search, "read": read, "evidence": evidence}


def _responses(view):
    return [view["resume"], view["search"], view["read"], *view["evidence"].values()]


def _strings(value):
    if isinstance(value, str):
        yield value
    elif isinstance(value, dict):
        for item in value.values():
            yield from _strings(item)
    elif isinstance(value, list):
        for item in value:
            yield from _strings(item)


def _replace(value, index):
    if isinstance(value, str):
        return {"$t": index[value]} if value in index else value
    if isinstance(value, dict):
        return {key: _replace(item, index) for key, item in value.items()}
    if isinstance(value, list):
        return [_replace(item, index) for item in value]
    return value


def compact(view: dict) -> dict:
    """Write fields every response repeats once, and each repeated long string once."""
    first, *rest = _responses(view)
    shared = {key: value for key, value in first.items() if all(response.get(key, object()) == value for response in rest)}
    body = json.loads(json.dumps(view))
    for response in _responses(body):
        for key in shared:
            del response[key]
    seen = {}
    for text in _strings(body):
        if len(text.encode()) >= REPEATED_TEXT_BYTES:
            seen[text] = seen.get(text, 0) + 1
    texts = [text for text, count in seen.items() if count > 1]
    index = {text: position for position, text in enumerate(texts)}
    return {"format": LEGEND, "shared": shared, "texts": texts, **_replace(body, index)}


def _expand(value, texts):
    if isinstance(value, dict):
        if value.keys() == {"$t"}:
            return texts[value["$t"]]
        return {key: _expand(item, texts) for key, item in value.items()}
    if isinstance(value, list):
        return [_expand(item, texts) for item in value]
    return value


def expand(compacted: dict) -> dict:
    """Invert `compact`; the fixture uses it to prove that the compact view loses nothing."""
    body = {key: _expand(value, compacted["texts"]) for key, value in compacted.items() if key not in ("format", "shared", "texts")}
    for response in _responses(body):
        response.update(compacted["shared"])
    return body


def _encode(value):
    return json.dumps(value, ensure_ascii=False, separators=(",", ":"))


def views(machine, task_id) -> dict[str, str]:
    view = context(machine, task_id)
    return {"full": _encode(view), "compact": _encode(compact(view))}
