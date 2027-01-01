import json
import unittest
from pathlib import Path
from tempfile import TemporaryDirectory

import mutation_cache as cache


def sample():
    return {
        "framework": {"name": "StrykerJS", "version": "10.3.0"},
        "schemaVersion": "1.0",
        "config": {"testRunner": "vitest", "coverageAnalysis": "perTest"},
        "testFiles": {
            "test.ts": {
                "source": "check()",
                "tests": [
                    {
                        "id": "0",
                        "name": "check",
                        "location": {"start": {"line": 1, "column": 1}},
                    }
                ],
            }
        },
        "files": {
            "app.ts": {
                "source": "a > 0",
                "mutants": [
                    {"id": str(i), "status": status, "static": False, "killedBy": ["0"]}
                    for i, status in enumerate(
                        [
                            "Killed",
                            "Survived",
                            "NoCoverage",
                            "RuntimeError",
                            "Timeout",
                            "Ignored",
                        ]
                    )
                ],
            }
        },
    }


class CacheTest(unittest.TestCase):
    def test_import_requires_current_source_and_test(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            web = root / "web"
            web.mkdir()
            for name in ["package-lock.json", "stryker.config.json"]:
                (web / name).write_text("{}")
            (web / "app.ts").write_text("a > 0")
            (web / "test.ts").write_text("check()")
            self.assertEqual(cache.import_web(root, web, sample()), 1)
            (web / "test.ts").write_text("changed()")
            with self.assertRaisesRegex(ValueError, "source changed"):
                cache.import_web(root, web, sample())

    def test_reject_paths_outside_checkout(self):
        with TemporaryDirectory() as tmp:
            web = Path(tmp)
            for name in ["package-lock.json", "stryker.config.json"]:
                (web / name).write_text("{}")
            report = sample()
            report["files"] = {"../other.ts": report["files"]["app.ts"]}
            with self.assertRaisesRegex(ValueError, "invalid report path"):
                cache.import_web(web, web, report)

    def test_only_linked_kills_are_exported(self):
        report = sample()
        name, seed = next(cache.stryker_seeds(report))
        mutants = seed["files"][name]["mutants"]
        self.assertEqual([m["status"] for m in mutants], ["Killed"])
        self.assertEqual(
            mutants[0]["killedBy"], [seed["testFiles"]["test.ts"]["tests"][0]["id"]]
        )
        self.assertNotIn("config", seed)
        report["files"]["app.ts"]["mutants"][0]["killedBy"] = []
        self.assertEqual(list(cache.stryker_seeds(report)), [])

    def test_repeated_runner_ids_are_scoped_to_their_tests(self):
        report = sample()
        first = next(cache.stryker_seeds(report))[1]
        report["testFiles"]["elsewhere.ts"] = report["testFiles"].pop("test.ts")
        second = next(cache.stryker_seeds(report))[1]
        self.assertNotEqual(
            first["files"]["app.ts"]["mutants"][0]["killedBy"],
            second["files"]["app.ts"]["mutants"][0]["killedBy"],
        )

    def test_filter_does_not_poison_static_results(self):
        report = sample()
        report["config"]["testFiles"] = ["test.ts"]
        report["files"]["app.ts"]["mutants"][0]["static"] = True
        self.assertEqual(list(cache.stryker_seeds(report)), [])
        report["config"]["testFiles"] = []
        self.assertEqual(len(list(cache.stryker_seeds(report))), 1)

    def test_reject_incompatible_run(self):
        for option in [
            {"incremental": True},
            {"coverageAnalysis": "off"},
            {"testRunner": "command"},
        ]:
            with self.subTest(option=option), self.assertRaises(ValueError):
                report = sample()
                report["config"].update(option)
                list(cache.stryker_seeds(report))

    def test_native_go_cache_is_separate(self):
        report = {"go_module": "sample", "verdict": {"pass": True}}
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            cache.archive(root, report, "sample", "abc", "part-1", "ref")
            self.assertEqual(
                json.loads((root / "gremlins/ec2/abc/part-1.json").read_text()), report
            )
            self.assertFalse((root / "gremlins/local").exists())
            with self.assertRaises(ValueError):
                cache.archive(root, report, "different", "abc", "part-1", "ref")

    def test_repeat_import_and_configuration_change(self):
        with TemporaryDirectory() as tmp:
            root = Path(tmp)
            for key in ["a", "a", "b"]:
                self.assertEqual(
                    cache.publish(root, sample(), {"package-lock.json": key}), 1
                )
            self.assertEqual(len(list(root.rglob("*.json"))), 2)
