import datetime
import json
import unittest
from unittest.mock import Mock

import controller
import recovery


def labels(**values):
    return [{"Key": k, "Value": v} for k, v in values.items()]


class Error(Exception):
    def __init__(self, code):
        self.response = {"Error": {"Code": code}}


class RecoveryTest(unittest.TestCase):
    def setUp(self):
        self.api = Mock()
        self.cfg = {
            "ami": "ami-12345678",
            "subnet": "subnet-12345678",
            "group": "sg-12345678",
            "data_volume": "vol-12345678",
            "types": ["first.8xlarge", "second.8xlarge", "third.8xlarge"],
        }
        self.disk = {
            "Size": 88,
            "Encrypted": True,
            "State": "in-use",
            "Tags": labels(ManagedBy="rlock"),
            "Attachments": [{"InstanceId": "old", "State": "attached"}],
        }
        self.root = {"DeviceName": "/dev/sda1", "Ebs": {"DeleteOnTermination": True}}
        self.old = {
            "InstanceId": "old",
            "State": {"Name": "stopped"},
            "InstanceLifecycle": "spot",
            "SpotInstanceRequestId": "sir-old",
            "LaunchTime": "boot",
            "ImageId": self.cfg["ami"],
            "SubnetId": self.cfg["subnet"],
            "InstanceType": self.cfg["types"][0],
            "SecurityGroups": [{"GroupId": self.cfg["group"]}],
            "Tags": labels(ManagedBy="rlock"),
            "RootDeviceName": "/dev/sda1",
            "BlockDeviceMappings": [
                self.root,
                {
                    "DeviceName": "/dev/sdf",
                    "Ebs": {
                        "VolumeId": self.cfg["data_volume"],
                        "DeleteOnTermination": False,
                    },
                },
            ],
        }
        self.new = {
            **self.old,
            "InstanceId": "new",
            "InstanceType": self.cfg["types"][1],
            "SpotInstanceRequestId": "sir-new",
            "State": {"Name": "running"},
            "Tags": labels(
                ManagedBy="rlock", Replaces="old", RlockDisk=self.cfg["data_volume"]
            ),
            "BlockDeviceMappings": [self.root],
        }
        self.request = {
            "InstanceId": "old",
            "State": "disabled",
            "Type": "persistent",
            "InstanceInterruptionBehavior": "stop",
            "Tags": labels(ManagedBy="rlock"),
            "Status": {"Code": "instance-stopped-no-capacity"},
        }
        self.vms = [self.old]
        self.api.describe_instances.return_value = {
            "Reservations": [{"Instances": self.vms}]
        }
        self.api.describe_volumes.return_value = {"Volumes": [self.disk]}
        self.api.describe_spot_instance_requests.return_value = {
            "SpotInstanceRequests": [self.request]
        }
        self.api.run_instances.return_value = {"Instances": [self.new]}
        self.api.get_console_output.return_value = {"Output": "RLOCK_ATTACH"}

    def tick(self, observe=False):
        return recovery.reconcile(self.api, self.cfg, b"bootstrap", observe)

    def pending(self):
        self.vms.append(self.new)
        self.disk["Tags"] += labels(RlockMove="old:new")

    def test_no_launch_for_user_stop_or_active_job(self):
        for state, code in [
            ("running", "marked-for-stop"),
            ("stopped", "instance-stopped-by-user"),
            ("stopped", "marked-for-stop"),
        ]:
            with self.subTest(state=state, code=code):
                self.old["State"]["Name"] = state
                self.request["Status"]["Code"] = code
                self.assertEqual(self.tick(), "no interruption")
                self.api.run_instances.assert_not_called()
                self.api.cancel_spot_instance_requests.assert_not_called()

    def test_live_interruption_notice_needs_server_shutdown_and_grace(self):
        self.request["State"] = "active"
        now = datetime.datetime.now().astimezone()
        self.request["Status"] = {"Code": "marked-for-stop", "UpdateTime": now}
        self.old["StateReason"] = {"Code": "Server.SpotInstanceShutdown"}
        self.assertEqual(self.tick(), "no interruption")
        self.request["Status"]["UpdateTime"] -= datetime.timedelta(minutes=6)
        self.assertEqual(self.tick(), "replacement reserved")

    def test_queue_moves_only_after_validated_replacement_and_disk_release(self):
        self.assertEqual(self.tick(), "replacement reserved")
        self.api.cancel_spot_instance_requests.assert_not_called()
        self.pending()
        self.api.get_console_output.return_value = {}
        self.assertEqual(self.tick(), "waiting for bootstrap")
        self.api.get_console_output.return_value = {"Output": "RLOCK_ATTACH"}
        self.assertEqual(self.tick(), "releasing retained disk")
        self.api.cancel_spot_instance_requests.assert_called_once_with(
            SpotInstanceRequestIds=["sir-old"]
        )
        self.api.attach_volume.assert_not_called()
        self.disk.update(State="available", Attachments=[])
        self.vms.remove(self.old)
        self.assertEqual(self.tick(), "attaching retained disk")
        self.api.attach_volume.assert_called_once_with(
            VolumeId=self.cfg["data_volume"], InstanceId="new", Device="/dev/sdf"
        )
        self.disk.update(
            State="in-use", Attachments=[{"State": "attached", "InstanceId": "new"}]
        )
        self.new["BlockDeviceMappings"] = self.old["BlockDeviceMappings"]
        self.assertEqual(self.tick(), "disk transferred")
        self.api.delete_tags.assert_called_once()
        self.api.detach_volume.assert_not_called()
        self.api.terminate_instances.assert_not_called()

    def test_restart_before_marker_reuses_existing_candidate(self):
        self.vms.append(self.new)
        self.assertEqual(self.tick(), "replacement reserved")
        self.api.run_instances.assert_not_called()

    def test_open_request_waiting_for_capacity_requires_aws_shutdown(self):
        self.request.update(State="open", Status={"Code": "capacity-not-available"})
        self.assertEqual(self.tick(), "no interruption")
        self.old.update(StateReason={"Code": "Server.SpotInstanceShutdown"})
        self.assertEqual(self.tick(), "replacement reserved")
        self.pending()
        self.assertEqual(self.tick(), "releasing retained disk")

    def test_native_restart_wins(self):
        self.pending()
        self.old["State"]["Name"] = "running"
        self.assertEqual(self.tick(), "abandoned replacement")
        self.api.cancel_spot_instance_requests.assert_called_once_with(
            SpotInstanceRequestIds=["sir-new"]
        )
        self.api.terminate_instances.assert_called_once_with(InstanceIds=["new"])

    def test_capacity_and_access_failure_keep_original_worker(self):
        self.api.run_instances.side_effect = Error("InsufficientInstanceCapacity")
        self.assertEqual(self.tick(), "waiting for capacity")
        calls = [c.kwargs for c in self.api.run_instances.call_args_list]
        self.assertEqual([c["InstanceType"] for c in calls], self.cfg["types"][1:])
        self.assertTrue(
            all(c["InstanceMarketOptions"]["MarketType"] == "spot" for c in calls)
        )
        self.api.run_instances.side_effect = Error("AccessDenied")
        with self.assertRaises(Error):
            self.tick()
        self.api.cancel_spot_instance_requests.assert_not_called()

    def test_repeated_notice_prefers_quiet_pool_and_never_cancels_running_worker(self):
        now = datetime.datetime.now().astimezone()
        self.request.update(
            State="active",
            Status={
                "Code": "marked-for-stop",
                "UpdateTime": now,
                "Message": "No Spot capacity",
            },
        )
        self.old.update(
            State={"Name": "running"}, LaunchTime=now - datetime.timedelta(minutes=10)
        )
        self.assertEqual(self.tick(), "no interruption")
        self.disk["Tags"] += self.api.create_tags.call_args.kwargs["Tags"]
        self.assertEqual(self.tick(), "no interruption")
        self.api.create_tags.assert_called_once()
        self.api.run_instances.assert_not_called()
        self.old["LaunchTime"] = now - datetime.timedelta(minutes=5)
        self.disk["Tags"][-1]["Value"] += (
            f" {int(now.timestamp())}:second.8xlarge:previous"
        )
        self.assertEqual(self.tick(), "replacement reserved")
        self.assertEqual(
            self.api.run_instances.call_args.kwargs["InstanceType"], "third.8xlarge"
        )
        self.disk["Tags"] += self.api.create_tags.call_args_list[-2].kwargs["Tags"]
        self.pending()
        self.assertEqual(self.tick(), "waiting for server shutdown")
        self.api.cancel_spot_instance_requests.assert_not_called()
        self.old.update(
            State={"Name": "stopped"},
            StateReason={"Code": "Server.SpotInstanceShutdown"},
        )
        self.assertEqual(self.tick(), "releasing retained disk")
        self.api.cancel_spot_instance_requests.assert_called_once_with(
            SpotInstanceRequestIds=["sir-old"]
        )

    def test_cancelled_stopped_worker_releases_retained_disk_only_during_transfer(self):
        self.old["Tags"] += labels(RlockDisk=self.cfg["data_volume"])
        self.old["StateReason"] = {"Code": "Server.SpotInstanceShutdown"}
        self.request["State"] = "cancelled"
        self.assertEqual(self.tick(), "no interruption")
        self.api.terminate_instances.assert_not_called()
        self.pending()
        self.new["State"]["Name"] = "pending"
        self.assertEqual(self.tick(), "waiting for transition")
        self.api.terminate_instances.assert_not_called()
        self.new["State"]["Name"] = "running"
        self.assertEqual(self.tick(), "retiring cancelled worker")
        self.api.terminate_instances.assert_called_once_with(InstanceIds=["old"])
        self.api.detach_volume.assert_not_called()

    def test_quota_and_stale_notices(self):
        now = datetime.datetime.now().astimezone()
        self.api.run_instances.side_effect = Error("MaxSpotInstanceCountExceeded")
        self.assertEqual(self.tick(), "waiting for capacity")
        self.api.cancel_spot_instance_requests.assert_not_called()
        self.request.update(
            State="active",
            Status={
                "Code": "marked-for-stop",
                "UpdateTime": now - datetime.timedelta(seconds=15),
                "Message": "No Spot capacity",
            },
        )
        self.old.update(State={"Name": "running"}, LaunchTime=now)
        self.assertEqual(self.tick(), "no interruption")

    def test_observe_and_dry_run(self):
        self.assertEqual(self.tick(True), "observed stopped")
        self.api.run_instances.assert_not_called()
        self.api.run_instances.side_effect = Error("DryRunOperation")
        self.tick("dry-run")
        self.assertEqual(self.api.run_instances.call_count, 3)
        self.assertTrue(
            all(c.kwargs["DryRun"] for c in self.api.run_instances.call_args_list)
        )
        self.api.create_tags.assert_not_called()

    def test_unsafe_disk(self):
        self.old["BlockDeviceMappings"][1]["Ebs"]["DeleteOnTermination"] = True
        with self.assertRaises(ValueError):
            self.tick()
        self.api.run_instances.assert_not_called()

    def test_template_excludes_private_values(self):
        cfg = dict(
            self.cfg,
            account="000000000000",
            region="us-east-1",
            slots=24,
            idle_seconds=600,
            profile="private-profile",
            projects=["/private/project"],
        )
        template = controller.template(cfg, b"boot", False)
        self.assertNotIn("private-profile", json.dumps(template))
        self.assertNotIn("/private/project", json.dumps(template))
        resources = template["Resources"]
        self.assertEqual(resources["Schedule"]["Properties"]["State"], "DISABLED")
        code = resources["Function"]["Properties"]["Code"]["ZipFile"]
        self.assertIn("USER_DATA = 'Ym9vdA=='", code)
        compile(code, "index.py", "exec")

    def test_pool_separates_disks_and_bootstraps(self):
        first = dict(
            self.cfg,
            account="000000000000",
            region="us-east-1",
            slots=24,
            idle_seconds=600,
            profile="test",
        )
        second = dict(
            first, subnet="subnet-abcdabcd", data_volume="vol-cccccccc", worker="b"
        )
        template = controller.pool_template(
            [(first, b"first"), (second, b"second")], True
        )
        f = template["Resources"]["Function"]["Properties"]
        workers = json.loads(f["Environment"]["Variables"]["WORKER"])
        self.assertEqual(len(workers), 2)
        self.assertNotIn("profile", workers[0])
        code = f["Code"]["ZipFile"]
        compile(code, "index.py", "exec")
        self.assertIn("USER_DATA = 'Zmlyc3Q='", code)
        self.assertIn("BOOTS[1]='c2Vjb25k'", code)
        for field in ["subnet", "data_volume", "account"]:
            with self.subTest(field=field), self.assertRaises(ValueError):
                controller.pool_template(
                    [
                        (first, b"x"),
                        (
                            dict(
                                second,
                                **{
                                    field: first[field]
                                    if field != "account"
                                    else "123456789012"
                                },
                            ),
                            b"x",
                        ),
                    ],
                    True,
                )

    def test_pool_checks_second_worker_when_first_fails(self):
        from unittest.mock import patch

        with patch.object(
            recovery, "reconcile", side_effect=[ValueError("bad disk"), "ok"]
        ) as run:
            with (
                self.assertLogs("recovery", level="ERROR"),
                self.assertRaisesRegex(ValueError, "bad disk"),
            ):
                recovery.check_pool(
                    self.api, [self.cfg, dict(self.cfg, worker="b")], True
                )
            self.assertEqual(run.call_count, 2)

    def test_named_initial_worker_can_retire_after_aws_shutdown(self):
        self.cfg["worker"] = "b"
        self.old["Tags"] += labels(RlockWorker="b")
        self.old["StateReason"] = {"Code": "Server.SpotInstanceShutdown"}
        self.request["State"] = "cancelled"
        self.pending()
        self.assertEqual(self.tick(), "retiring cancelled worker")
        self.api.terminate_instances.assert_called_once_with(InstanceIds=["old"])
