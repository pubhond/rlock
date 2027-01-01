#!/usr/bin/env python3
import hashlib
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path


def digest(data):
    return hashlib.sha256(data).hexdigest()


def launch(args):
    tools = Path(__file__).resolve().parent
    queue = tools.parent
    os.environ.pop("RLOCK_GREMLINS_JOURNAL", None)
    if not args or args[0] != "unleash" or not os.getenv("RLOCK_INPUT"):
        stock = f"/usr/local/bin{os.pathsep}{Path.home() / 'go/bin'}"
        os.execv(shutil.which("gremlins", path=stock), ["gremlins", *args])
    batch = Path(os.environ["RLOCK_INPUT"]).parent.resolve()
    part = os.environ["RLOCK_PART"]
    job = json.loads((batch / "job.json").read_text())
    if (
        batch.parent != queue / "jobs"
        or part not in job["parts"]
        or Path(part).name != part
        or part in (".", "..")
    ):
        raise SystemExit("invalid checkpoint scope")
    if (
        not Path("/usr/local/bin/rlock-watch").exists()
        and (tools / "watch.py").exists()
        and os.getenv("RLOCK_WORKER") == "ec2"
    ):
        subprocess.Popen(
            [sys.executable, str(tools / "watch.py")],
            start_new_session=True,
            stdin=subprocess.DEVNULL,
            stdout=subprocess.DEVNULL,
            stderr=subprocess.DEVNULL,
        )
    state = queue / "checkpoints" / batch.name / part
    checkout = Path(
        subprocess.check_output(["go", "env", "GOMOD"], text=True).strip()
    ).parent.resolve()
    module = subprocess.check_output(["go", "list", "-m"], text=True).strip()
    maps = queue / "test-maps" / digest((job["snapshot"] + "\0" + module).encode())
    shared = maps / "packages"
    shared.mkdir(mode=0o700, parents=True, exist_ok=True)
    link = maps / "gremlins/testmap" / digest((module + "\0" + str(checkout)).encode())
    link.parent.mkdir(mode=0o700, parents=True, exist_ok=True)
    try:
        link.symlink_to(shared, target_is_directory=True)
    except FileExistsError:
        if link.resolve() != shared:
            raise
    if "--test-map-dir" in args:
        args[args.index("--test-map-dir") + 1] = str(maps)
    elif any(a.startswith("--test-map-dir=") for a in args):
        args = [
            "--test-map-dir=" + str(maps) if a.startswith("--test-map-dir=") else a
            for a in args
        ]
    else:
        args.extend(["--test-map-dir", str(maps)])
    if not any(a.startswith("--dry-run") or a == "-d" for a in args):
        flags = [os.getenv(k, "") for k in ("GOFLAGS", "GOOS", "GOARCH", "GOMAXPROCS")]
        scope = json.dumps(
            [
                module,
                job["cwd"],
                args,
                flags,
                subprocess.check_output(["go", "version"], text=True),
            ]
        )
        key = digest(scope.replace(str(checkout), "$MODULE").encode())
        journal = state / "verdicts" / key
        journal.mkdir(mode=0o700, parents=True, exist_ok=True)
        os.environ["RLOCK_GREMLINS_JOURNAL"] = str(journal)
    os.execv(tools / "checkpoint-gremlins", ["gremlins", *args])


if __name__ == "__main__":
    launch(sys.argv[1:])
