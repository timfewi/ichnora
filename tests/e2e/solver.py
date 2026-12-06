"""One host CLI invocation per benchmark decision. Never persist provider output."""

import json
import os
import subprocess
import tempfile
from pathlib import Path


CLAUDE = "claude-haiku-5-5"
LUNA = "gpt-6-luna"
SYSTEM = "Answer the supplied task with one JSON object. No commentary or Markdown."


class ProviderError(RuntimeError):
    """The provider did not produce an attributable completion."""


class InvalidDecision(ValueError):
    def __init__(self, usage):
        super().__init__("Model answer was not a JSON object")
        self.usage = usage


def _environment(keys):
    common = "PATH HOME LANG SSL_CERT_FILE NIX_SSL_CERT_FILE XDG_CONFIG_HOME XDG_DATA_HOME"
    return {key: os.environ[key] for key in (common + " " + keys).split() if key in os.environ}


def _failure_category(output):
    messages = (
        ("CLI argument/configuration", ("unknown option", "unexpected argument", "config profile", "error loading config", "invalid value", "unknown feature", "cannot be used with", "requires a value")),
        ("quota/rate limit", ("rate limit", "rate_limit", "quota", "usage limit", "credit balance", "429")),
        ("model unavailable", ("model_not_found", "model not found", "model is not supported", "issue with the selected model", "does not exist or you do not have access")),
        ("authentication", ("401", "unauthorized", "invalid api key", "authentication", "not logged in", "please run /login", "refresh token")),
        ("permission denied", ("403", "forbidden", "permission denied", "operation not permitted")),
        ("connection failure", ("connection refused", "connection error", "timed out", "unable to connect", "error sending request", "certificate")),
    )
    message = output.lower()
    return next((name for name, markers in messages if any(m in message for m in markers)), "unclassified CLI error")


def _invoke(command, prompt, cwd, env):
    try:
        result = subprocess.run(command, cwd=cwd, input=prompt, env=env, text=True,
                                capture_output=True, timeout=180, check=False)
    except (OSError, subprocess.TimeoutExpired) as exc:
        raise ProviderError(f"Solver could not run ({type(exc).__name__})") from exc
    if result.returncode:
        category = _failure_category(result.stderr + "\n" + result.stdout)
        raise ProviderError(f"Solver failed (exit {result.returncode}): {category}")
    return result.stdout


def _tokens(usage, key, *, optional=False):
    value = usage.get(key, 0 if optional else None)
    if type(value) is not int or value < 0:
        raise ProviderError(f"Missing or invalid provider usage: {key}")
    return value


def _claude(prompt, cwd):
    env = _environment("CLAUDE_CONFIG_DIR ANTHROPIC_API_KEY CLAUDE_CODE_OAUTH_TOKEN")
    env["CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC"] = "1"
    env["CLAUDE_CODE_MAX_RETRIES"] = "0"
    command = ["claude", "--print", "--safe-mode", "--restricted", "--permission-mode", "dontAsk", "--tools", "",
               "--disallowedTools", "mcp__*", "--disable-slash-commands", "--no-session-persistence",
               "--no-chrome", "--prompt-suggestions", "false", "--model", CLAUDE,
               "--system-prompt", SYSTEM, "--verbose", "--output-format", "stream-json"]
    output = _invoke(command, prompt, cwd, env)
    initialized = False
    assistant = False
    event = None
    for line in output.splitlines():
        item = json.loads(line)
        kind = item["type"]
        if kind == "system" and item.get("subtype") == "init":
            if initialized or item.get("tools") != [] or item.get("model") != CLAUDE:
                raise ProviderError("Claude initialization did not attest empty tools and requested model")
            initialized = True
        elif kind == "assistant" and initialized and event is None:
            message = item["message"]
            if message.get("model") != CLAUDE or item.get("parent_tool_use_id") is not None:
                raise ProviderError("Claude returned an unexpected model or tool response")
            if any(block["type"] not in ("text", "thinking", "redacted_thinking") for block in message["content"]):
                raise ProviderError("Claude attempted a tool or returned unsupported content")
            assistant = True
        elif kind == "result" and assistant and event is None and item.get("num_turns") == 1:
            event = item
        elif kind != "rate_limit_event":
            raise ProviderError("Unexpected Claude event; cannot certify a single clean turn")
    if event is None:
        raise ProviderError("Claude did not report a single complete turn")
    if event.get("subtype") != "success" or event.get("is_error") is not False:
        raise ProviderError("Claude did not return a successful result")
    if set(event["modelUsage"]) != {CLAUDE}:
        raise ProviderError("Claude did not report the exact requested model")
    raw = event["usage"]
    read = _tokens(raw, "cache_read_input_tokens", optional=True)
    write = _tokens(raw, "cache_creation_input_tokens", optional=True)
    return event["result"], {"input_tokens": _tokens(raw, "input_tokens") + read + write,
                             "output_tokens": _tokens(raw, "output_tokens"),
                             "cache_read_input_tokens": read, "cache_creation_input_tokens": write}


