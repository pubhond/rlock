import fcntl
import hashlib
import json
import os
import re
import secrets
import shlex
import subprocess
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from move import read, write


def remote(peer, action, task, stream=None):
    script = Path(__file__).with_name("move.py").read_text()
    args = shlex.join(["python3", "-I", "-B", "-c", script, action, json.dumps(task)])
    data = subprocess.check_output(peer["ssh"] + [args], stdin=stream, timeout=360)
    return json.loads(data)


def stage(src, dst, task):
    path = "queue/jobs/" + task["key"]
    cmd = f'cd {path} && set -- job.json src && if test -d input; then set -- "$@" input; fi && tar -czf - "$@"'
    with subprocess.Popen(src["ssh"] + [cmd], stdout=subprocess.PIPE) as sender:
        try:
            remote(dst, "receive", task, sender.stdout)
        finally:
            sender.stdout.close()
        if sender.wait():
            raise RuntimeError("incomplete snapshot")


def reroute(route, task):
    parts = task["parts"]
    src, dst = task["src"], task["dst"]
    if set(parts) <= set(route.get(dst, [])) and not set(parts).intersection(
        route[src]
    ):
        return route
    if not set(parts) < set(route[src]) or set(parts).intersection(route.get(dst, [])):
        raise ValueError("route no longer matches transfer")
    result = dict(route)
    result[src] = [p for p in route[src] if p not in parts]
    result[dst] = route.get(dst, []) + parts
    return result


def finish(peers, journal):
    task = read(journal)
    src, dst = peers[task["src"]], peers[task["dst"]]
    path = journal.with_suffix(".json")
    route = read(path) if path.exists() else task["route"]
    updated = reroute(route, task)
    if not remote(src, "release", task):
        remote(dst, "discard", task)
        journal.unlink()
        return
    write(path, updated)
    remote(dst, "activate", task)
    journal.unlink()
    print(task["key"], task["src"], "->", task["dst"], len(task["parts"]), flush=True)


def submitted(records, key, job):
    try:
        record = read(records / (key + ".json"))
    except FileNotFoundError:
        return None
    if (
        job["snapshot"] != hashlib.sha256(record["root"].encode()).hexdigest()[:24]
        or " ".join(job["args"]) != record["command"]
        or not set(job["parts"]) <= set(record["parts"])
    ):
        return None
    return record


def plan(states, peers, settings, routes):
    for dst, target in sorted(states.items(), key=lambda item: item[1]["queued"]):
        for src, source in sorted(states.items(), key=lambda item: -item[1]["queued"]):
            gap = source["queued"] - target["queued"]
            if src == dst or gap < 2:
                continue
            batches = sorted(
                source["batches"].items(), key=lambda item: item[1]["queued"]
            )
            for key, job in batches:
                if not re.fullmatch("[a-f0-9]{24}", key) or key in target["batches"]:
                    continue
                legacy = key in settings.get("legacy", [])
                if not (job.get("movable") or legacy) or job.get("resource"):
                    continue
                record = submitted(routes.parent.parent / "batches", key, job)
                if not (record or legacy):
                    continue
                if any(
                    job["snapshot"] not in (peers[n]["projects"] or [])
                    for n in [src, dst]
                ):
                    continue
                cpu, ram = job.get("cores") or 2, job.get("memory_mb") or 3072
                memory = target["memory_mb"]
                capacity = min(
                    target["slots"],
                    target["cores"] // cpu,
                    (memory - max(1024, memory // 16)) // ram,
                )
                if capacity < 1:
                    continue
                if target["queued"] and gap <= capacity:
                    continue
                count = min(
                    gap // 2, len(job["waiting"]), len(job["parts"]) - 1, capacity * 2
                )
                if count < 1 or (routes / (key + ".collect")).exists():
                    continue
                path = routes / (key + ".json")
                route = read(path) if path.exists() else {"a": job["parts"]}
                if set(route.get(src, [])) != set(job["parts"]):
                    continue
                parts = job["waiting"][-count:]
                if any(
                    not re.fullmatch(r"[a-zA-Z0-9][a-zA-Z0-9_-]{0,63}", p)
                    for p in parts
                ):
                    continue
                return {
                    "key": key,
                    "src": src,
                    "dst": dst,
                    "token": secrets.token_hex(12),
                    "parts": parts,
                    "snapshot": job["snapshot"],
                    "legacy": legacy,
                    "command": record and record["command"],
                    "route": route,
                }
    return None


def balance(peers, path):
    settings = read(path)
    routes = path.parent / "routes"
    routes.mkdir(exist_ok=True, mode=0o700)
    with (routes / "balance.lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX | fcntl.LOCK_NB)
        for journal in routes.glob("*.moving"):
            task = read(journal)
            if not {task["src"], task["dst"]} <= peers.keys():
                raise RuntimeError("waiting for both workers to recover transfer")
            finish(peers, journal)
        if settings.get("enabled") is not True or len(peers) < 2:
            return
        states = {name: remote(peer, "inventory", {}) for name, peer in peers.items()}
        task = plan(states, peers, settings, routes)
        if not task:
            return
        src, dst = peers[task["src"]], peers[task["dst"]]
        journal = routes / (task["key"] + ".moving")
        reroute(task["route"], task)
        try:
            stage(src, dst, task)
        except Exception:
            remote(dst, "discard", task)
            raise
        write(journal, task)
        if journal.with_suffix(".collect").exists():
            remote(dst, "discard", task)
            journal.unlink()
            return
        finish(peers, journal)


if __name__ == "__main__":
    os.umask(0o077)
    balance(json.load(sys.stdin), Path(sys.argv[1]))
