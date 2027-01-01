import gzip
import re
import subprocess
from pathlib import Path

HERE = Path(__file__).resolve().parent


def tabs(code):
    return re.sub(r"(?m)^(?:    )+", lambda m: "\t" * (len(m[0]) // 4), code)


def user_data(directory, cfg, is_spot, fresh=False):
    public = (directory / "worker.pub").read_text().split()
    if (
        len(public) < 2
        or public[0] != "ssh-ed25519"
        or not re.fullmatch("[a-zA-Z0-9+/=]+", public[1])
    ):
        raise ValueError("expected an Ed25519 public key")
    script = (HERE / "bootstrap.sh").read_text()
    for name, value in {
        "WATCH": tabs((HERE / "gremlins/watch.py").read_text()),
        "WORKER": tabs((HERE / "worker.py").read_text()),
        "TOOLS": (HERE / "tools.sh").read_text(),
        "BROWSERS": (HERE.parent / "browsers.sh").read_text(),
        "KEY": " ".join(public[:2]),
        "FRESH": "yes" if fresh or not is_spot else "no",
        "SLOTS": int(cfg["slots"]),
        "IDLE": int(cfg["idle_seconds"]),
        "LIMIT": "" if is_spot else "shutdown -h +400",
    }.items():
        script = script.replace("@" + name + "@", str(value))
    script = re.sub(r"(?m)^[ \t]*# .*\n", "", script)
    subprocess.run(["bash", "-n"], input=script.encode(), check=True)
    data = gzip.compress(script.encode(), mtime=0)
    if len(data) > 16384:
        raise ValueError("EC2 user data exceeds 16 KiB")
    return data
