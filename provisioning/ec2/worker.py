import concurrent.futures
import contextlib
import errno
import fcntl
import json
import os
import re
import shutil
import signal
import subprocess
import sys
import time
import urllib.request
from pathlib import Path

ROOT = Path.home() / "queue"
JOBS = ROOT / "jobs"
INCOMING = ROOT / "incoming"
ID = re.compile("[a-f0-9]{24}")
# A pod is a container: it has no systemd, database or port services, and it
# reports the processors and memory of its whole host.
POD = os.environ.get("RLOCK_POD", "")
WORK = Path(os.environ.get("RLOCK_WORK", "/run/rlock-work"))
LONGEST_WAIT = 72 * 3600
CANCEL_GRACE = 15
CANCELLED = 130
CGROUP = Path("/sys/fs/cgroup")
UPLOAD_PATIENCE = 600
MOST_RETURNED = 5000
MOST_RETURNED_BYTES = 500 * 1024**2
BUILDS = Path.home() / ".cache/go-build"
KEEP_BUILDS = 2 * 3600
LOW_DISK = 20 * 1024**3
MIN_DISK = 5 * 1024**3
NO_DISK = 1024**3
CLEAN_EVERY = 60
NO_SPACE = (errno.ENOSPC, errno.EDQUOT)

full = {"at": 0.0, "cleaned": 0.0, "emptied": 0.0}


def write(path, value):
    tmp = path.with_suffix(".tmp")
    with tmp.open("w") as stream:
        json.dump(value, stream)
        stream.flush()
        os.fsync(stream.fileno())
    tmp.replace(path)


def write_when_possible(path, value):
    while True:
        try:
            return write(path, value)
        except OSError as exc:
            if exc.errno not in NO_SPACE:
                raise
            full["at"] = time.time()
        time.sleep(1)


def held_bytes(path):
    entries = [path, *path.iterdir()] if path.is_dir() else [path]
    return sum(entry.lstat().st_blocks * 512 for entry in entries)


