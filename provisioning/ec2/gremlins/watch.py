import datetime
import fcntl
import http.client
import json
import os
import re
import time
from pathlib import Path

ROOT = Path.home() / "queue"


def metadata(path, token=None):
    conn = http.client.HTTPConnection("169.254.169.254", timeout=2)
    try:
        if token:
            conn.request(
                "GET",
                "/latest/meta-data/" + path,
                headers={"X-aws-ec2-metadata-token": token},
            )
        else:
            conn.request(
                "PUT",
                "/latest/api/token",
                headers={"X-aws-ec2-metadata-token-ttl-seconds": "21600"},
            )
        response = conn.getresponse()
        if response.status == 404:
            return ""
        if response.status != 200:
            raise OSError(response.status)
        return response.read().decode()
    finally:
        conn.close()


def snapshot(root, boot, kind, when, now):
    parts = saved = redo = 0
    window = 0
    for start in (root / "jobs").glob("*/results/*/started"):
        output = start.parent
        if (output / "result.json").exists() or start.stat().st_mtime < boot:
            continue
        parts += 1
        state = (
            root / "checkpoints" / output.parent.parent.name / output.name / "verdicts"
        )
        files = [p for p in state.glob("*/*.json") if len(p.stem) == 64]
        saved += len(files)
        last = max([start.stat().st_mtime] + [p.stat().st_mtime for p in files])
        window = max(window, now - last)
        log = output / "run.log"
        if log.exists() and not files:
            with log.open("rb") as stream:
                stream.seek(max(0, log.stat().st_size - 8192))
                matches = re.findall(
                    rb"^(\d+)/\d+ .*?killed (\d+).*?lived (\d+)",
                    stream.read(),
                    re.MULTILINE,
                )
                if matches:
                    _, killed, lived = matches[-1]
                    redo += int(killed) + int(lived)
    return {
        "at": when,
        "instance_type": kind,
        "parts": parts,
        "saved": saved,
        "redo": redo,
        "window_seconds": int(window),
    }


def save(path, data):
    tmp = path.with_suffix(".tmp")
    with tmp.open("w") as stream:
        json.dump(data, stream)
        stream.flush()
        os.fsync(stream.fileno())
    tmp.replace(path)


def record_runtime(periods, boot_id, kind, zone, heartbeat):
    prior = periods[-1] if periods else None
    if not prior or prior["boot"] != boot_id or heartbeat - prior["end"] > 45:
        periods.append(
            {
                "boot": boot_id,
                "type": kind,
                "zone": zone,
                "start": heartbeat,
                "end": heartbeat,
            }
        )
    else:
        prior["end"] = max(prior["end"], heartbeat)


def watch():
    boot = int(time.time() - float(Path("/proc/uptime").read_text().split()[0]))
    boot_id = Path("/proc/sys/kernel/random/boot_id").read_text().strip()
    path = ROOT / "interruptions.json"
    history = json.loads(path.read_text()) if path.exists() else []
    if (
        history
        and not history[-1].get("resumed")
        and history[-1].get("boot_id") != boot_id
        and history[-1]["at"] < time.time()
    ):
        history[-1]["resumed"] = int(time.time())
        save(path, history)
    runtime = ROOT / "spot-runtime.json"
    periods = json.loads(runtime.read_text()) if runtime.exists() else []
    token = None
    while True:
        try:
            if not token:
                token = metadata("api/token")
                if metadata("instance-life-cycle", token) != "spot":
                    return
                kind = metadata("instance-type", token)
                zone = metadata("placement/availability-zone", token)
            status = ROOT / "status.json"
            if status.exists():
                heartbeat = int(status.stat().st_mtime)
                if heartbeat >= boot and time.time() - heartbeat < 15 and kind and zone:
                    record_runtime(periods, boot_id, kind, zone, heartbeat)
                    save(runtime, periods)
            raw = metadata("spot/instance-action", token)
            if raw:
                event = json.loads(raw)
                when = int(datetime.datetime.fromisoformat(event["time"]).timestamp())
                if event["action"] in ("stop", "terminate") and when > boot:
                    record = snapshot(ROOT, boot, kind, when, time.time())
                    record["boot_id"] = boot_id
                    if history and history[-1]["at"] == when:
                        history.pop()
                    history.append(record)
                    save(path, history[-30:])
        except (OSError, ValueError, KeyError, http.client.HTTPException):
            token = None
        time.sleep(5)


if __name__ == "__main__":
    with (ROOT / "watch.lock").open("a") as guard:
        try:
            fcntl.flock(guard, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise SystemExit(0)
        watch()
