import json
import tempfile
import unittest
from pathlib import Path
from unittest.mock import Mock

import spot


class SpotTest(unittest.TestCase):
    def setUp(self):
        root = tempfile.TemporaryDirectory()
        self.addCleanup(root.cleanup)
        self.directory = Path(root.name) / "ec2"
        self.directory.mkdir()
        self.config = {
            "account": "account",
            "region": "region",
            "profile": "profile",
            "types": ["first", "second", "third"],
            "subnet": "subnet",
            "data_volume": "vol",
        }
        self.path = self.directory.parent / "ec2.json"
        self.path.write_text(
            json.dumps({**self.config, "instance": "old", "projects": []})
        )
        self.vm = {
            "InstanceId": "old",
            "State": {"Name": "stopped"},
            "InstanceLifecycle": "spot",
            "InstanceType": "first",
            "SpotInstanceRequestId": "sir-old",
            "SubnetId": "subnet",
            "Placement": {"AvailabilityZone": "zone"},
            "Tags": [{"Key": "ManagedBy", "Value": "rlock"}],
            "BlockDeviceMappings": [
                {
                    "DeviceName": "/dev/sdf",
                    "Ebs": {"VolumeId": "vol", "DeleteOnTermination": False},
                }
            ],
        }
        self.launch = Mock()
        self.finish = Mock()
        self.api = Mock()
        self.describe = Mock(return_value=self.vm)

    def start(self):
        spot.start(
            "old",
            self.config,
            self.directory,
            self.api,
            self.describe,
            self.launch,
            self.finish,
        )

    def test_regular_start_never_moves_disk(self):
        self.start()
        self.api.assert_called_once_with("start-instances", "--instance-ids", "old")
        self.launch.assert_not_called()

    def test_running_worker_untouched(self):
        self.vm["State"]["Name"] = "running"
        self.start()
        self.api.assert_not_called()
        self.launch.assert_not_called()

    def test_all_types_unavailable(self):
        self.api.side_effect = spot.CapacityError
        self.launch.side_effect = spot.CapacityError
        with self.assertRaises(spot.CapacityError):
            self.start()
        self.assertEqual(
            [c.args[0] for c in self.launch.call_args_list], ["second", "third"]
        )
        self.assertEqual(self.api.call_count, 1)
        self.assertEqual(json.loads(self.path.read_text())["instance"], "old")

    def test_other_failure_does_not_launch(self):
        self.api.side_effect = PermissionError
        with self.assertRaises(PermissionError):
            self.start()
        self.launch.assert_not_called()

    def test_never_move_an_unexpected_disk(self):
        self.config["data_volume"] = "different"
        with self.assertRaises(ValueError):
            self.start()
        self.api.assert_not_called()

    def test_switch_after_capacity_failure(self):
        new = {
            **self.vm,
            "InstanceId": "new",
            "InstanceType": "third",
            "State": {"Name": "running"},
            "Tags": [*self.vm["Tags"], {"Key": "Replaces", "Value": "old"}],
        }
        self.describe.side_effect = lambda key: self.vm if key == "old" else new
        self.launch.side_effect = [spot.CapacityError(), "new"]
        actions = []

        def action(op, *args):
            actions.append(op)
            if op == "start-instances":
                raise spot.CapacityError
            if op == "describe-volumes":
                return {
                    "Volumes": [
                        {
                            "Encrypted": True,
                            "Tags": self.vm["Tags"],
                            "Attachments": [{"InstanceId": "old"}],
                        }
                    ]
                }
            if op == "detach-volume":
                self.vm["BlockDeviceMappings"] = []
            if op == "describe-spot-price-history":
                return {"SpotPriceHistory": [{"SpotPrice": "0.70"}]}

        self.api.side_effect = action
        self.finish.side_effect = lambda key: actions.append("ready")
        self.start()
        self.assertEqual(
            actions,
            [
                "start-instances",
                "wait",
                "describe-volumes",
                "detach-volume",
                "wait",
                "attach-volume",
                "describe-spot-price-history",
                "ready",
                "cancel-spot-instance-requests",
                "terminate-instances",
            ],
        )
        self.assertEqual(self.config["hourly_usd"], 0.70)
        self.finish.assert_called_once_with("new")
        self.assertFalse((self.directory / "replacement.json").exists())
