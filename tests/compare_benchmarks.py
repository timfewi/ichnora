"""Compare synthetic CLI benchmarks on the same runner and Go toolchain."""

import re
import statistics
import subprocess
import sys


def measure(directory):
    output = subprocess.check_output(
        [
            "go", "test", "-tags=libsqlite3", "-run=^$",
            "-bench=^BenchmarkSynthetic(Search|Resume)$", "-count=5", "./cmd/ichnora",
        ],
        cwd=directory,
        text=True,
    )
    print(output)
    medians = {}
    for name in ("Search", "Resume"):
        samples = re.findall(
            rf"^BenchmarkSynthetic{name}(?:-\d+)?\s+\d+\s+([\d.]+)\s+ns/op",
            output,
            re.MULTILINE,
        )
        if len(samples) != 5:
            raise ValueError(f"Expected five {name} measurements in {directory}")
        medians[name] = statistics.median(map(float, samples))
    return medians


def compare(previous, current):
    failed = False
    for name, baseline in previous.items():
        change = current[name] / baseline - 1
        print(f"{name} median: {baseline:.0f} -> {current[name]:.0f} ns/op ({change:+.1%})")
        failed |= current[name] > baseline * 1.25
    if failed:
        sys.exit("Median latency increased by more than 25%. Repeat to check runner noise.")


if __name__ == "__main__":
    compare(measure(sys.argv[1]), measure("."))
