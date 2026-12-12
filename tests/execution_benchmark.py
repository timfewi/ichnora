"""Offline Linux comparison. Arguments are baseline, Juggler and integrated binaries."""
import argparse
from contextlib import ExitStack
import hashlib
import json
import math
import os
from pathlib import Path
import resource
import statistics
import subprocess
import tempfile
import time


def median_ms(fn):
    samples = []
    for _ in range(9):
        start = time.perf_counter_ns()
        fn()
        samples.append((time.perf_counter_ns() - start) / 1e6)
    return statistics.median(samples)


def cpu_seconds(service):
    children = resource.getrusage(resource.RUSAGE_CHILDREN)
    total = children.ru_utime + children.ru_stime
    if service:
        # Only the temporary service's own user and kernel CPU ticks.
        fields = Path(f"/proc/{service.pid}/stat").read_text().rsplit(") ", 1)[1].split()
        total += (int(fields[11]) + int(fields[12])) / os.sysconf("SC_CLK_TCK")
    return total


def wait_cost(mode, binary, opts, cli, service):
    jug = mode == "juggler"
    if jug:
        cli("tree", "src", "src")
    else:
        task = json.loads(cli("task", "create", "--title", "Unrelated"))["result"]["task"]["id"]
        cli("watch", "src", "src", "--tree")
    child = subprocess.Popen([binary, "run", "worker", "--on", "src", "--", "sh", "-c", "read line"],
                             stdin=subprocess.PIPE, **opts)
    try:
        for _ in range(100):
            if jug:
                res = json.loads(cli("snapshot"))
                if any(j["name"] == "worker" and j["status"] == "running" for j in res["items"]):
                    wait = [binary, "wait", res["cursor"], "--job", "worker"]
                    break
            else:
                jobs = json.loads(cli("jobs", "--running"))["result"]["jobs"]
                if jobs:
                    wait = [binary, "wait", "--id", jobs[0]["id"]]
                    break
            time.sleep(.025)
        else:
            raise RuntimeError("no running worker")

        unrelated = None if jug else median_ms(lambda: cli("resume", task))
        measurements = []
        for count in (1, 4, 1):
            start = time.monotonic()
            before = cpu_seconds(service)
            with ExitStack() as stack:
                workers = [stack.enter_context(subprocess.Popen(
                    [*wait, "--timeout", "3"], stdout=subprocess.PIPE, **opts)) for _ in range(count)]
                for worker in workers:
                    data = json.loads(worker.communicate(timeout=10)[0])
                    if worker.returncode or not (data if jug else data["result"]).get("timed_out"):
                        raise RuntimeError("wait did not time out")
            cpu = cpu_seconds(service) - before
            wall = time.monotonic() - start
            measurements.append(dict(clients=count, wall_seconds=wall, cpu_seconds=cpu,
                                     percent_of_one_core=100 * cpu / wall))

        # Complete between the second and third idle polls. Include the
        # wrapper's final observation, commit and the reader's response.
        with subprocess.Popen([*wait, "--timeout", "8"], stdout=subprocess.PIPE, **opts) as reader:
            time.sleep(1.1)
            start = time.monotonic()
            child.stdin.write(b"finish\n")
            child.stdin.close()
            data = json.loads(reader.communicate(timeout=10)[0])
            wake = (time.monotonic() - start) * 1000
            status = data["job"]["status"] if jug else data["result"]["jobs"][0]["state"]
            if status != "passed" or reader.returncode or child.wait(timeout=10):
                raise RuntimeError("completion was lost")
        return dict(mode=mode, files=1024, idle_wait=measurements, completion_to_read_ms=wake,
                    unrelated_task_resume_ms=unrelated)
    finally:
        if not child.stdin.closed:
            child.stdin.close()
        if child.poll() is None:
            child.kill()
        child.wait(timeout=10)


