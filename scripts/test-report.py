"""Run the Go tests with live progress, package summaries and failure details."""

from __future__ import annotations

import json
import os
import queue
import re
import shutil
import subprocess
import sys
import threading
import time
from dataclasses import dataclass, field

GO_TEST = ["go", "test", "-tags", "libsqlite3", "-count=1", "-json"]
SPINNER = "⠋⠙⠹⠸⠼⠴⠦⠧⠇⠏"
SLOW_SECONDS = 1.0
REDRAW_SECONDS = 0.1
SKIP_MESSAGE = re.compile(r"^\S+\.go:\d+: (.*)$")


@dataclass
class Package:
    path: str
    summary: str
    started: float | None = None
    running: dict[str, float] = field(default_factory=dict)
    passed: list[str] = field(default_factory=list)
    failed: list[str] = field(default_factory=list)
    skipped: list[str] = field(default_factory=list)
    output: dict[str, list[str]] = field(default_factory=dict)
    durations: dict[str, float] = field(default_factory=dict)
    build_output: list[str] = field(default_factory=list)


class Style:
    def __init__(self, enabled: bool) -> None:
        self.enabled = enabled

    def paint(self, code: str, text: str) -> str:
        return f"\033[{code}m{text}\033[0m" if self.enabled else text

    def green(self, text: str) -> str:
        return self.paint("32", text)

    def red(self, text: str) -> str:
        return self.paint("31", text)

    def yellow(self, text: str) -> str:
        return self.paint("33", text)

    def dim(self, text: str) -> str:
        return self.paint("2", text)

    def bold(self, text: str) -> str:
        return self.paint("1", text)


def package_summaries(module_args: list[str]) -> dict[str, str]:
    """Map import paths to the first sentence of their package documentation."""
    listing = subprocess.run(
        ["go", "list", "-e", "-tags", "libsqlite3", "-f", "{{.ImportPath}}\t{{.Doc}}", *module_args],
        check=True,
        capture_output=True,
        text=True,
    )
    summaries = {}
    for line in listing.stdout.splitlines():
        path, _, doc = line.partition("\t")
        summaries[path] = doc
    return summaries


def short_name(path: str, module: str) -> str:
    return path.removeprefix(module + "/") if path != module else path


def top_level(test: str) -> str:
    return test.split("/", 1)[0]


def read_events(stream, events: queue.Queue) -> None:
    for line in stream:
        events.put(line)
    events.put(None)


