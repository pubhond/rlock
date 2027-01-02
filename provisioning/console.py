import json
import os
import re
import shlex
import sys
import time
from pathlib import Path

CONTROL = re.compile(r"(\x1b\[[0-9;:]*m)|\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)?|.)?|[\x00-\x08\x0b-\x1f\x7f-\x9f]")
RESET = "\x1b[0m"


def display(label, message):
    for line in message.splitlines():
        safe = CONTROL.sub(lambda code: code[1] or "", line)
        if "\x1b" in safe:
            safe += RESET
        print(time.strftime("%H:%M:%S"), label, safe, flush=True)


def follow(job, offset):
    request = json.loads((job / "request").read_bytes())
    project = request["Project"]
    if request.get("Worktree"):
        project += "/" + request["Worktree"]
    label = f"[{project} {job.name[:8]}]"
    if offset is None:
        display(label, "Submitted  " + shlex.join([request["Display"]] if request.get("Display") else request["Args"]))
        offset = 0
    complete = (job / "result").is_file()
    with (job / "log").open("rb") as log:
        log.seek(offset)
        for line in log:
            if not complete and not line.endswith(b"\n"):
                break
            display(label, line.decode(errors="replace"))
            offset += len(line)
    if complete:
        result = json.loads((job / "result").read_bytes())
        display(label, f'{result["outcome"].upper()}  exit {result["exit_code"]}  waited {result["wait_ms"]/1000:.1f}s  ran {result["run_ms"]/1000:.1f}s')
        return -1
    return offset


def monitor(root, messages):
    root.mkdir(parents=True, exist_ok=True)
    offsets = {job: -1 for job in root.iterdir() if (job / "result").is_file()}
    for message in messages:
        display("[rlock]", message)
    display("[rlock]", "Watching test jobs on the PC. Jobs go on when you close this window.")
    while True:
        jobs = set(root.iterdir())
        for job in offsets.keys() - jobs:
            del offsets[job]
        for job in jobs:
            if offsets.get(job) == -1 or not (job / "log").is_file():
                continue
            try:
                offsets[job] = follow(job, offsets.get(job))
            except (OSError, ValueError, KeyError, TypeError):
                continue
        time.sleep(0.1 if jobs else 0.25)


if __name__ == "__main__":
    monitor(Path.home() / ".cache/rlock/jobs", sys.argv[1:])