def _luna(prompt, cwd):
    instructions = cwd / "instructions.txt"
    instructions.write_text(SYSTEM)
    command = ["codex", "--no-daemon", "exec", "--ephemeral", "--ignore-user-config",
               "--ignore-rules", "--sandbox", "read-only", "--skip-git-repo-check",
               "-c", 'model_provider="openai"', "-c", 'web_search="disabled"',
               "-c", "project_doc_max_bytes=0", "-c", "skills.include_instructions=false",
               "-c", f"model_instructions_file={json.dumps(str(instructions))}",
               "-c", "suppress_unstable_features_warning=true", "--enable", "skip_host_skill_discovery"]
    disabled = ("shell_tool", "unified_exec", "hooks", "memories", "plugins", "apps",
                "default_mode_request_user_input", "browser_use", "computer_use", "view_image",
                "image_generation", "multi_agent", "multi_agent_v2", "code_mode", "skill_search")
    for feature in disabled:
        command.extend(("--disable", feature))
    command.extend(("-m", LUNA, "--json", "-"))
    output = _invoke(command, prompt, cwd, _environment("CODEX_HOME"))
    answers = []
    completions = []
    for line in output.splitlines():
        event = json.loads(line)
        kind = event["type"]
        if kind in ("thread.started", "turn.started"):
            continue
        if kind == "turn.completed":
            completions.append(event["usage"])
            continue
        if kind not in ("item.started", "item.updated", "item.completed"):
            raise ProviderError("Unexpected Codex event; cannot certify a clean completion")
        item = event["item"]
        if item["type"] not in ("reasoning", "agent_message"):
            raise ProviderError("Codex returned an error or attempted a native tool")
        if kind == "item.completed" and item["type"] == "agent_message":
            answers.append(item["text"])
    if len(answers) != 1 or len(completions) != 1:
        raise ProviderError("Expected exactly one completed Codex answer")
    raw = completions[0]
    return answers[0], {"input_tokens": _tokens(raw, "input_tokens"),
                        "output_tokens": _tokens(raw, "output_tokens"),
                        "cache_read_input_tokens": _tokens(raw, "cached_input_tokens", optional=True)}


def solve(model: str, prompt: str) -> tuple[dict, dict]:
    """Return a JSON object and tokens (input includes cached input) or fail closed."""
    adapters = {CLAUDE: _claude, LUNA: _luna}
    if model not in adapters:
        raise ProviderError("Unsupported model")
    with tempfile.TemporaryDirectory(prefix="ichnora-solver-", dir="/tmp") as work:
        try:
            text, usage = adapters[model](prompt, Path(work))
        except (json.JSONDecodeError, KeyError, TypeError, AttributeError) as exc:
            raise ProviderError("Malformed provider completion metadata") from exc
    try:
        decision = json.loads(text)
    except (ValueError, TypeError) as exc:
        raise InvalidDecision(usage) from exc
    if not isinstance(decision, dict):
        raise InvalidDecision(usage)
    return decision, usage