class Report:
    def __init__(self, summaries: dict[str, str], module: str, style: Style, live: bool) -> None:
        self.packages = {path: Package(path, summary) for path, summary in summaries.items()}
        self.module = module
        self.style = style
        self.live = live
        self.begin = time.monotonic()
        self.status_shown = False

    def package(self, path: str) -> Package:
        return self.packages.setdefault(path, Package(path, ""))

    def handle(self, line: str) -> None:
        try:
            event = json.loads(line)
        except json.JSONDecodeError:
            self.print_line(line.rstrip("\n"))
            return
        action = event["Action"]
        if action in {"build-output", "build-fail"}:
            self.package(event["ImportPath"].split(" ", 1)[0]).build_output.append(event.get("Output", ""))
            return
        package = self.package(event["Package"])
        test = event.get("Test")
        if test is None:
            self.handle_package(package, action, event)
        else:
            self.handle_test(package, test, action, event)

    def handle_package(self, package: Package, action: str, event: dict) -> None:
        if action == "start":
            package.started = time.monotonic()
        elif action == "output":
            package.output.setdefault("", []).append(event["Output"])
        elif action in {"pass", "fail", "skip"}:
            self.finish_package(package, action, event.get("Elapsed", 0.0))

    def handle_test(self, package: Package, test: str, action: str, event: dict) -> None:
        name = top_level(test)
        if action == "output":
            package.output.setdefault(name, []).append(event["Output"])
            return
        if test != name:
            return
        if action == "run":
            package.running[name] = time.monotonic()
        elif action in {"pass", "fail", "skip"}:
            package.running.pop(name, None)
            package.durations[name] = event.get("Elapsed", 0.0)
            {"pass": package.passed, "fail": package.failed, "skip": package.skipped}[action].append(name)

    def finish_package(self, package: Package, action: str, elapsed: float) -> None:
        style = self.style
        name = short_name(package.path, self.module)
        tests = len(package.passed) + len(package.failed) + len(package.skipped)
        has_test_files = not any("[no test files]" in line for line in package.output.get("", []))
        if tests == 0 and action != "fail" and has_test_files:
            return
        if action == "fail":
            mark = style.red("✗")
        elif tests == 0:
            mark = style.dim("–")
        else:
            mark = style.green("✓")
        counts = f"{tests:3d} test{'s' if tests != 1 else ' '}" if tests else "no test files"
        timing = f"{elapsed:6.2f}s" if tests else ""
        self.print_line(
            f" {mark} {style.bold(name.ljust(self.name_width))} {counts:>13} {timing:>7}  {style.dim(package.summary)}",
            truncate=True,
        )
        for test in package.failed:
            self.print_block(style.red(f"     FAIL {test}"), package.output.get(test, []))
        if action == "fail" and not package.failed:
            self.print_block(style.red("     package failed"), package.build_output + package.output.get("", []))

    def print_block(self, title: str, lines: list[str]) -> None:
        self.print_line(title)
        for line in lines:
            self.print_line("       " + line.rstrip("\n"))

    @property
    def name_width(self) -> int:
        return max((len(short_name(path, self.module)) for path in self.packages), default=10)

    def print_line(self, text: str, truncate: bool = False) -> None:
        self.clear_status()
        print(self.fit(text) if truncate and self.live else text, flush=True)

    def fit(self, text: str) -> str:
        width = shutil.get_terminal_size().columns
        visible = 0
        result = []
        in_escape = False
        for char in text:
            result.append(char)
            if char == "\033":
                in_escape = True
            elif in_escape:
                in_escape = char != "m"
            else:
                visible += 1
                if visible >= width - 1:
                    result.append("…\033[0m" if self.style.enabled else "…")
                    break
        return "".join(result)

    def clear_status(self) -> None:
        if self.status_shown:
            sys.stdout.write("\r\033[K")
            self.status_shown = False

    def draw_status(self) -> None:
        if not self.live:
            return
        now = time.monotonic()
        spinner = SPINNER[int((now - self.begin) / REDRAW_SECONDS) % len(SPINNER)]
        finished = sum(len(p.passed) + len(p.failed) + len(p.skipped) for p in self.packages.values())
        waiting = sum(1 for p in self.packages.values() if p.started is None)
        running = [
            (now - since, short_name(p.path, self.module), test)
            for p in self.packages.values()
            for test, since in p.running.items()
        ]
        parts = [f"{spinner} {now - self.begin:5.1f}s", f"{finished} tests finished"]
        if waiting:
            parts.append(f"{waiting} packages compiling")
        if running:
            seconds, package, test = max(running)
            parts.append(f"running {package} › {test} ({seconds:.1f}s)")
        self.clear_status()
        sys.stdout.write(self.fit(self.style.dim(" · ".join(parts))))
        sys.stdout.flush()
        self.status_shown = True

    def print_summary(self, exit_code: int) -> None:
        style = self.style
        everything = [
            (p.durations.get(test, 0.0), short_name(p.path, self.module), test)
            for p in self.packages.values()
            for test in p.passed + p.failed
        ]
        slow = sorted((item for item in everything if item[0] >= SLOW_SECONDS), reverse=True)
        if slow:
            self.print_line("")
            self.print_line(style.bold(f" Slow tests (≥ {SLOW_SECONDS:g}s)"))
            for seconds, package, test in slow:
                self.print_line(f"   {seconds:6.2f}s  {package} › {test}")
        skipped = [(p, test) for p in self.packages.values() for test in p.skipped]
        if skipped:
            self.print_line("")
            self.print_line(style.bold(f" Skipped ({len(skipped)})"))
            for package, test in skipped:
                reason = skip_reason(package.output.get(test, []))
                self.print_line(f"   {test}  {style.dim(reason)}")
        failed = [(short_name(p.path, self.module), test) for p in self.packages.values() for test in p.failed]
        if failed:
            self.print_line("")
            self.print_line(style.bold(style.red(f" Failed ({len(failed)})")))
            for package, test in failed:
                self.print_line(f"   {package} › {test}")
        passed = sum(len(p.passed) for p in self.packages.values())
        verdict = style.green("✓ all tests passed") if exit_code == 0 else style.red(f"✗ go test exited with {exit_code}")
        self.print_line("")
        self.print_line(
            f" {verdict} · {passed} passed · {len(skipped)} skipped · {len(failed)} failed"
            f" · {time.monotonic() - self.begin:.1f}s"
        )


def skip_reason(lines: list[str]) -> str:
    """Return the message logged by t.Skip, without the file:line prefix."""
    for line in lines:
        match = SKIP_MESSAGE.match(line.strip())
        if match:
            return match.group(1)
    return ""


def main() -> int:
    go_args = sys.argv[1:]
    patterns = ["./..."]
    module = subprocess.run(["go", "list", "-m"], check=True, capture_output=True, text=True).stdout.strip()
    live = sys.stdout.isatty() and os.environ.get("TERM") != "dumb"
    style = Style(live and "NO_COLOR" not in os.environ)
    report = Report(package_summaries(patterns), module, style, live)
    command = [*GO_TEST, *go_args, *patterns]
    report.print_line(style.bold(f" {' '.join(command)}"))
    report.print_line(style.dim(" Go compiles one test binary per package, then runs the packages in parallel."))
    report.print_line("")
    process = subprocess.Popen(command, stdout=subprocess.PIPE, text=True)
    events: queue.Queue = queue.Queue()
    threading.Thread(target=read_events, args=(process.stdout, events), daemon=True).start()
    try:
        while True:
            try:
                line = events.get(timeout=REDRAW_SECONDS)
            except queue.Empty:
                report.draw_status()
                continue
            if line is None:
                break
            report.handle(line)
            report.draw_status()
        exit_code = process.wait()
    except KeyboardInterrupt:
        report.clear_status()
        process.wait()
        return 130
    report.print_summary(exit_code)
    return exit_code


if __name__ == "__main__":
    sys.exit(main())