def make_room(active):
    now = time.time()
    total, _, free = shutil.disk_usage(ROOT)
    low = min(LOW_DISK, total // 4)
    if free < NO_DISK:
        full["at"] = now
    idle = not active and free < MIN_DISK
    last = "emptied" if idle else "cleaned"
    if free >= low or now - full[last] < CLEAN_EVERY:
        return
    builds = []
    for path in BUILDS.glob("[0-9a-f][0-9a-f]/*-[ad]"):
        with contextlib.suppress(OSError):
            builds.append((path.lstat().st_mtime, path))
    for used, path in sorted(builds):
        if free >= 2 * low or not idle and now - used < KEEP_BUILDS:
            break
        with contextlib.suppress(OSError):
            size = held_bytes(path)
            if path.is_dir():
                shutil.rmtree(path)
            else:
                path.unlink()
            free += size
    if idle and shutil.which("docker"):
        with contextlib.suppress(OSError, subprocess.SubprocessError):
            if left := docker("ps", "-aq"):
                docker("rm", "-f", "-v", *left)
            docker("system", "prune", "-f", "--volumes")
    full[last] = time.time()


def must_wait(active):
    return bool(active) and shutil.disk_usage(ROOT).free < MIN_DISK


@contextlib.contextmanager
def outlive_full_disk():
    try:
        yield
    except OSError as exc:
        if exc.errno not in NO_SPACE:
            raise
        full["at"] = time.time()
        print(f"[rlock] {exc}", file=sys.stderr, flush=True)


@contextlib.contextmanager
def locked():
    with (ROOT / "lock").open("a") as guard:
        fcntl.flock(guard, fcntl.LOCK_EX)
        yield


def submit(action, key, snapshot=""):
    with locked():
        if (ROOT / "stopping").exists():
            raise RuntimeError("shutting down")
        if (ROOT / "draining").exists():
            raise Refused("the worker is being removed, so it takes no new jobs")
        stage = INCOMING / key
        if action == "begin":
            stage.mkdir()
            if ID.fullmatch(snapshot):
                cache = ROOT / "snapshots" / snapshot
                if cache.exists():
                    shutil.copytree(cache, stage / "src", symlinks=True)
            (ROOT / "activity").touch()
            return
        job = json.load(sys.stdin)
        prepare(job)
        job["queued"] = time.time()
        write(stage / "job.json", job)
        (stage / "results").mkdir()
        (ROOT / "activity").touch()
        stage.rename(JOBS / key)


def prepare(job):
    if job.get("carried"):
        job["npm"] = False
        return
    args = job["args"]
    words = " ".join(args)
    browser = bool(re.search(r"\b(playwright|e2e)\b", words))
    if browser or "docker compose" in words:
        job["resource"] = job.get("resource") or "host-ports"
    if browser:
        job["cores"] = job.get("cores") or 8
        job["memory_mb"] = job.get("memory_mb") or 16384
    job["npm"] = browser or Path(args[0]).name in ("npm", "npx", "node")
    if args[0] == "npm" and len(args) > 1 and args[1] in ("install", "ci", "i"):
        job["npm"] = False


def install_dependencies(source, cwd, env, log):
    for directory in (cwd, *cwd.parents):
        if (directory / "package-lock.json").is_file():
            subprocess.run(
                ["npm", "ci", "--prefer-offline", "--no-audit", "--no-fund"],
                cwd=directory,
                env=env,
                stdin=subprocess.DEVNULL,
                stdout=log,
                stderr=log,
                check=True,
            )
            return
        if directory == source:
            return


def manifest(home):
    found = {}
    for top in ("src", "root"):
        for folder, names, files in os.walk(home / top):
            names[:] = [n for n in names if n not in (".git", "node_modules")]
            for name in files:
                path = Path(folder) / name
                with contextlib.suppress(OSError):
                    if path.is_file() and not path.is_symlink():
                        about = path.stat()
                        found[str(path.relative_to(home))] = (
                            about.st_size,
                            about.st_mtime_ns,
                        )
    return found


def ignored(source, names):
    if not names:
        return set(), True
    said = subprocess.run(
        ["git", "-C", source, "check-ignore", "-z", "--stdin"],
        input="\0".join(f"./{name}" for name in names).encode(errors="surrogateescape"),
        capture_output=True,
        check=False,
    )
    found = said.stdout.decode(errors="surrogateescape").split("\0")
    return {name.removeprefix("./") for name in found if name}, said.returncode in (0, 1)


def give_back(home, before, output):
    after = manifest(home)
    changed = [name for name in after if after[name] != before.get(name)]
    fresh = [n[4:] for n in changed if n not in before and n.startswith("src/")]
    dropped, checked = ignored(home / "src", fresh)
    drop = {f"src/{name}" for name in dropped}
    changed = sorted(name for name in changed if name not in drop)
    deleted = sorted(name for name in before if name not in after)
    omitted = ""
    size = sum(after[name][0] for name in changed)
    if len(changed) > MOST_RETURNED or size > MOST_RETURNED_BYTES:
        omitted = (
            f"it changed {len(changed)} files of {size // 1024**2} MB in total, "
            "too many to copy back"
        )
        changed = []
    for name in changed:
        target = output / "returned" / name
        target.parent.mkdir(parents=True, exist_ok=True)
        shutil.copy2(home / name, target)
    write(
        output / "changes.json",
        {
            "Changed": changed,
            "Deleted": deleted,
            "Unchecked": [] if checked else ["src"],
            "omitted": omitted,
        },
    )


def clean_compose(project, log):
    label = f"label=com.docker.compose.project={project}"
    for kind in ["container", "network", "volume"]:
        result = subprocess.run(
            [
                "docker",
                kind,
                "ls",
                "-q",
                "--filter",
                label,
                *(["-a"] if kind == "container" else []),
            ],
            capture_output=True,
            text=True,
            check=True,
            timeout=30,
        )
        if ids := result.stdout.split():
            subprocess.run(
                ["docker", kind, "rm", *(["-f"] if kind == "container" else []), *ids],
                stdout=log,
                stderr=log,
                check=True,
                timeout=90,
            )


def set_aside(work):
    shutil.rmtree(work, ignore_errors=True)
    if work.exists():
        work.rename(work.with_name(f"left-{time.time_ns()}"))


def run(batch, job, part, slot, cpus):
    output = batch / "results" / part
    output.mkdir(exist_ok=True)
    stop = batch / "cancel"
    carried = job.get("carried")
    work = WORK / (f"job-{batch.name}" if carried else f"slot-{slot}")
    pg = work / "pg"
    start = time.time()
    code, ran = 125, False
    with (output / "run.log").open("ab", buffering=0) as log:
        try:
            set_aside(work)
            work.mkdir(parents=True)
            (work / "tmp").mkdir()
            own = work / "own/bin"
            own.mkdir(parents=True)
            if (ROOT / "tools/gremlins").exists():
                (own / "gremlins").symlink_to(ROOT / "tools/gremlins")
            (output / "started").touch()
            if (output / "files").exists():
                shutil.rmtree(output / "files")
            (output / "files").mkdir()
            source = work / "src"
            shutil.copytree(batch / "src", source, symlinks=True)
            cwd = source / job["cwd"]
            before = {}
            if carried:
                if (batch / "root").exists():
                    shutil.copytree(batch / "root", work / "root", symlinks=True)
                cwd = work / job["cwd"]
                subprocess.run(["git", "init", "-q", source], check=True, stderr=log)
                before = manifest(work)
            port = str(15432 + slot)
            url = f"postgres://postgres@127.0.0.1:{port}/postgres?sslmode=disable"
            env = dict(
                {**os.environ, **job.get("env", {})},
                RLOCK_WORKER=POD or "ec2",
                PATH=f"{own}:{os.environ['PATH']}:{ROOT / 'tools'}",
                NPM_CONFIG_PREFIX=str(own.parent),
                RLOCK_PART=part,
                TMPDIR=str(work / "tmp"),
                RLOCK_OUTPUT=str(output / "files"),
                RLOCK_INPUT=str(batch / "input"),
                GOMAXPROCS=str(cpus),
                PLAYWRIGHT_WORKERS=str(cpus),
                PLAYWRIGHT_HTML_OPEN="never",
                PLAYWRIGHT_HTML_OUTPUT_DIR=str(output / "files/playwright-report"),
                COMPOSE_PROJECT_NAME=f"rlock-{batch.name}-{part.lower()}",
                GOMEMLIMIT=f"{(job.get('memory_mb') or 3072) * 3 // 4}MiB",
            )
            database = not POD and not carried
            if database:
                env.update(
                    DATABASE_URL=url,
                    DATABASE_MIGRATION_URL=url,
                    DB_PORT=port,
                    LOCAL_SERVICES="/usr/local/bin/local-services",
                )

            def postgres(*args):
                subprocess.run(
                    args, cwd=work, check=True, stdout=subprocess.DEVNULL, stderr=log
                )

            if job.get("npm"):
                install_dependencies(source, cwd, env, log)
            if database:
                postgres(
                    "initdb",
                    "-D",
                    pg,
                    "-U",
                    "postgres",
                    "-A",
                    "trust",
                    "--no-sync",
                    "--locale=en_US.UTF-8",
                )
                postgres(
                    "pg_ctl",
                    "-D",
                    pg,
                    "-l",
                    work / "postgres.log",
                    "-o",
                    f"-p {port} -k {work} -h 127.0.0.1 -c dynamic_shared_memory_type=mmap -c max_wal_size=256MB",
                    "-w",
                    "start",
                )
            try:
                with (output / "run.log").open("ab") as stream:
                    if stop.exists():
                        code = CANCELLED
                    else:
                        code = subprocess.call(
                            job["args"],
                            cwd=cwd,
                            env=env,
                            stdin=subprocess.DEVNULL,
                            stdout=stream,
                            stderr=stream,
                        )
                        ran = True
                if code < 0:
                    code = 128 - code
                if (code or carried) and stop.exists():
                    code = CANCELLED
            finally:
                if database:
                    postgres("pg_ctl", "-D", pg, "-m", "immediate", "-w", "stop")
                if job.get("resource") and shutil.which("docker"):
                    clean_compose(env["COMPOSE_PROJECT_NAME"], log)
                for name in ("test-results", "playwright-report", "blob-report"):
                    report = cwd / name
                    target = output / "files" / name
                    if (
                        report.is_dir()
                        and not report.is_symlink()
                        and not target.exists()
                    ):
                        shutil.copytree(report, target, symlinks=True)
                if carried:
                    give_back(work, before, output)
        except (OSError, ValueError, subprocess.SubprocessError) as exc:
            code = CANCELLED if stop.exists() else 125
            with contextlib.suppress(OSError):
                log.write(f"{exc}\n".encode())
        finally:
            if code not in (0, CANCELLED) and full["at"] >= start:
                with contextlib.suppress(OSError):
                    log.write(b"[rlock] the disk of this worker was full\n")
            write_when_possible(
                output / "result.json",
                {"code": code, "seconds": ran * (time.time() - start)},
            )
            shutil.rmtree(work, ignore_errors=True)


def cancel_part(batch, part):
    output = batch / "results" / part
    output.mkdir(exist_ok=True)
    with (output / "run.log").open("a") as log:
        log.write("cancelled\n")
    write(output / "result.json", {"code": CANCELLED, "seconds": 0})


def pending(active=()):
    for batch in sorted(
        JOBS.iterdir(), key=lambda p: (p / "job.json").stat().st_mtime_ns
    ):
        if (batch / "results/done.json").exists():
            continue
        job = json.loads((batch / "job.json").read_text())
        codes = []
        for part in job["parts"]:
            output = batch / "results" / part
            result = output / "result.json"
            # A running part stops by itself and writes its own result.
            if (
                not result.exists()
                and (batch / "cancel").exists()
                and (batch, part) not in active
            ):
                cancel_part(batch, part)
            if result.exists():
                codes.append(json.loads(result.read_text())["code"])
            else:
                yield batch, job, part
        if len(codes) == len(job["parts"]):
            if job.pop("env", 0):
                write(batch / "job.json", job)
            write(batch / "results/done.json", {"code": next(filter(bool, codes), 0)})
            snapshot = job.get("snapshot", "")
            if ID.fullmatch(snapshot) and (batch / "src").exists():
                cache = ROOT / "snapshots" / snapshot
                cache.parent.mkdir(exist_ok=True)
                if cache.exists():
                    shutil.rmtree(cache)
                (batch / "src").rename(cache)
            for name in ["src", "root", "input"]:
                shutil.rmtree(batch / name, ignore_errors=True)


def cgroup_used():
    """What the container uses, in MiB, without file cache that can be dropped."""
    for current, stats, inactive in (
        ("memory.current", "memory.stat", "inactive_file"),
        (
            "memory/memory.usage_in_bytes",
            "memory/memory.stat",
            "total_inactive_file",
        ),
    ):
        with contextlib.suppress(OSError, ValueError):
            used = int((CGROUP / current).read_text())
            lines = (CGROUP / stats).read_text().splitlines()
            cache = int(dict(line.split() for line in lines).get(inactive, 0))
            return max(0, used - cache) // 1024**2
    return None


def capped(memory, available):
    """The memory of the pod itself, in MiB, where the kernel shows that of the host."""
    limit = int(os.environ.get("RLOCK_MEMORY_MB") or 0)
    if not limit:
        return memory, available
    limit = min(limit, memory)
    used = cgroup_used()
    # What the host has in use says nothing about the pod. Without a figure of
    # its own, only the estimates of the running parts count against it.
    free = limit if used is None else max(0, limit - used)
    return limit, min(available, free)


def reserve(memory):
    """What the scheduler keeps free for the worker itself, in MiB."""
    return max(1024, memory // 16)


def usage():
    ticks = list(map(int, Path("/proc/stat").read_text().splitlines()[0].split()[1:9]))
    mem = {
        line.split()[0]: int(line.split()[1])
        for line in Path("/proc/meminfo").read_text().splitlines()
    }
    return (
        sum(ticks),
        ticks[3] + ticks[4],
        mem["MemTotal:"] // 1024,
        mem["MemAvailable:"] // 1024,
    )


def schedule(jobs, slots, cores, memory, available, active):
    free = set(range(slots))
    budget = cores
    remaining = memory
    held = set()
    for slot, cpu, ram, resource, future in active.values():
        if resource:
            held.add(resource)
        free.remove(slot)
        budget -= cpu
        remaining -= ram
    remaining = min(available, remaining)
    for batch, job, part in jobs:
        if (batch, part) in active:
            continue
        resource = job.get("resource")
        cpu = job.get("cores") or 2
        ram = job.get("memory_mb") or 3072
        if not 0 < cpu <= cores or not 0 < ram <= memory:
            yield batch, job, part, -1, cpu, ram
        elif free and resource not in held and cpu <= budget and ram <= remaining:
            if resource:
                held.add(resource)
            budget -= cpu
            remaining -= ram
            yield batch, job, part, free.pop(), cpu, ram
        else:
            yield batch, job, part, None, cpu, ram


def held(active):
    return sorted({resource for _, _, _, resource, _ in active.values() if resource})


def idle_stop(activity, idle):
    if time.time() - activity.stat().st_mtime < idle:
        return
    with (ROOT / "transfer").open("a") as transfer:
        try:
            fcntl.flock(transfer, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            activity.touch()
            return
        (ROOT / "stopping").touch()
        if not POD:
            subprocess.run(["sudo", "-n", "/usr/bin/systemctl", "poweroff"], check=True)
        elif not stop_pod():
            (ROOT / "stopping").unlink()
            activity.touch()  # try again after another idle period


def pod_environment():
    """What the pod was started with, which an SSH session does not inherit."""
    found = dict(os.environ)
    with contextlib.suppress(OSError):
        for entry in Path("/proc/1/environ").read_bytes().split(b"\0"):
            name, sep, value = entry.decode(errors="replace").partition("=")
            if sep:
                found.setdefault(name, value)
    return found


SECRET = {"RUNPOD_API_KEY", "PUBLIC_KEY", "JUPYTER_PASSWORD"}


def adopt_image_environment():
    """Gives jobs what the image sets, such as its PATH, without the pod's secrets."""
    with contextlib.suppress(OSError):
        for entry in Path("/proc/1/environ").read_bytes().split(b"\0"):
            name, sep, value = entry.decode(errors="replace").partition("=")
            if not sep or name in SECRET:
                continue
            if name == "PATH":
                os.environ["PATH"] = value + os.pathsep + os.environ.get("PATH", "")
            else:
                os.environ.setdefault(name, value)
    for name in SECRET:
        os.environ.pop(name, None)
    # On the volume, so that downloads outlast a stop of the pod.
    cache = "/workspace/rlock/cache/"
    for name in ("HF_HOME", "TORCH_HOME", "UV_CACHE_DIR", "PIP_CACHE_DIR"):
        os.environ.setdefault(name, cache + name.split("_")[0].lower())


def stop_pod():
    env = pod_environment()
    pod, key = env.get("RUNPOD_POD_ID"), env.get("RUNPOD_API_KEY")
    if not pod:
        print("cannot stop this pod: RUNPOD_POD_ID is not set", flush=True)
        return False
    if shutil.which("runpodctl"):
        with contextlib.suppress(subprocess.SubprocessError):
            subprocess.run(
                ["runpodctl", "pod", "stop", pod], env=env, check=True, timeout=60
            )
            return True
    try:
        request = urllib.request.Request(
            f"https://api.runpod.io/v2/pods/{pod}/action",
            data=json.dumps({"action": "stop"}).encode(),
            headers={
                "Authorization": f"Bearer {key}",
                "Content-Type": "application/json",
                "User-Agent": "rlock",
            },
        )
        urllib.request.urlopen(request, timeout=60).close()
        return True
    except OSError as exc:
        print(f"cannot stop this pod, its stop time still will: {exc}", flush=True)
        return False


def slot_limit(slots, cores):
    return max(1, min(cores, slots * cores // 32))


def end_interrupted():
    """Finishes the parts of a pod that was stopped while they ran.

    A pod is stopped at its time limit, from the console or for lack of funds.
    Running such a part again could end the same way on every start, and would
    replace what it had saved. An EC2 worker does run it again, after a Spot
    interruption.
    """
    for batch in JOBS.iterdir():
        if (batch / "results/done.json").exists():
            continue
        for part in json.loads((batch / "job.json").read_text())["parts"]:
            output = batch / "results" / part
            if (output / "started").exists() and not (output / "result.json").exists():
                with (output / "run.log").open("a") as log:
                    log.write(
                        "interrupted: the pod stopped while this ran. "
                        "It is not run again, and its files are kept.\n"
                    )
                write(output / "result.json", {"code": 125, "seconds": 0})


def boot_id():
    return Path("/proc/sys/kernel/random/boot_id").read_text().strip()


def forget_drain():
    marker = ROOT / "draining"
    if marker.exists() and marker.read_text() != boot_id():
        marker.unlink()


def drain(force=False):
    marker = ROOT / "draining"
    with locked():
        done, unfinished = [], []
        for batch in sorted(JOBS.iterdir()):
            finished = (batch / "results/done.json").exists()
            (done if finished else unfinished).append(batch.name)
        if not marker.exists() and not force:
            if unfinished:
                raise Refused(f"the worker has {len(unfinished)} unfinished job(s)")
            if any(
                time.time() - upload.stat().st_mtime < UPLOAD_PATIENCE
                for upload in INCOMING.iterdir()
            ):
                raise Refused("the worker is receiving an upload")
        marker.write_text(boot_id())
    cancelled = []
    for key in unfinished:
        try:
            cancel(key)
            cancelled.append(key)
        except Refused:
            done.append(key)
    return {"batches": done, "cancelled": cancelled}


def docker(*args):
    return subprocess.run(
        ["docker", *args], check=True, capture_output=True, text=True, timeout=300
    ).stdout.splitlines()


def scrub():
    if not (ROOT / "draining").exists():
        raise Refused("drain the worker first")
    if containers := docker("container", "ls", "-aq", "--no-trunc"):
        docker("container", "rm", "-f", *containers)
    if images := list(dict.fromkeys(docker("image", "ls", "-q", "--no-trunc"))):
        found = docker(
            "image", "inspect", "--format", "{{len .RepoDigests}} {{.Id}}", *images
        )
        built = [line.split()[1] for line in found if line.startswith("0 ")]
        if built:
            docker("image", "rm", "-f", *built)
    docker("image", "prune", "-f")
    docker("volume", "prune", "-af")
    docker("network", "prune", "-f")
    docker("builder", "prune", "-af")


def serve(slots, idle):
    JOBS.mkdir(parents=True, exist_ok=True)
    INCOMING.mkdir(exist_ok=True)
    forget_drain()
    (ROOT / "stopping").unlink(missing_ok=True)
    (ROOT / "path").write_text(os.environ["PATH"])
    for leftover in WORK.glob("job-*"):
        shutil.rmtree(leftover, ignore_errors=True)
    activity = ROOT / "activity"
    activity.touch()
    if POD:
        adopt_image_environment()
        end_interrupted()
    cores = int(os.environ.get("RLOCK_CORES") or os.cpu_count())
    if not POD:
        slots = slot_limit(slots, cores)
    watch = Path("/usr/local/bin/rlock-watch")
    if watch.is_file():
        subprocess.Popen([sys.executable, str(watch)], stdin=subprocess.DEVNULL)
    active = {}
    last, last_idle, _, _ = usage()
    with concurrent.futures.ThreadPoolExecutor(slots) as pool:
        while True:
            make_room(active)
            with outlive_full_disk(), locked():
                for key, (_, _, _, _, future) in list(active.items()):
                    if future.done():
                        del active[key]
                        future.result()
                total, unused, memory, available = usage()
                memory, available = capped(memory, available)
                cpu_pct = (
                    100 * (1 - (unused - last_idle) / max(total - last, 1))
                    if total > last
                    else 0
                )
                last, last_idle = total, unused
                kept = reserve(memory)
                waiting = 0
                wait = must_wait(active)
                for batch, job, part, slot, cpu, ram in schedule(
                    pending(active),
                    slots,
                    cores,
                    memory - kept,
                    available - kept,
                    active,
                ):
                    output = batch / "results" / part
                    expired = (
                        time.time() - job["queued"] > job["wait"]
                        and not (output / "started").exists()
                    )
                    if slot == -1 or expired:
                        output.mkdir(exist_ok=True)
                        (output / "run.log").write_text(
                            "queue wait expired\n"
                            if expired
                            else "resource request exceeds capacity\n"
                        )
                        write(
                            output / "result.json",
                            {"code": 75 if expired else 2, "seconds": 0},
                        )
                        activity.touch()
                    elif slot is None or wait:
                        waiting += 1
                    else:
                        output.mkdir(exist_ok=True)
                        active[batch, part] = (
                            slot,
                            cpu,
                            ram,
                            job.get("resource"),
                            pool.submit(run, batch, job, part, slot, cpu),
                        )
                if active or waiting:
                    activity.touch()
                write(
                    ROOT / "status.json",
                    {
                        "slots": slots,
                        "running": len(active),
                        "queued": waiting,
                        "carries": True,
                        "resources": held(active),
                        "cores": cores,
                        "reserved_cores": sum(a[1] for a in active.values()),
                        "reserved_mb": sum(a[2] for a in active.values()),
                        "cpu_pct": round(cpu_pct, 1),
                        "memory_mb": memory,
                        "used_mb": memory - available,
                        "free_gb": round(shutil.disk_usage(ROOT).free / 1024**3, 1),
                        "uptime": float(Path("/proc/uptime").read_text().split()[0]),
                    },
                )
                if not active and not waiting:
                    idle_stop(activity, idle)
            time.sleep(1)


class Refused(Exception):
    pass


def open_batch(key):
    batch = JOBS / key
    if not (batch / "job.json").is_file():
        raise Refused("this worker has no such batch")
    return batch, json.loads((batch / "job.json").read_text())


def queued_order():
    return sorted(JOBS.iterdir(), key=lambda p: (p / "job.json").stat().st_mtime_ns)


def history():
    """How long finished parts took, by command and over all of them."""
    seen, every = {}, []
    for batch in JOBS.iterdir():
        try:
            args = tuple(json.loads((batch / "job.json").read_text())["args"])
            for path in batch.glob("results/*/result.json"):
                result = json.loads(path.read_text())
                # Parts that never ran say nothing about how long one takes.
                if result["code"] in (2, 75, CANCELLED) or result["seconds"] <= 0:
                    continue
                seen.setdefault(args, []).append(result["seconds"])
                every.append(result["seconds"])
        except (OSError, ValueError, KeyError):
            continue
    return seen, every


def expected_wait(key):
    """Seconds until the batch should start, or None without anything to go by."""
    seen, every = history()
    try:
        slots = json.loads((ROOT / "status.json").read_text())["slots"]
    except (OSError, ValueError, KeyError):
        return None
    total, busy, ahead = 0.0, 0, 0
    mine = False
    for batch in queued_order():
        if (batch / "results/done.json").exists():
            continue
        job = json.loads((batch / "job.json").read_text())
        mine = mine or batch.name == key
        samples = seen.get(tuple(job["args"])) or every
        for part in job["parts"]:
            output = batch / "results" / part
            if (output / "result.json").exists():
                continue
            running = output / "started"
            if not running.exists() and mine:
                continue
            if not samples:
                return None
            took = sorted(samples)[len(samples) // 2]
            if running.exists():
                busy += 1
                took = max(0.0, took - (time.time() - running.stat().st_mtime))
            else:
                ahead += 1
            total += took
    if busy < slots and ahead == 0:
        return 0.0
    return total / slots


def show(key):
    batch, job = open_batch(key)
    parts, waiting = {}, False
    for part in job["parts"]:
        output = batch / "results" / part
        if (output / "result.json").exists():
            result = json.loads((output / "result.json").read_text())
            parts[part] = {"state": "done", **result}
        elif (output / "started").exists():
            parts[part] = {"state": "running"}
        else:
            parts[part] = {"state": "queued"}
            waiting = True
    return {
        "parts": parts,
        "queued": job["queued"],
        "wait": job["wait"],
        "cores": job.get("cores") or 2,
        "memory_mb": job.get("memory_mb") or 3072,
        "cancelled": (batch / "cancel").exists(),
        "done": (batch / "results/done.json").exists(),
        "expected_wait": expected_wait(key) if waiting else None,
    }


def processes(batch):
    """The processes of a batch's commands, by the input folder they were given."""
    mark = f"RLOCK_INPUT={batch / 'input'}".encode()
    found = []
    for entry in Path("/proc").iterdir():
        if not entry.name.isdigit() or int(entry.name) == os.getpid():
            continue
        with contextlib.suppress(OSError):
            if mark in (entry / "environ").read_bytes().split(b"\0"):
                found.append(int(entry.name))
    return found


def cancel(key):
    """Ends the parts that wait and stops the commands of those that run.

    It works on the files and processes itself, so that it also stops a batch of
    a worker whose scheduler is older than this script.
    """
    with locked():
        batch, _ = open_batch(key)
        if (batch / "results/done.json").exists() and not (batch / "cancel").exists():
            raise Refused("the batch has already finished")
        (batch / "cancel").touch()
        (ROOT / "activity").touch()
    asked, seen = time.time(), set()
    booted = asked - float(Path("/proc/uptime").read_text().split()[0])
    while time.time() - asked <= CANCEL_GRACE * 3:
        with locked():
            batch, job = open_batch(key)
            preparing = False
            # Also what a command left in the background after its part ended.
            running = processes(batch)
            for part in job["parts"]:
                output = batch / "results" / part
                if (output / "result.json").exists():
                    continue
                started = output / "started"
                # One from before the last boot has nothing left that runs.
                if started.exists() and (running or started.stat().st_mtime >= booted):
                    preparing = True
                else:
                    cancel_part(batch, part)
            force = time.time() - asked > CANCEL_GRACE
            for pid in running:
                # A command gets one chance to stop by itself.
                if force or pid not in seen:
                    seen.add(pid)
                    with contextlib.suppress(OSError):
                        os.kill(pid, signal.SIGKILL if force else signal.SIGINT)
        if not preparing and not running:
            break
        time.sleep(1)
    return show(key)


def withdraw(key):
    """Makes sure that an upload or a job of the machine that sent it does not run here."""
    with locked():
        arrived = (JOBS / key).exists()
        shutil.rmtree(INCOMING / key, ignore_errors=True)
    if arrived:
        with contextlib.suppress(Refused):
            cancel(key)
    return {"held": arrived}


def tools():
    path = ROOT / "path"
    found = set()
    folders = path.read_text() if path.exists() else os.environ["PATH"]
    for folder in [ROOT / "tools", *folders.split(os.pathsep)]:
        with contextlib.suppress(OSError):
            found.update(e.name for e in os.scandir(folder) if os.access(e, os.X_OK))
    return sorted(found)


def edit(key, wait=0, cores=0, memory_mb=0):
    """Changes what parts that still wait ask for. Zero leaves a value alone."""
    with locked():
        batch, job = open_batch(key)
        if (batch / "results/done.json").exists() or (batch / "cancel").exists():
            raise Refused("the batch has finished or was cancelled")
        results = batch / "results"
        if all(
            (results / part / "started").exists()
            or (results / part / "result.json").exists()
            for part in job["parts"]
        ):
            raise Refused("no part is still waiting")
        if wait:
            if not 0 < wait <= LONGEST_WAIT:
                raise Refused("the wait must be above 0 and at most 72h")
            job["wait"] = wait
        if cores or memory_mb:
            # What the scheduler found, which in a container is less than the host has.
            status = json.loads((ROOT / "status.json").read_text())
            for name, value, most in [
                ("cores", cores, status["cores"]),
                (
                    "memory_mb",
                    memory_mb,
                    status["memory_mb"] - reserve(status["memory_mb"]),
                ),
            ]:
                if not value:
                    continue
                if not 0 < value <= most:
                    raise Refused(f"{name} must be above 0 and at most {most}")
                job[name] = value
        # The queue is in the order of these times, which an edit must not change.
        manifest = batch / "job.json"
        before = manifest.stat()
        write(manifest, job)
        os.utime(manifest, ns=(before.st_atime_ns, before.st_mtime_ns))
        (ROOT / "activity").touch()
    return show(key)


def logs(key, lines):
    batch, job = open_batch(key)
    for part in job["parts"]:
        path = batch / "results" / part / "run.log"
        if len(job["parts"]) > 1:
            print(f"==> {part} <==")
        if not path.exists():
            continue
        with path.open("rb") as log:
            log.seek(max(0, path.stat().st_size - 256 * 1024))
            tail = log.read().splitlines(keepends=True)[-lines:]
        sys.stdout.flush()
        sys.stdout.buffer.write(b"".join(tail))
        sys.stdout.buffer.flush()


def follow(key):
    batch = JOBS / key
    job = json.loads((batch / "job.json").read_text())
    offsets = {}
    while True:
        done = (batch / "results/done.json").exists()
        for part in job["parts"]:
            path = batch / "results" / part / "run.log"
            if path.exists():
                with path.open("rb") as log:
                    log.seek(offsets.get(part, 0))
                    while chunk := log.read(65536):
                        if len(job["parts"]) > 1:
                            sys.stdout.buffer.write(f"[{part}] ".encode())
                        sys.stdout.buffer.write(chunk)
                    offsets[part] = log.tell()
                    sys.stdout.buffer.flush()
        if done:
            (ROOT / "activity").touch()
            return
        time.sleep(1)


if __name__ == "__main__":
    action = sys.argv[1]
    if action == "serve":
        ROOT.mkdir(parents=True, exist_ok=True)
        with (ROOT / "scheduler.lock").open("a") as guard:
            fcntl.flock(guard, fcntl.LOCK_EX | fcntl.LOCK_NB)
            serve(int(sys.argv[2]), int(sys.argv[3]))
    elif action == "status":
        status = ROOT / "status.json"
        if (ROOT / "stopping").exists() or time.time() - status.stat().st_mtime > 30:
            sys.exit("worker is not ready")
        said = json.loads(status.read_text())
        said["draining"] = (ROOT / "draining").exists()
        print(json.dumps(said))
    elif action == "list":
        for batch in sorted(JOBS.iterdir()):
            job = json.loads((batch / "job.json").read_text())
            print(
                batch.name,
                job["project"],
                len(list(batch.glob("results/*/result.json"))),
                "/",
                len(job["parts"]),
            )
    elif action == "tools":
        print("\n".join(tools()))
    elif action in ("drain", "scrub", "poweroff"):
        try:
            if action == "drain":
                print(json.dumps(drain(sys.argv[2:] == ["force"])))
            elif action == "scrub":
                scrub()
            else:
                subprocess.run(
                    ["sudo", "-n", "/usr/bin/systemctl", "poweroff"], check=True
                )
        except Refused as exc:
            print(exc, file=sys.stderr)
            sys.exit(3)
    elif ID.fullmatch(sys.argv[2]):
        try:
            if action == "follow":
                follow(sys.argv[2])
            elif action in ("begin", "submit"):
                submit(action, *sys.argv[2:])
            elif action == "show":
                print(json.dumps(show(sys.argv[2])))
            elif action == "withdraw":
                print(json.dumps(withdraw(sys.argv[2])))
            elif action == "cancel":
                print(json.dumps(cancel(sys.argv[2])))
            elif action == "edit":
                print(json.dumps(edit(sys.argv[2], *map(int, sys.argv[3:]))))
            elif action == "logs":
                logs(sys.argv[2], int(sys.argv[3]))
            else:
                sys.exit(2)
        except Refused as exc:
            print(exc, file=sys.stderr)
            sys.exit(3)
    else:
        sys.exit(2)
