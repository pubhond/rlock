import contextlib
import fcntl
import json
import os
from pathlib import Path

HOME = Path(os.environ["FAKE_AWS"])


@contextlib.contextmanager
def world():
    with (HOME / "world.lock").open("a") as guard:
        fcntl.flock(guard, fcntl.LOCK_EX)
        path = HOME / "world.json"
        state = json.loads(path.read_text())
        for kind in ("instances", "volumes", "groups", "snapshots", "requests"):
            state.setdefault(kind, {})
        for kind in ("fail", "jobs", "status"):
            state[kind] = state.get(kind) or {}
        state.setdefault("log", [])
        try:
            yield state
        finally:
            path.write_text(json.dumps(state, indent=1))


def terminate(state, key):
    vm = state["instances"][key]
    vm["State"]["Name"] = "terminated"
    for name, disk in list(state["volumes"].items()):
        if disk.get("attached") == key and disk.get("ends", True):
            del state["volumes"][name]
    for request in state["requests"].values():
        if request.get("InstanceId") == key:
            request["State"] = "closed"
