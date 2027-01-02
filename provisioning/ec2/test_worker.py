import errno
import gzip
import importlib.util
import io
import json
import re
import tempfile
import unittest
from collections import namedtuple
from pathlib import Path
from unittest.mock import patch

import bootstrap
import worker


class WorkerTest(unittest.TestCase):
    def test_capacity_scales_at_boot_and_memory_still_limits_concurrency(self):
        for cores, ram, limit, running in [
            (32, 63077, 24, 14),
            (64, 126154, 48, 28),
            (64, 63077, 48, 14),
        ]:
            with self.subTest(cores=cores, ram=ram):
                slots = worker.slot_limit(24, cores)
                self.assertEqual(slots, limit)
                queue = [
                    (i, {"cores": 2, "memory_mb": 4096}, "main") for i in range(75)
                ]
                plan = worker.schedule(
                    queue, slots, cores, ram - ram // 16, ram - ram // 16, {}
                )
                self.assertEqual(sum(row[3] is not None for row in plan), running)

    def test_admission(self):
        for cores, ram, available, expected in [
            (8, 10240, 9000, [0, None, 1]),
            (8, 10240, 6000, [0, None, None]),
            (4, 10240, 9000, [0, -1, None]),
            (16, 16384, 16384, [0, 1, None]),
        ]:
            with self.subTest(cores=cores, ram=ram, available=available):
                queue = [
                    (i, {"cores": c, "memory_mb": m}, "main")
                    for i, (c, m) in enumerate([(4, 4096), (6, 8192), (1, 2048)])
                ]
                plan = worker.schedule(queue, 2, cores, ram, available, {})
                self.assertEqual([row[3] for row in plan], expected)

    def test_running_job_reserves_capacity(self):
        job = {"cores": 2, "memory_mb": 2048}
        for cores, ram, slot in [(3, 6000, None), (6, 3000, None), (4, 4096, 1)]:
            with self.subTest(cores=cores, ram=ram):
                plan = worker.schedule(
                    [(1, job, "a"), (1, job, "b")],
                    2,
                    cores,
                    ram,
                    8192,
                    {(1, "a"): (0, 2, 2048, None, None)},
                )
                self.assertEqual([row[3] for row in plan], [slot])

    def test_reboot_resumes_only_incomplete_parts(self):
        with (
            tempfile.TemporaryDirectory() as tmp,
            patch.object(worker, "JOBS", Path(tmp)),
        ):
            batch = Path(tmp) / "job"
            for part in ["a", "b"]:
                (batch / "results" / part).mkdir(parents=True)
            worker.write(batch / "job.json", {"parts": ["a", "b"]})
            worker.write(batch / "results/a/result.json", {"code": 7})
            (batch / "results/b/started").touch()
            self.assertEqual([part for _, _, part in worker.pending()], ["b"])
            worker.write(batch / "results/b/result.json", {"code": 0})
            self.assertEqual(list(worker.pending()), [])
            self.assertEqual(
                json.loads((batch / "results/done.json").read_text()), {"code": 7}
            )

    def test_forwarded_values_leave_with_the_batch(self):
        with (
            tempfile.TemporaryDirectory() as tmp,
            patch.object(worker, "JOBS", Path(tmp)),
        ):
            batch = Path(tmp) / "job"
            (batch / "results/a").mkdir(parents=True)
            job = {"parts": ["a", "b"], "args": ["true"], "env": {"TOKEN": "x"}}
            worker.write(batch / "job.json", job)
            worker.write(batch / "results/a/result.json", {"code": 0})
            self.assertEqual([j["env"] for _, j, _ in worker.pending()], [job["env"]])
            self.assertEqual(json.loads((batch / "job.json").read_text()), job)
            (batch / "results/b").mkdir()
            worker.write(batch / "results/b/result.json", {"code": 0})
            self.assertEqual(list(worker.pending()), [])
            del job["env"]
            self.assertEqual(json.loads((batch / "job.json").read_text()), job)

    def test_idle_stop_respects_active_transfer(self):
        with (
            tempfile.TemporaryDirectory() as tmp,
            patch.object(worker, "ROOT", Path(tmp)),
            patch.object(worker.subprocess, "run") as poweroff,
        ):
            activity = Path(tmp) / "activity"
            activity.touch()
            worker.idle_stop(activity, 600)
            poweroff.assert_not_called()
            with (Path(tmp) / "transfer").open("a") as transfer:
                worker.fcntl.flock(transfer, worker.fcntl.LOCK_SH)
                worker.idle_stop(activity, 0)
                poweroff.assert_not_called()
            worker.idle_stop(activity, 0)
            poweroff.assert_called_once_with(
                ["sudo", "-n", "/usr/bin/systemctl", "poweroff"], check=True
            )
            self.assertTrue((Path(tmp) / "stopping").exists())

    def test_cache_is_an_independent_copy(self):
        with (
            tempfile.TemporaryDirectory() as tmp,
            patch.object(worker, "ROOT", Path(tmp)),
            patch.object(worker, "INCOMING", Path(tmp) / "incoming"),
        ):
            worker.INCOMING.mkdir()
            key = "a" * 24
            cache = Path(tmp) / "snapshots" / key
            cache.mkdir(parents=True)
            (cache / "file").write_text("first")
            worker.submit("begin", key, key)
            copy = worker.INCOMING / key / "src" / "file"
            self.assertEqual(copy.read_text(), "first")
            copy.write_text("second")
            self.assertEqual((cache / "file").read_text(), "first")

    def test_browser_stack(self):
        browser = {"args": ["npx", "playwright", "test"]}
        worker.prepare(browser)
        self.assertTrue(browser["npm"])
        self.assertEqual(browser["cores"], 8)
        docker = {"args": ["docker", "compose", "up"]}
        worker.prepare(docker)
        queue = [(1, browser, "one"), (2, docker, "two"), (3, {}, "three")]
        plan = worker.schedule(queue, 8, 32, 60000, 50000, {})
        self.assertEqual([row[3] for row in plan], [0, None, 1])


class QueueChangesTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for name, value in [
            ("ROOT", self.root),
            ("JOBS", self.root / "jobs"),
            ("WORK", self.root / "work"),
            ("CANCEL_GRACE", 1),
        ]:
            patcher = patch.object(worker, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        worker.JOBS.mkdir()

    def batch(self, key, parts=("main",), args=("true",), **more):
        batch = worker.JOBS / key
        (batch / "results").mkdir(parents=True)
        (batch / "src").mkdir()
        job = {"parts": list(parts), "args": list(args), "queued": 1, "wait": 60}
        worker.write(batch / "job.json", {**job, "cwd": ".", **more})
        return batch

    def test_cancel_ends_waiting_parts_at_once(self):
        self.batch("a" * 24, parts=("one", "two"))
        state = worker.cancel("a" * 24)
        self.assertTrue(state["cancelled"])
        self.assertEqual({p["code"] for p in state["parts"].values()}, {130})
        self.assertEqual(list(worker.pending()), [])
        self.assertTrue(worker.show("a" * 24)["done"])
        with self.assertRaises(worker.Refused):
            worker.cancel("b" * 24)

    def test_cancel_stops_the_commands_of_a_running_part(self):
        batch = self.batch("a" * 24, args=("sh", "-c", "sleep 60 & sleep 60"))
        job = json.loads((batch / "job.json").read_text())
        with patch.object(worker, "POD", "runpod"):
            runner = worker.concurrent.futures.ThreadPoolExecutor(1)
            self.addCleanup(runner.shutdown)
            future = runner.submit(worker.run, batch, job, "main", 0, 1)
            deadline = worker.time.time() + 10
            while not worker.processes(batch) and worker.time.time() < deadline:
                worker.time.sleep(0.05)
            worker.cancel("a" * 24)
            future.result(timeout=20)
        self.assertEqual(worker.processes(batch), [])
        self.assertEqual(worker.show("a" * 24)["parts"]["main"]["code"], 130)

    def test_cancel_ends_a_part_that_a_reboot_cut_off(self):
        batch = self.batch("a" * 24)
        (batch / "results/main").mkdir()
        (batch / "results/main/started").touch()
        worker.os.utime(batch / "results/main/started", (1, 1))
        state = worker.cancel("a" * 24)
        self.assertEqual(state["parts"]["main"]["code"], 130)

    def test_a_pod_does_not_run_an_interrupted_part_again(self):
        batch = self.batch("a" * 24, parts=("cut", "waiting"))
        files = batch / "results/cut/files"
        files.mkdir(parents=True)
        (files / "checkpoint").write_text("kept")
        (batch / "results/cut/started").touch()
        worker.end_interrupted()
        self.assertEqual([part for _, _, part in worker.pending()], ["waiting"])
        self.assertEqual(worker.show("a" * 24)["parts"]["cut"]["code"], 125)
        self.assertEqual((files / "checkpoint").read_text(), "kept")

    def test_the_memory_of_a_pod_leaves_out_file_cache(self):
        gib = 1024**3
        for current, stats, field in [
            ("memory.current", "memory.stat", "inactive_file"),
            (
                "memory/memory.usage_in_bytes",
                "memory/memory.stat",
                "total_inactive_file",
            ),
        ]:
            cgroup = self.root / field
            (cgroup / current).parent.mkdir(parents=True)
            (cgroup / current).write_text(str(7 * gib))
            (cgroup / stats).write_text(f"anon 1\n{field} {6 * gib}\n")
            with (
                patch.object(worker, "CGROUP", cgroup),
                patch.dict(worker.os.environ, {"RLOCK_MEMORY_MB": "8192"}),
            ):
                self.assertEqual(worker.capped(65536, 60000), (8192, 7168))
        with (
            patch.object(worker, "CGROUP", self.root / "none"),
            patch.dict(worker.os.environ, {"RLOCK_MEMORY_MB": "8192"}),
        ):
            self.assertEqual(worker.capped(65536, 3000), (8192, 3000))
            self.assertEqual(worker.capped(65536, 60000), (8192, 8192))

    def test_edit_keeps_the_place_in_the_queue(self):
        first = self.batch("a" * 24)
        self.batch("b" * 24)
        worker.os.utime(first / "job.json", (1, 1))
        worker.write(self.root / "status.json", {"cores": 4, "memory_mb": 4096})
        changed = worker.edit("a" * 24, 7200, 1, 64)
        self.assertEqual(
            (changed["wait"], changed["cores"], changed["memory_mb"]), (7200, 1, 64)
        )
        self.assertEqual(worker.queued_order()[0], first)
        # The scheduler keeps 1024 MiB free, so more than the rest would never run.
        for change in [(72 * 3600 + 1,), (-1,), (0, 5), (0, 0, 3073)]:
            with self.assertRaises(worker.Refused):
                worker.edit("a" * 24, *change)
        (first / "results/main").mkdir()
        (first / "results/main/started").touch()
        with self.assertRaises(worker.Refused):
            worker.edit("a" * 24, 60)

    def test_expected_wait_comes_from_parts_that_finished_before(self):
        self.assertIsNone(worker.expected_wait("c" * 24))
        worker.write(self.root / "status.json", {"slots": 1})
        done = self.batch("a" * 24, args=("go", "test"))
        (done / "results/main").mkdir()
        worker.write(done / "results/main/result.json", {"code": 0, "seconds": 600})
        worker.write(done / "results/done.json", {"code": 0})
        self.batch("b" * 24, parts=("x", "y"), args=("go", "test"))
        self.batch("c" * 24, args=("go", "test"))
        self.assertEqual(worker.expected_wait("c" * 24), 1200)
        self.assertEqual(worker.expected_wait("b" * 24), 0)

    def test_a_folder_that_cannot_be_removed_does_not_stop_the_next_job(self):
        batch = self.batch("a" * 24, args=("sh", "-c", "ls .."))
        (self.root / "tools").mkdir()
        stuck = worker.WORK / "slot-0/src/build"
        stuck.mkdir(parents=True)
        (stuck / "made-by-a-container").touch()
        stuck.chmod(0o500)
        self.addCleanup(
            lambda: [p.chmod(0o700) for p in worker.WORK.glob("*/src/build")]
        )
        with patch.object(worker, "POD", "runpod"):
            job = json.loads((batch / "job.json").read_text())
            worker.run(batch, job, "main", 0, 1)
        result = json.loads((batch / "results/main/result.json").read_text())
        log = (batch / "results/main/run.log").read_text()
        self.assertEqual((result["code"], log.split()), (0, ["own", "src", "tmp"]))

    def test_a_pod_runs_without_database_services(self):
        batch = self.batch(
            "a" * 24,
            args=("sh", "-c", 'echo "$RLOCK_WORKER-${DATABASE_URL:-none}"'),
        )
        (self.root / "tools").mkdir()
        with (
            patch.object(worker, "POD", "runpod"),
            patch.dict(worker.os.environ, {"DATABASE_URL": ""}),
        ):
            job = json.loads((batch / "job.json").read_text())
            worker.run(batch, job, "main", 0, 1)
        self.assertEqual(
            (batch / "results/main/run.log").read_text(), "runpod-none\n"
        )

    def test_programs_that_jobs_add_come_after_the_others(self):
        batch = self.batch("a" * 24, args=("sh", "-c", "ls -d .; only-there"))
        (self.root / "tools").mkdir()
        for name, said in [("ls", "planted"), ("only-there", "found")]:
            tool = self.root / "tools" / name
            tool.write_text(f"#!/bin/sh\necho {said}\n")
            tool.chmod(0o755)
        with patch.object(worker, "POD", "runpod"):
            job = json.loads((batch / "job.json").read_text())
            worker.run(batch, job, "main", 0, 1)
        self.assertEqual((batch / "results/main/run.log").read_text(), ".\nfound\n")

    def test_a_job_has_its_own_folder_for_programs(self):
        (self.root / "tools").mkdir()
        for folder, said in [(self.root / "tools", "with checkpoints"), (self.root, "stock")]:
            (folder / "gremlins").write_text(f"#!/bin/sh\necho {said}\n")
            (folder / "gremlins").chmod(0o755)
        own = '"$NPM_CONFIG_PREFIX/bin/own"'
        script = f"gremlins; own || {{ echo echo own >{own}; chmod +x {own}; own; }}"
        for batch in [self.batch(c * 24, args=("sh", "-c", script)) for c in "ab"]:
            with (
                patch.object(worker, "POD", "runpod"),
                patch.dict(
                    worker.os.environ, PATH=f"{self.root}:{worker.os.environ['PATH']}"
                ),
            ):
                job = json.loads((batch / "job.json").read_text())
                worker.run(batch, job, "main", 0, 1)
            said = (batch / "results/main/run.log").read_text().splitlines()
            self.assertEqual((said[0], said[-1]), ("with checkpoints", "own"))
            self.assertIn("not found", said[1])

    def test_a_pod_stops_itself_and_tries_again_if_it_cannot(self):
        activity = self.root / "activity"
        activity.touch()
        with (
            patch.object(worker, "POD", "runpod"),
            patch.object(worker, "stop_pod", return_value=False) as stop,
        ):
            worker.idle_stop(activity, 0)
            stop.assert_called_once_with()
        self.assertFalse((self.root / "stopping").exists())


FAKE_DOCKER = """#!/bin/sh
echo "$*" >> "$DOCKER_LOG"
case "$*" in
 "container ls -aq --no-trunc") echo c1 ;;
 "image ls -q --no-trunc") printf 'built\\npulled\\nbuilt\\n' ;;
 "image inspect"*) printf '0 built\\n1 pulled\\n' ;;
 "$DOCKER_FAILS") exit 1 ;;
esac
"""


Disk = namedtuple("Disk", "total used free")


class FullDiskTest(unittest.TestCase):
    batch = QueueChangesTest.batch

    def setUp(self):
        QueueChangesTest.setUp(self)
        self.free = 50 * 1024**3
        self.builds = self.root / "builds"
        (self.builds / "ab").mkdir(parents=True)
        for target, name, value in [
            (worker, "INCOMING", self.root / "incoming"),
            (worker, "BUILDS", self.builds),
            (worker, "full", {"at": 0.0, "cleaned": 0.0, "emptied": 0.0}),
            (worker.shutil, "disk_usage", lambda _: Disk(86 * 1024**3, 0, self.free)),
        ]:
            patcher = patch.object(target, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)

    def build(self, name, hours, folder=False):
        path = self.builds / "ab" / name
        if folder:
            path.mkdir()
            (path / "program").write_bytes(b"x")
        else:
            path.write_bytes(b"x")
        used = worker.time.time() - hours * 3600
        worker.os.utime(path, (used, used))
        return path

    def left(self):
        return sorted(p.name for p in (self.builds / "ab").iterdir())

    def serve(self, turns):
        def sleep(_):
            nonlocal turns
            turns -= 1
            if turns < 0:
                raise KeyboardInterrupt
            real_sleep(0.02)

        real_sleep = worker.time.sleep
        with (
            patch.object(worker, "usage", lambda: (1, 1, 64000, 60000)),
            patch.object(worker.time, "sleep", sleep),
            patch.object(worker, "idle_stop"),
            patch.object(worker, "POD", "pod"),
            patch.object(worker, "adopt_image_environment"),
            patch.object(
                worker.Path,
                "read_text",
                lambda path, *a, real=Path.read_text, **k: (
                    "1.0 1.0" if str(path) == "/proc/uptime" else real(path, *a, **k)
                ),
            ),
            self.assertRaises(KeyboardInterrupt),
        ):
            worker.serve(4, 600)

    def failing(self, name, times):
        real = worker.write

        def write(path, value):
            nonlocal times
            if path.name == name and times > 0:
                times -= 1
                raise OSError(errno.ENOSPC, "No space left on device")
            real(path, value)

        return patch.object(worker, "write", write)

    def test_the_scheduler_goes_on_after_a_full_disk(self):
        for name in ("status.json", "result.json", "done.json"):
            with self.subTest(name):
                key = name[0] * 24
                batch = self.batch(key, queued=worker.time.time())
                with self.failing(name, 3):
                    self.serve(60)
                self.assertEqual(
                    json.loads((batch / "results/done.json").read_text()), {"code": 0}
                )
                self.assertTrue((worker.ROOT / "status.json").exists())

    def test_another_error_still_ends_the_scheduler(self):
        with (
            patch.object(worker, "write", side_effect=OSError(errno.EIO, "broken")),
            self.assertRaises(OSError),
        ):
            self.serve(5)

    def test_a_command_runs_once_when_its_result_cannot_be_saved(self):
        command = ("sh", "-c", f"echo x >>{self.root}/runs")
        batch = self.batch("a" * 24, args=command, queued=worker.time.time())
        with self.failing("result.json", 3):
            self.serve(60)
        self.assertEqual((self.root / "runs").read_text(), "x\n")
        self.assertTrue((batch / "results/done.json").exists())

    def test_old_build_results_go_first(self):
        self.build("old-d", 9)
        self.build("folder-d", 8, folder=True)
        self.build("used-a", 1)
        self.build("README", 9)
        for free, want in [
            (50, ["README", "folder-d", "old-d", "used-a"]),
            (15, ["README", "used-a"]),
        ]:
            with self.subTest(free=free):
                self.free = free * 1024**3
                worker.make_room({"running": 1})
                self.assertEqual(self.left(), want)

    def test_cleaning_stops_when_there_is_enough_room(self):
        self.build("older-d", 9)
        self.build("old-d", 8)
        self.free = 15 * 1024**3
        with patch.object(worker, "held_bytes", return_value=30 * 1024**3):
            worker.make_room({})
        self.assertEqual(self.left(), ["old-d"])

    def test_an_idle_worker_without_room_drops_every_build_result(self):
        self.build("used-a", 0)
        self.free = 1024**3
        answers = {"ps": ["one", "two"]}
        with patch.object(
            worker, "docker", side_effect=lambda *args: answers.get(args[0], [])
        ) as docker:
            with patch.object(worker.shutil, "which", return_value="docker"):
                worker.make_room({"running": 1})
                self.assertEqual(self.left(), ["used-a"])
                docker.assert_not_called()
                worker.make_room({})
        self.assertEqual(self.left(), [])
        self.assertEqual(
            [call.args for call in docker.call_args_list],
            [
                ("ps", "-aq"),
                ("rm", "-f", "-v", "one", "two"),
                ("system", "prune", "-f", "--volumes"),
            ],
        )

    def test_jobs_wait_for_room_only_while_others_run(self):
        self.free = 1024**3
        for active, want in [({"running": 1}, True), ({}, False)]:
            with self.subTest(active=active):
                self.assertEqual(worker.must_wait(active), want)
        self.free = 30 * 1024**3
        self.assertFalse(worker.must_wait({"running": 1}))

    def test_a_failed_job_says_that_the_disk_was_full(self):
        for key, code, at, told in [
            ("a", 1, 0, True),
            ("b", 0, 0, False),
            ("c", 1, -3600, False),
        ]:
            with self.subTest(key):
                command = ("sh", "-c", f"sleep 0.1; exit {code}")
                batch = self.batch(key * 24, args=command, carried=True)
                worker.full["at"] = worker.time.time() + at + 0.05
                job = json.loads((batch / "job.json").read_text())
                worker.run(batch, job, "main", 0, 1)
                log = (batch / "results/main/run.log").read_text()
                self.assertEqual("disk of this worker was full" in log, told)


class CarriedTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        for name, value in [
            ("ROOT", self.root),
            ("JOBS", self.root / "jobs"),
            ("INCOMING", self.root / "incoming"),
            ("WORK", self.root / "work"),
            ("CANCEL_GRACE", 1),
            ("POD", "runpod"),
        ]:
            patcher = patch.object(worker, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        worker.JOBS.mkdir()
        worker.INCOMING.mkdir()

    def run_job(self, script, files, **more):
        batch = worker.JOBS / ("a" * 24)
        (batch / "results").mkdir(parents=True)
        for name, body in files.items():
            path = batch / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text(body)
        (batch / "src").mkdir(exist_ok=True)
        job = {
            "parts": ["main"],
            "args": ["sh", "-ec", script],
            "cwd": "src",
            "carried": True,
            **more,
        }
        worker.write(batch / "job.json", job)
        worker.run(batch, job, "main", 0, 1)
        output = batch / "results/main"
        code = json.loads((output / "result.json").read_text())["code"]
        return output, code

    def test_a_carried_job_has_a_folder_of_its_own(self):
        output, code = self.run_job(
            "pwd; cat ../root/tmp/x/in; echo $GOFLAGS; git rev-parse --show-toplevel",
            {"src/a": "1", "root/tmp/x/in": "outside\n"},
            env={"GOFLAGS": "-trimpath", "RLOCK_PART": "no"},
        )
        home = (worker.WORK / ("job-" + "a" * 24)).resolve()
        self.assertEqual(code, 0)
        self.assertEqual(
            (output / "run.log").read_text().splitlines(),
            [str(home / "src"), "outside", "-trimpath", str(home / "src")],
        )
        self.assertFalse(home.exists())

    def test_only_a_command_that_started_has_taken_time(self):
        for name, args, code, started in [
            ("passes", ["true"], 0, True),
            ("ends like a busy worker", ["sh", "-c", "exit 75"], 75, True),
            ("ends like a broken worker", ["sh", "-c", "exit 125"], 125, True),
            ("spoils the way back", ["sh", "-c", "echo x >f; chmod 0 f"], 125, True),
            ("is not there", ["no-such-program"], 125, False),
        ]:
            with self.subTest(name):
                output, got = self.run_job("", {}, args=args)
                result = json.loads((output / "result.json").read_text())
                self.assertEqual((got, result["seconds"] > 0), (code, started))
                worker.shutil.rmtree(worker.JOBS / ("a" * 24))

    def test_a_carried_job_returns_what_it_changed(self):
        output, code = self.run_job(
            "echo two > edited; rm gone; touch same; mkdir -p new node_modules/x;"
            " echo n > new/file; echo n > node_modules/x/y; echo l > noise.log;"
            " echo o > ../root/tmp/x/out; exit 3",
            {
                "src/edited": "1",
                "src/gone": "1",
                "src/kept": "1",
                "src/same": "1",
                "src/.gitignore": "*.log\n",
                "root/tmp/x/in": "1",
            },
        )
        self.assertEqual(code, 3)
        changes = json.loads((output / "changes.json").read_text())
        self.assertEqual(
            changes,
            {
                "Changed": ["root/tmp/x/out", "src/edited", "src/new/file", "src/same"],
                "Deleted": ["src/gone"],
                "Unchecked": [],
                "omitted": "",
            },
        )
        self.assertEqual((output / "returned/src/edited").read_text(), "two\n")
        self.assertEqual((output / "returned/root/tmp/x/out").read_text(), "o\n")
        self.assertFalse((output / "returned/src/noise.log").exists())

    def test_a_carried_job_gets_no_database(self):
        with (
            patch.object(worker, "POD", ""),
            patch.dict(worker.os.environ, clear=False),
        ):
            for name in ("DATABASE_URL", "DB_PORT"):
                worker.os.environ.pop(name, None)
            output, code = self.run_job("echo ${DATABASE_URL-none} ${DB_PORT-none}", {})
        self.assertEqual(code, 0)
        self.assertEqual((output / "run.log").read_text(), "none none\n")

    def test_a_cancelled_job_does_not_count_as_passed(self):
        stop = worker.JOBS / ("a" * 24) / "cancel"
        _, code = self.run_job(f"touch '{stop}'; exit 0", {})
        self.assertEqual(code, worker.CANCELLED)

    def test_too_many_changes_are_left_out(self):
        for name, most in [("MOST_RETURNED", 1), ("MOST_RETURNED_BYTES", 3)]:
            with self.subTest(name=name), patch.object(worker, name, most):
                output, _ = self.run_job("echo 1 > a; echo 2 > b", {})
                changes = json.loads((output / "changes.json").read_text())
                self.assertIn("too many", changes["omitted"])
                self.assertEqual(changes["Changed"], [])
                self.assertFalse((output / "returned").exists())
                worker.shutil.rmtree(worker.JOBS / ("a" * 24))

    def test_a_failed_check_for_ignored_files_is_reported(self):
        files = {"src/.gitignore": "*.log\n"}
        script = "echo 1 > ':(x'; echo 2 > a.log; echo 3 > b.txt"
        output, _ = self.run_job(script, files)
        changes = json.loads((output / "changes.json").read_text())
        self.assertEqual(changes["Changed"], ["src/:(x", "src/b.txt"])
        self.assertEqual(changes["Unchecked"], [])
        worker.shutil.rmtree(worker.JOBS / ("a" * 24))
        output, _ = self.run_job(f"{script}; rm -rf .git", files)
        changes = json.loads((output / "changes.json").read_text())
        self.assertEqual(changes["Unchecked"], ["src"])

    def test_other_jobs_return_nothing(self):
        output, code = self.run_job("echo 1 > a", {}, carried=False, cwd=".")
        self.assertEqual(code, 0)
        self.assertFalse((output / "changes.json").exists())

    def test_carried_jobs_keep_what_the_mac_asked_for(self):
        job = {"carried": True, "args": ["npx", "playwright", "test"], "cores": 3}
        worker.prepare(job)
        self.assertEqual(job.get("resource"), None)
        self.assertEqual(job["cores"], 3)
        self.assertFalse(job["npm"])

    def test_withdraw_stops_a_late_submission(self):
        key = "a" * 24
        (worker.INCOMING / key).mkdir()
        self.assertEqual(worker.withdraw(key), {"held": False})
        with (
            patch.object(worker.sys, "stdin", io.StringIO('{"args": ["true"]}')),
            self.assertRaises(FileNotFoundError),
        ):
            worker.submit("submit", key)
        self.assertEqual(list(worker.JOBS.iterdir()), [])

    def test_withdraw_cancels_a_job_that_arrived(self):
        key = "a" * 24
        (worker.INCOMING / key / "src").mkdir(parents=True)
        with patch.object(
            worker.sys,
            "stdin",
            io.StringIO('{"args": ["true"], "parts": ["main"], "wait": 9}'),
        ):
            worker.submit("submit", key)
        self.assertEqual(worker.withdraw(key), {"held": True})
        self.assertTrue((worker.JOBS / key / "cancel").exists())
        self.assertEqual(worker.withdraw(key), {"held": True})

    def test_status_names_what_is_held(self):
        active = {
            (1, "a"): (0, 2, 2048, "host-ports", None),
            (2, "a"): (1, 2, 2048, None, None),
        }
        self.assertEqual(worker.held(active), ["host-ports"])

    def test_tools_are_the_programs_on_the_path(self):
        bin = self.root / "bin"
        bin.mkdir()
        (bin / "golangci-lint").touch(0o755)
        (bin / "notes").touch(0o644)
        with patch.dict(worker.os.environ, PATH=f"{bin}:/missing"):
            self.assertEqual(worker.tools(), ["golangci-lint"])


class RemovalTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.home = Path(tmp.name) / "home"
        self.root = self.home / "queue"
        for name, value in [
            ("ROOT", self.root),
            ("JOBS", self.root / "jobs"),
            ("INCOMING", self.root / "incoming"),
            ("boot_id", lambda: "this boot"),
        ]:
            patcher = patch.object(worker, name, value)
            patcher.start()
            self.addCleanup(patcher.stop)
        worker.JOBS.mkdir(parents=True)
        worker.INCOMING.mkdir()
        tools = Path(tmp.name) / "tools"
        tools.mkdir()
        (tools / "docker").write_text(FAKE_DOCKER)
        (tools / "docker").chmod(0o755)
        self.log = Path(tmp.name) / "docker.log"
        env = patch.dict(
            worker.os.environ,
            PATH=f"{tools}:{worker.os.environ['PATH']}",
            DOCKER_LOG=str(self.log),
            DOCKER_FAILS="none",
        )
        env.start()
        self.addCleanup(env.stop)

    def batch(self, key, done):
        (worker.JOBS / key / "results").mkdir(parents=True)
        worker.write(worker.JOBS / key / "job.json", {"parts": ["main"]})
        if done:
            worker.write(worker.JOBS / key / "results/done.json", {"code": 0})
        return key

    def test_drain_refuses_unfinished_work(self):
        self.batch("a" * 24, True)
        running = self.batch("b" * 24, False)
        with self.assertRaisesRegex(worker.Refused, "1 unfinished"):
            worker.drain()
        self.assertFalse((self.root / "draining").exists())
        worker.write(worker.JOBS / running / "results/done.json", {"code": 0})
        for _ in range(2):
            self.assertEqual(
                worker.drain(),
                {"batches": ["a" * 24, "b" * 24], "cancelled": []},
            )
        self.assertTrue((self.root / "draining").exists())

    def test_drain_waits_for_an_upload(self):
        upload = worker.INCOMING / ("c" * 24)
        upload.mkdir()
        with self.assertRaisesRegex(worker.Refused, "upload"):
            worker.drain()
        old = worker.time.time() - 601
        worker.os.utime(upload, (old, old))
        worker.drain()

    def test_submit_after_drain_is_refused(self):
        worker.drain()
        for action in ("begin", "submit"):
            with (
                self.subTest(action=action),
                self.assertRaisesRegex(worker.Refused, "being removed"),
            ):
                worker.submit(action, "d" * 24)
        self.assertEqual(list(worker.INCOMING.iterdir()), [])

    def test_forced_drain_cancels(self):
        self.batch("a" * 24, True)
        self.batch("b" * 24, False)

        def cancel(key):
            self.assertTrue((self.root / "draining").exists())
            self.assertEqual(key, "b" * 24)

        with patch.object(worker, "cancel", side_effect=cancel) as called:
            self.assertEqual(
                worker.drain(force=True),
                {"batches": ["a" * 24], "cancelled": ["b" * 24]},
            )
        called.assert_called_once()

    def test_a_job_that_ends_during_a_forced_drain_has_results(self):
        self.batch("b" * 24, False)
        with patch.object(worker, "cancel", side_effect=worker.Refused("finished")):
            self.assertEqual(
                worker.drain(force=True), {"batches": ["b" * 24], "cancelled": []}
            )

    def test_the_marker_outlives_a_restart_but_not_a_reboot(self):
        worker.drain()
        worker.forget_drain()
        self.assertTrue((self.root / "draining").exists())
        with patch.object(worker, "boot_id", lambda: "next boot"):
            worker.forget_drain()
        self.assertFalse((self.root / "draining").exists())

    def test_scrub_removes_what_docker_built(self):
        worker.drain()
        worker.scrub()
        self.assertEqual(
            [
                line
                for line in self.log.read_text().splitlines()
                if " ls " not in line and "inspect" not in line
            ],
            [
                "container rm -f c1",
                "image rm -f built",
                "image prune -f",
                "volume prune -af",
                "network prune -f",
                "builder prune -af",
            ],
        )

    def test_scrub_fails_loudly(self):
        with self.assertRaisesRegex(worker.Refused, "drain"):
            worker.scrub()
        worker.drain()
        with (
            patch.dict(worker.os.environ, DOCKER_FAILS="builder prune -af"),
            self.assertRaises(worker.subprocess.CalledProcessError),
        ):
            worker.scrub()


STUBS = {
    "shutdown": 'echo "shutdown $*" >> "$LOG"',
    "systemctl": 'echo "systemctl $*" >> "$LOG"',
    "lsblk": "echo nvme0n1 vol0aaa; echo nvme1n1 vol0bbb",
    "mkfs.ext4": 'echo "mkfs $*" >> "$LOG"',
    "mount": 'echo "mount $*" >> "$LOG"',
    "umount": 'echo "umount $*" >> "$LOG"',
    "chown": 'echo "chown $*" >> "$LOG"',
}


class SealTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.dir = Path(tmp.name)
        for name in ("home", "copy", "tools"):
            (self.dir / name).mkdir()
        for name, body in STUBS.items():
            tool = self.dir / "tools" / name
            tool.write_text(f"#!/bin/sh\n{body}\n")
            tool.chmod(0o755)
        bootstrap = (Path(__file__).parent / "bootstrap.sh").read_text()
        script = bootstrap.split("/usr/local/sbin/rlock-seal <<'EOF'\n")[1]
        self.script = (
            script.split("\nEOF\n")[0]
            .replace("/home/rlock", str(self.dir / "home"))
            .replace("/mnt", str(self.dir / "copy"))
        )
        self.log = self.dir / "log"
        self.log.touch()

    def seal(self, minutes, volume="vol-0bbb"):
        path = f"{self.dir / 'tools'}:{worker.os.environ['PATH']}"
        return worker.subprocess.run(
            ["bash", "-c", self.script, "rlock-seal", minutes, volume],
            env={**worker.os.environ, "PATH": path, "LOG": str(self.log)},
            capture_output=True,
            text=True,
        )

    def test_a_wrong_time_changes_nothing(self):
        for minutes in ("abc", "0", "31", "999", "100000", ""):
            with self.subTest(minutes=minutes):
                self.assertNotEqual(self.seal(minutes).returncode, 0)
                self.assertEqual(self.log.read_text(), "")

    def test_only_the_named_disk_is_formatted(self):
        for volume in ("vol-0ccc", "vol-", "nvme1n1", ""):
            with self.subTest(volume=volume):
                self.assertNotEqual(self.seal("30", volume).returncode, 0)
                self.assertEqual(self.log.read_text(), "")

    @unittest.skipUnless(worker.sys.platform == "linux", "needs GNU cp")
    def test_only_downloads_are_copied(self):
        kept = [
            ".npm/_cacache/a",
            ".cache/ms-playwright/b",
            "go/pkg/mod/c",
            ".docker-data/d",
        ]
        rest = [
            ".rlock-tools/bin/uv",
            "queue/tools/gremlins",
            ".npm/_logs/x",
            ".cache/go-build/x",
            "project/x.go",
            "queue/jobs/one/src/x.go",
            ".bash_history",
        ]
        for name in kept + rest:
            path = self.dir / "home" / name
            path.parent.mkdir(parents=True, exist_ok=True)
            path.write_text("x")
        done = self.seal("30")
        self.assertEqual(done.returncode, 0, done.stderr)
        copy = self.dir / "copy"
        self.assertEqual(
            sorted(str(p.relative_to(copy)) for p in copy.rglob("*") if p.is_file()),
            sorted(kept),
        )
        self.assertEqual(
            self.log.read_text().splitlines(),
            [
                "shutdown -h +30",
                "systemctl stop rlock docker.socket docker",
                "mkfs -q -F -m 1 /dev/nvme1n1",
                f"mount /dev/nvme1n1 {copy}",
                f"chown rlock:rlock {copy}",
                f"umount {copy}",
            ],
        )

    @unittest.skipUnless(worker.sys.platform == "linux", "needs GNU cp")
    def test_missing_downloads_are_fine(self):
        done = self.seal("30")
        self.assertEqual(done.returncode, 0, done.stderr)


class StartScriptTest(unittest.TestCase):
    def test_a_kept_worker_gets_every_part(self):
        with tempfile.TemporaryDirectory() as tmp:
            (Path(tmp) / "worker.pub").write_text("ssh-ed25519 " + "A" * 68)
            cfg = {"slots": 24, "idle_seconds": 600}
            script = gzip.decompress(bootstrap.user_data(Path(tmp), cfg, True))
        self.assertEqual(re.findall(r"^@[A-Z]+@$", script.decode(), re.M), [])


class CheckpointWrapperTest(unittest.TestCase):
    @unittest.skipIf(Path("/usr/local/bin/gremlins").exists(), "has gremlins")
    def test_other_commands_go_to_the_stock_program(self):
        source = Path(__file__).parent / "gremlins/runner.py"
        spec = importlib.util.spec_from_file_location("runner", source)
        runner = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(runner)
        with tempfile.TemporaryDirectory() as home:
            stock = Path(home) / "go/bin/gremlins"
            own = Path(home) / "queue/tools/gremlins"
            for program in (stock, own):
                program.parent.mkdir(parents=True)
                program.touch(0o755)
            env = {"HOME": home, "PATH": f"{own.parent}:/usr/bin"}
            with (
                patch.dict(worker.os.environ, env),
                patch.object(runner.os, "execv", side_effect=SystemExit) as started,
                self.assertRaises(SystemExit),
            ):
                runner.launch(["version"])
        self.assertEqual(
            [str(part) for part in started.call_args_list[0].args[:1]], [str(stock)]
        )