def measure(root, mode, binary, waiting=False):
    jug = mode == "juggler"
    old = mode == "baseline"
    repo = root / "code" / "repo"
    state = root / "state"
    source = repo / "src"
    source.mkdir(parents=True)
    (repo / ".git").mkdir()
    (repo / ".git/HEAD").write_text("a" * 40 + "\n")
    files = 1024 if waiting else 32
    payload = b"package src\n" + b"// synthetic\n" * 4096
    size = len(payload) * 32
    for n in range(files):
        width = size // files + (n < size % files)
        (source / f"part{n}.go").write_bytes(payload[:width])
    target = source / "part0.go"
    original = target.read_bytes()
    sock = state / "run/a"
    config = root / "config.json"
    config.write_text(json.dumps(dict(workspace_roots=[str(repo.parent)],
                                      state_dir=str(state), agent_socket=str(sock),
                                      admin_socket=str(state / "run/b"))))
    opts = dict(cwd=repo, env=dict(PATH=os.environ["PATH"], HOME=str(root),
                                   XDG_STATE_HOME=str(state), ICHNORA_CONFIG=str(config),
                                   ICHNORA_SOCKET=str(sock)))
    service = None

    def start():
        nonlocal service
        if not jug:
            service = subprocess.Popen([binary, "serve"], **opts)
            for _ in range(200):
                if sock.exists():
                    return
                time.sleep(.025)
            raise RuntimeError("no temporary socket")

    def stop():
        if service and service.poll() is None:
            service.terminate()
            service.wait(timeout=10)

    calls = 0

    def cli(*args, data=None):
        nonlocal calls
        calls += 1
        return subprocess.check_output([binary, *args], input=data, timeout=30, **opts)

    def database_bytes():
        return sum(f.stat().st_size for f in state.rglob("*")
                   if f.is_file() and f.suffix in (".sqlite3", ".db"))

    try:
        start()
        if waiting:
            return wait_cost(mode, binary, opts, cli, service)
        task = None
        if jug:
            cli("pin", "goal", "Review parser")
            cli("record", "next", "Ship")
            cli("pin", "rule", "Keep API")
        else:
            task = json.loads(cli("task", "create", "--title", "Review parser",
                                  "--checkpoint-stdin", data=b'{"constraints":["Keep API"],"next_action":"Ship"}'))["result"]["task"]["id"]
        stop()
        before = database_bytes()
        start()
        context = ["snapshot"] if jug else ["resume", task]

        def read():
            return cli(*context)

        empty = median_ms(read)
        bare = median_ms(lambda: subprocess.check_call(["true"], **opts))
        rev = 1

        def run():
            nonlocal rev
            if old:
                files = {str(f.relative_to(repo)): hashlib.sha256(f.read_bytes()).hexdigest()
                         for f in sorted(source.iterdir())}
                subprocess.check_call(["true"], **opts)
                cp = dict(verification=[dict(check="test", outcome="passed", inputs=dict(files=files))])
                cli("task", "checkpoint", task, "--expected-revision", str(rev),
                    "--checkpoint-stdin", data=json.dumps(cp).encode())
                rev += 1
            else:
                cli("run", "test", *link, "--", "true")

        if not old:
            if jug:
                cli("tree", "src", "src")
            else:
                cli("watch", "src", "src", "--tree")
            link = ["--on", "src"] if jug else ["--task", task]
        tracking = median_ms(run) - bare
        latency = median_ms(read)
        start_calls = calls
        context_bytes = len(read().rstrip())
        handoff_calls = calls - start_calls
        brief_bytes = None if old or jug else len(cli("context", "--task", task).rstrip())

        def current():
            response = json.loads(read())
            if jug:
                return next(x for x in response["items"] if x["name"] == "test")["status"] == "passed"
            lines = response["result"]["lines"]
            return any(x["section"] in ("check", "execution") and
                       x.get("state") in ("applicable", "current") and
                       x.get("outcome") == "passed" for x in lines)

        # The oracle requires a rerun after ANY change, even a hidden ABA.
        seen = {"clean": current()}
        target.write_bytes(b"edited")
        seen["edit"] = current()
        target.write_bytes(original)
        seen["observed_revert"] = current()
        run()
        extra = source / "extra.go"
        extra.write_text("package src\n")
        seen["added"] = current()
        extra.unlink()
        run()
        target.write_bytes(b"edited")
        target.write_bytes(original)
        seen["unseen_revert"] = current()
        stop()
        after = database_bytes()
        recovery = None
        if not old:
            start()

            def observed(status):
                response = json.loads(read())
                if jug:
                    return any(item["name"] == "lost" and item["status"] == status
                               for item in response["items"])
                return any(line["section"] == "execution" and line.get("outcome") == status
                           for line in response["result"]["lines"])

            child = subprocess.Popen([binary, "run", "lost", *link, "--", "sh", "-c", "read line"],
                                     stdin=subprocess.PIPE, **opts)
            try:
                for _ in range(100):
                    if observed("running"):
                        break
                    time.sleep(.05)
                else:
                    raise RuntimeError("missing running job")
            finally:
                child.kill()
                child.wait()
                child.stdin.close()
            begin = time.monotonic()
            while not observed("interrupted"):
                if time.monotonic() - begin > 55:
                    raise RuntimeError("lost wrapper")
                time.sleep(.25)
            recovery = time.monotonic() - begin
        return dict(mode=mode, context_bytes=context_bytes, estimated_tokens=math.ceil(context_bytes / 4),
                    handoff_calls=handoff_calls, accepted_current=seen,
                    accuracy=sum(v == (k == "clean") for k, v in seen.items()) / len(seen),
                    stale_accepted=[k for k, v in seen.items() if k != "clean" and v],
                    compact_context_bytes=brief_bytes, db_before=before, db_after=after,
                    db_growth=after - before, tracking_ms=tracking, latency_ms=latency,
                    observed_handoff_minus_empty_ms=latency - empty, recovery_seconds=recovery)
    finally:
        stop()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    for name in ("baseline", "juggler", "integrated"):
        parser.add_argument(name, type=Path)
    parser.add_argument("--previous", type=Path, help="optional previous execution-enabled Ichnora")
    parser.add_argument("--wait", action="store_true", help="also measure concurrent waits on a 1024-file tree")
    args = parser.parse_args()
    for waiting in ([False, True] if args.wait else [False]):
        for mode in ("baseline", "juggler", "previous", "integrated"):
            binary = getattr(args, mode)
            if binary is None or waiting and mode == "baseline":
                continue
            with tempfile.TemporaryDirectory() as tmp:
                result = measure(Path(tmp), mode, str(binary.resolve(strict=True)), waiting)
                print(json.dumps(result), flush=True)
