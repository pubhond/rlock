import fcntl
import json
import os
import re
import shutil
import sys
import tarfile
from pathlib import Path


def read(path):
    return json.loads(path.read_text())


def write(path, data):
    tmp = path.with_suffix(".new")
    with tmp.open("w") as f:
        json.dump(data, f)
        f.flush()
        os.fsync(f.fileno())
    tmp.replace(path)
    fd = os.open(path.parent, os.O_RDONLY)
    try:
        os.fsync(fd)
    finally:
        os.close(fd)


def untouched(root, batch, part):
    return (
        not (batch / "results" / part).exists()
        and not (root / "checkpoints" / batch.name / part).exists()
    )


def inventory(root):
    status = read(root / "status.json")
    batches = {}
    for batch in (root / "jobs").iterdir():
        if (batch / "results/done.json").exists() or (batch / "cancel").exists():
            continue
        job = read(batch / "job.json")
        waiting = [p for p in job["parts"] if untouched(root, batch, p)]
        batches[batch.name] = dict(job, waiting=waiting)
    return dict(status, batches=batches)


def matches(job, task):
    return (
        job["snapshot"] == task["snapshot"]
        and (job.get("movable") or task.get("legacy"))
        and task.get("command") in (None, " ".join(job.get("args", [])))
        and not job.get("resource")
    )


def release(root, batch, task):
    manifest = batch / "job.json"
    job = read(manifest)
    parts = set(task["parts"])
    if job.get("released") == task["token"]:
        return True
    if (batch / "cancel").exists():
        return False
    if not matches(job, task) or not parts or not parts < set(job["parts"]):
        return False
    if not all(untouched(root, batch, p) for p in parts):
        return False
    active = sum(
        sum(
            not (f.parent / "result.json").exists() for f in p.glob("results/*/started")
        )
        for p in (root / "jobs").iterdir()
        if not (p / "results/done.json").exists()
    )
    if read(root / "status.json")["running"] != active:
        return False
    job["parts"] = [p for p in job["parts"] if p not in parts]
    job["released"] = task["token"]
    write(manifest, job)
    return True


def receive(root, stage, batch, task):
    if (root / "incoming" / batch.name).exists():
        raise ValueError("batch submission in progress")
    if batch.exists():
        if not (batch / "results/done.json").exists():
            raise ValueError("destination batch is still active")
        if set(read(batch / "job.json")["parts"]).intersection(task["parts"]):
            raise ValueError("duplicate destination part")
    stage.mkdir()
    with tarfile.open(mode="r|gz", fileobj=sys.stdin.buffer) as archive:
        archive.extractall(stage, filter="data")
    job = read(stage / "job.json")
    if not matches(job, task) or not set(task["parts"]) <= set(job["parts"]):
        raise ValueError("manifest mismatch")
    if not (stage / "src").is_dir():
        raise ValueError("source tree missing")
    job.pop("released", None)
    job.update(parts=task["parts"], received=task["token"])
    write(stage / "job.json", job)
    (stage / "results").mkdir()


def activate(stage, batch, task):
    if not batch.exists():
        stage.rename(batch)
        return
    manifest = batch / "job.json"
    job = read(manifest)
    done = batch / "results/done.json"
    if job.get("received") == task["token"]:
        if stage.exists():
            done.unlink(missing_ok=True)
            shutil.rmtree(stage)
        return
    if not done.exists() or set(job["parts"]).intersection(task["parts"]):
        raise ValueError("conflicting destination")
    incoming = read(stage / "job.json")
    for name in ("src", "input"):
        if (stage / name).exists():
            (stage / name).rename(batch / name)
    incoming["parts"] = job["parts"] + task["parts"]
    write(manifest, incoming)
    done.unlink()
    shutil.rmtree(stage)


def command(root, action, task):
    if action != "inventory":
        for field in ("key", "token"):
            if not re.fullmatch("[0-9a-f]{24}", task[field]):
                raise ValueError("invalid transfer ID")
        batch = root / "jobs" / task["key"]
        stage = root / "incoming" / ("move-" + task["token"])
    if action == "receive":
        with (root / "transfer").open("a") as transfer:
            fcntl.flock(transfer, fcntl.LOCK_SH)
            if (root / "stopping").exists():
                raise ValueError("worker is stopping")
            receive(root, stage, batch, task)
            (root / "activity").touch()
            return True
    with (root / "lock").open("a") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        if (root / "stopping").exists():
            raise ValueError("worker is stopping")
        if action == "inventory":
            return inventory(root)
        if action == "discard":
            shutil.rmtree(stage, ignore_errors=True)
            return True
        (root / "activity").touch()
        if action == "release":
            return release(root, batch, task)
        if action == "activate":
            activate(stage, batch, task)
            return True
        raise ValueError(action)


if __name__ == "__main__":
    print(
        json.dumps(command(Path.home() / "queue", sys.argv[1], json.loads(sys.argv[2])))
    )
