"""Synchronize the package and CLI versions before Git writes the commit tree."""

import argparse
import os
import re
import subprocess
import sys
from pathlib import Path

FILES = {
    Path("flake.nix"): "version",
    Path("internal/contract/contract.go"): "ReleaseVersion",
}


def git(*args):
    return subprocess.check_output(["git", *args])


def version(path, data):
    key = FILES[path]
    pattern = rf'^[ \t]*{key}[ \t]*=[ \t]*"(\d+\.\d+\.\d+)";?[ \t]*$'
    matches = list(re.finditer(pattern.encode(), data, re.MULTILINE))
    if len(matches) != 1:
        sys.exit(f"Expected one {key} in {path}")
    match = matches[0]
    return tuple(map(int, match[1].split(b"."))), match.span(1)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--staged", action="store_true")
    parser.add_argument("level", choices=("minor", "patch"))
    args = parser.parse_args()
    edits = {}
    versions = set()
    for path in FILES:
        if path.is_symlink() or not path.is_file():
            sys.exit(f"Expected a regular file at {path}")
        data = git("show", f":{path}") if args.staged else path.read_bytes()
        number, span = version(path, data)
        versions.add(number)
        edits[path] = data, span
    if len(versions) != 1:
        sys.exit("Package and CLI versions differ. Reconcile them before bumping.")
    current = versions.pop()
    if args.staged:
        parent, _ = version(Path("flake.nix"), git("show", "HEAD:flake.nix"))
        if current > parent:
            return
        if current < parent:
            sys.exit("The staged version is older than HEAD.")
        if Path(os.environ.get("GIT_INDEX_FILE", "")).name.startswith("next-index-"):
            sys.exit("Stage changes with git add and commit without path arguments.")
        if not git("diff", "--cached", "--name-only", "HEAD"):
            return
        if git("diff", "--name-only", "--", *FILES):
            sys.exit("Stage or set aside unstaged changes in the version files before bumping.")
        for path, (data, _) in edits.items():
            if path.read_bytes() != data:
                sys.exit(f"Unstaged changes in {path}. Stage or set them aside before bumping.")
    major, minor, patch = current
    target = f"{major}.{minor + 1}.0" if args.level == "minor" else f"{major}.{minor}.{patch + 1}"
    for path, (data, (start, end)) in edits.items():
        path.write_bytes(data[:start] + target.encode() + data[end:])
    if args.staged:
        git("add", "--", *FILES)
    print(target)


if __name__ == "__main__":
    main()
