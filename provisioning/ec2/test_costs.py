import unittest

from gremlins.watch import record_runtime


class RuntimeTest(unittest.TestCase):
    def test_only_continuous_ready_intervals_count(self):
        periods = []
        for second in (10, 15, 15, 20, 70, 75):
            record_runtime(periods, "first", "kind", "zone", second)
        record_runtime(periods, "replacement", "other", "zone", 80)
        record_runtime(periods, "replacement", "other", "zone", 90)
        self.assertEqual(
            [(p["start"], p["end"]) for p in periods], [(10, 20), (70, 75), (80, 90)]
        )
        self.assertEqual(sum(p["end"] - p["start"] for p in periods), 25)
