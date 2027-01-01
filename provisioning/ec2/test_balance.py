import hashlib
import io
import json
import tarfile
import tempfile
import unittest
from pathlib import Path
from unittest.mock import patch

import balance
import move


class BalanceTest(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.key = "a" * 24
        self.src = self.root / "b/jobs" / self.key
        self.dst = self.root / "a/jobs" / self.key
        self.stage = self.root / "a/incoming" / ("move-" + "b" * 24)
        self.routes = self.root / "ec2/routes"
        self.routes.mkdir(parents=True)
        snapshot = hashlib.sha256(b"/checkout").hexdigest()[:24]
        self.job = {
            "args": ["go", "test"],
            "snapshot": snapshot,
            "parts": ["one", "two", "three", "four"],
            "cores": 2,
            "memory_mb": 2048,
            "queued": 1,
            "movable": True,
        }
        move.write(self.routes / (self.key + ".json"), {"b": self.job["parts"]})
        (self.root / "batches").mkdir()
        self.record = self.root / "batches" / (self.key + ".json")
        self.sent = {"root": "/checkout", "command": "go test"}
        self.sent["parts"] = self.job["parts"]
        move.write(self.record, self.sent)
        self.peers = {n: {"projects": [snapshot], "name": n} for n in "ab"}
        for node in "ab":
            state = self.root / node
            (state / "jobs").mkdir(parents=True)
            (state / "incoming").mkdir()
            move.write(
                state / "status.json",
                {
                    "queued": 0 if node == "a" else 4,
                    "slots": 4,
                    "cores": 4,
                    "memory_mb": 9000,
                    "running": 0,
                },
            )
        (self.src / "results").mkdir(parents=True)
        move.write(self.src / "job.json", self.job)

    def choose(self):
        states = {n: move.inventory(self.root / n) for n in "ab"}
        with patch("balance.secrets.token_hex", return_value="b" * 24):
            return balance.plan(states, self.peers, {}, self.routes)

    def test_only_eligible_work(self):
        self.assertEqual(self.choose()["parts"], ["three", "four"])
        for fields in (
            {"movable": False},
            {"resource": "port"},
            {"cores": 8},
            {"memory_mb": 8192},
        ):
            with self.subTest(fields=fields):
                move.write(self.src / "job.json", dict(self.job, **fields))
                self.assertIsNone(self.choose())
        move.write(self.src / "job.json", self.job)
        self.peers["a"]["projects"] = []
        self.assertIsNone(self.choose())
        self.peers["a"]["projects"] = [self.job["snapshot"]]
        (self.routes / (self.key + ".collect")).touch()
        self.assertIsNone(self.choose())

    def test_rebalances_large_backlog_but_leaves_near_even_queues(self):
        states = {n: move.inventory(self.root / n) for n in "ab"}
        states["a"]["queued"] = 10
        states["b"]["queued"] = 12
        self.assertIsNone(balance.plan(states, self.peers, {}, self.routes))
        states["b"]["queued"] = 14
        task = balance.plan(states, self.peers, {}, self.routes)
        self.assertEqual(task["parts"], ["three", "four"])

    def test_race_before_cutover(self):
        task = self.choose()
        for path in [
            self.src / "results/four",
            self.root / "b/checkpoints" / self.key / "four",
        ]:
            path.mkdir(parents=True)
            self.assertFalse(move.release(self.root / "b", self.src, task))
            self.assertEqual(move.read(self.src / "job.json"), self.job)
            path.rmdir()

    def test_resume_after_each_lost_reply(self):
        task = self.choose()
        (self.stage / "results").mkdir(parents=True)
        (self.stage / "src").mkdir()
        (self.dst / "results/old").mkdir(parents=True)
        move.write(self.dst / "job.json", dict(self.job, parts=["old"]))
        move.write(self.dst / "results/done.json", {"code": 0})
        move.write(self.dst / "results/old/result.json", {"code": 0})
        move.write(
            self.stage / "job.json",
            dict(self.job, parts=task["parts"], received=task["token"]),
        )
        journal = self.routes / (self.key + ".moving")
        task["route"]["a"] = ["old"]
        move.write(journal.with_suffix(".json"), task["route"])
        move.write(journal, task)

        def rpc(peer, action, t):
            result = move.command(self.root / peer["name"], action, t)
            if action in fail:
                fail.remove(action)
                raise ConnectionError
            return result

        fail = ["release", "activate"]
        with patch("balance.remote", rpc):
            for _ in range(2):
                with self.assertRaises(ConnectionError):
                    balance.finish(self.peers, journal)
                self.assertTrue(journal.exists())
            balance.finish(self.peers, journal)
        self.assertFalse(journal.exists())
        self.assertFalse((self.dst / "results/done.json").exists())
        self.assertTrue((self.dst / "results/old/result.json").exists())
        route = json.loads(journal.with_suffix(".json").read_text())
        self.assertEqual(route, {"b": ["one", "two"], "a": ["old", "three", "four"]})
        for node, path in [("a", self.dst), ("b", self.src)]:
            self.assertEqual(route[node], move.read(path / "job.json")["parts"])

    def test_zero_parts_or_active_target_prevent_transfer(self):
        states = {n: move.inventory(self.root / n) for n in "ab"}
        states["a"]["batches"][self.key] = self.job
        self.assertIsNone(balance.plan(states, self.peers, {}, self.routes))
        states["a"]["batches"].clear()
        states["b"]["batches"][self.key]["waiting"] = []
        self.assertIsNone(balance.plan(states, self.peers, {}, self.routes))

    def test_only_work_that_was_sent_from_here(self):
        for name, job, sent in [
            ("no record", {}, None),
            ("another command", {"args": ["sh", "-c", "x"]}, self.sent),
            ("another project", {}, dict(self.sent, root="/elsewhere")),
            ("another part", {"parts": ["one", "two", "three", "five"]}, self.sent),
        ]:
            with self.subTest(name):
                self.record.unlink(missing_ok=True)
                if sent:
                    move.write(self.record, sent)
                move.write(self.src / "job.json", dict(self.job, **job))
                self.assertIsNone(self.choose())

    def test_a_listed_batch_of_an_older_version_needs_no_record(self):
        self.record.unlink()
        states = {n: move.inventory(self.root / n) for n in "ab"}
        settings = {"legacy": [self.key]}
        task = balance.plan(states, self.peers, settings, self.routes)
        self.assertEqual(task["parts"], ["three", "four"])

    def test_the_command_that_arrives_must_be_the_one_that_was_sent(self):
        task = self.choose()
        move.write(self.src / "job.json", dict(self.job, args=["sh", "-c", "x"]))
        (self.src / "src").mkdir()
        archive = io.BytesIO()
        with tarfile.open(mode="w:gz", fileobj=archive) as tar:
            for name in ("job.json", "src"):
                tar.add(self.src / name, arcname=name)
        archive.seek(0)
        with (
            patch.object(move.sys, "stdin", io.TextIOWrapper(archive)),
            self.assertRaisesRegex(ValueError, "manifest mismatch"),
        ):
            move.receive(self.root / "a", self.stage, self.dst, task)

    def test_release_refuses_unmarked_running_work(self):
        task = self.choose()
        move.write(self.root / "b/status.json", {"running": 1})
        self.assertFalse(move.release(self.root / "b", self.src, task))
        self.assertEqual(move.read(self.src / "job.json"), self.job)

    def test_missing_route_defaults_to_primary(self):
        self.routes.joinpath(self.key + ".json").unlink()
        states = {n: move.inventory(self.root / n) for n in ("a", "b")}
        self.assertIsNone(balance.plan(states, self.peers, {}, self.routes))
        task = balance.plan(
            {"a": states["b"], "b": states["a"]}, self.peers, {}, self.routes
        )
        self.assertEqual(
            balance.reroute(task["route"], task),
            {"a": ["one", "two"], "b": ["three", "four"]},
        )

    def test_first_arrival_keeps_the_original_queue_deadline(self):
        task = self.choose()
        (self.stage / "results").mkdir(parents=True)
        (self.stage / "src").mkdir()
        move.write(
            self.stage / "job.json",
            dict(self.job, parts=task["parts"], received=task["token"]),
        )
        move.activate(self.stage, self.dst, task)
        move.activate(self.stage, self.dst, task)
        job = move.read(self.dst / "job.json")
        self.assertEqual(job["queued"], self.job["queued"])
        self.assertEqual(job["parts"], task["parts"])
