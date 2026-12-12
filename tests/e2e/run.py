"""Run the optional NixOS test VM outside the Nix build sandbox."""

import argparse
import json
import os
from pathlib import Path
import secrets
import subprocess
import tempfile


HERE = Path(__file__).resolve().parent
MODELS = ("claude-haiku-5-5", "gpt-6-luna")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--driver", required=True, type=Path, help="module-vm.driver/bin/nixos-test-driver")
    parser.add_argument("--output", required=True, type=Path, help="new results directory outside the checkout")
    parser.add_argument("--seed", default=secrets.token_hex(8))
    parser.add_argument("--live", action="store_true", help="call both providers after the fixture checks")
    parser.add_argument("--model", choices=MODELS, help="with --live, run just one model")
    parser.add_argument("--author", choices=MODELS, help="first shift model with --live and --model")
    parser.add_argument("--rotation", type=int, default=0, help="rotate the three live conditions by this offset")
    args = parser.parse_args()
    if args.author and not (args.live and args.model):
        parser.error("--author needs --live and an explicit recipient via --model")
    if args.rotation and not args.live:
        parser.error("--rotation requires --live")
    if args.model and not args.live:
        parser.error("--model requires --live")
    output = args.output.resolve()
    if output.is_relative_to(HERE.parents[1]):
        parser.error("keep results outside the checkout")
    output.mkdir(mode=0o700, parents=True, exist_ok=False)
    driver = args.driver.resolve(strict=True)
    trials = ["fixture"]
    if args.live:
        trials.extend([args.model] if args.model else MODELS)
    failed = False
    for trial in trials:
        report = output / (trial + ".json")
        with tempfile.TemporaryDirectory(prefix="ich-e2e-") as temp:
            entry = Path(temp, "trial.py")
            entry.write_text(f"import sys\nsys.path.insert(0, {str(HERE)!r})\nfrom handoff import run\nrun(machine, {trial!r}, {str(report)!r}, author={args.author!r}, rotation={args.rotation!r})\n")
            env = dict(os.environ, XDG_RUNTIME_DIR=temp, TMPDIR=temp, ICHNORA_E2E_SEED=args.seed, PYTHONDONTWRITEBYTECODE="1")
            logpath = output / (trial + ".log")
            print(f"Starting {trial}: {logpath}", flush=True)
            with logpath.open("w") as log:
                proc = subprocess.run([driver, "--test-script", entry, "--no-interactive", "-o", temp], cwd=temp, env=env, stdout=log, stderr=subprocess.STDOUT)
        if proc.returncode or not report.is_file():
            raise SystemExit(f"VM/fixture failed ({proc.returncode}): {logpath}")
        result = json.loads(report.read_text())
        print(json.dumps(result), flush=True)
        failed |= result["status"] == "provider_error"
    raise SystemExit(int(failed))


if __name__ == "__main__":
    main()
