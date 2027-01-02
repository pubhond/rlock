#!/usr/bin/env python3
import json
import sys
import time
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from world import terminate, world

words = sys.argv[1:]
host = next(i for i, word in enumerate(words) if word.startswith("rlock@"))
command = " ".join(words[host + 1 :])
said = "" if "status" in command or "cat " in command else sys.stdin.read()
command = (
    command.removeprefix("/usr/local/bin/rlock-worker ")
    .removeprefix("python3 -I -B - ")
    .removeprefix("sudo -n /usr/local/sbin/")
)

nap = 0
with world() as state:
    state["log"].append("ssh " + command)
    running = [
        key for key, vm in state["instances"].items() if vm["State"]["Name"] == "running"
    ]
    if not running or words[host] != "rlock@192.0.2.1" or state.get("unreachable"):
        sys.exit(255)
    if text := state["fail"].get("ssh " + command.split()[0]):
        print(text, file=sys.stderr)
        sys.exit(3 if text.startswith("refused") else 1)
    jobs = state["jobs"]
    action, *rest = command.split()
    if action in state.get("hang", []):
        nap = 60
    elif action in state.get("say", {}):
        print(state["say"][action])
    elif action == "python3":
        print(json.dumps(state["status"]))
    elif action == "submit":
        jobs[rest[0]] = {"code": state.get("test_code", 0), "sent": json.loads(said)}
        if state.get("lose_answer"):
            sys.exit(255)
    elif action == "follow":
        if steps := state.get("follow"):
            step = steps.pop(0) if len(steps) > 1 else steps[0]
            print(step["text"], end="", flush=True)
            nap = step.get("sleep", 0)
            if step.get("terminate"):
                terminate(state, running[0])
            if step.get("exit"):
                sys.exit(step["exit"])
        else:
            print("output of the job")
    elif action == "status":
        print(json.dumps(state["status"]))
    elif action == "tools":
        print("\n".join(state.get("tools", [])))
    elif action == "withdraw":
        if rest[0] in jobs:
            jobs[rest[0]]["withdrawn"] = True
        print(json.dumps({"held": rest[0] in jobs}))
    elif action == "cat":
        print(json.dumps({"code": jobs[rest[0].split("/")[2]]["code"]}))
    elif action == "drain":
        busy = [key for key, job in jobs.items() if job["code"] is None]
        if busy and rest != ["force"] and not state.get("draining"):
            print(f"the worker has {len(busy)} unfinished job(s)", file=sys.stderr)
            sys.exit(3)
        state["draining"] = True
        for key in busy:
            jobs[key]["code"] = 130
        print(
            json.dumps(
                {"batches": [k for k in jobs if k not in busy], "cancelled": busy}
            )
        )
    elif action == "scrub":
        jobs.clear()
    elif action == "sh":
        state["script"] = said
    elif action == "poweroff":
        terminate(state, running[0])
    elif action not in ("begin", "rlock-seal"):
        sys.exit(2)
time.sleep(nap)
