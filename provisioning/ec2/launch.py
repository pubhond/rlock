import argparse
import fcntl
import json
import os
import re
import subprocess
import sys
import tempfile
import time
from pathlib import Path

import bootstrap
import recovery
import spot

parser = argparse.ArgumentParser()
parser.add_argument("settings", type=Path)
source = parser.add_mutually_exclusive_group()
source.add_argument("--spot", action="store_true")
source.add_argument("--spot-volume")
source.add_argument("--start")
source.add_argument("--discover", action="store_true")
source.add_argument("--spot-snapshot")
parser.add_argument("--dry-run", action="store_true")
parser.add_argument("--finish")
args = parser.parse_args()
cfg = json.loads(args.settings.read_text())
directory = args.settings.resolve().parent
os.umask(0o077)


def aws(*cmd):
    raw = subprocess.run(
        [
            "aws",
            "--profile",
            cfg["profile"],
            "--region",
            cfg["region"],
            "--output",
            "json",
            "--no-cli-pager",
            *cmd,
        ],
        capture_output=True,
        check=False,
    )
    if raw.returncode:
        if args.dry_run and b"(DryRunOperation)" in raw.stderr:
            print("EC2 launch dry run passed")
            sys.exit(0)
        if (
            b"(InsufficientInstanceCapacity)" in raw.stderr
            or b"(MaxSpotInstanceCountExceeded)" in raw.stderr
        ):
            raise spot.CapacityError(raw.stderr.decode(errors="replace").strip())
        raise RuntimeError(raw.stderr.decode(errors="replace").strip())
    return json.loads(raw.stdout) if raw.stdout else None


def ec2(*cmd):
    return aws("ec2", *cmd)


def describe(key):
    return ec2("describe-instances", "--instance-ids", key)["Reservations"][0][
        "Instances"
    ][0]


def launch(kind=None):
    current = ec2(
        "describe-instances",
        "--filters",
        "Name=tag:ManagedBy,Values=rlock",
        "Name=subnet-id,Values=" + cfg["subnet"],
        "Name=instance-state-name,Values=pending,running,stopping,stopped",
    )
    if (
        any(
            vm["InstanceId"] != args.start
            for r in current["Reservations"]
            for vm in r["Instances"]
        )
        and not args.dry_run
    ):
        raise RuntimeError(
            "an rlock instance already exists, use --finish to recover setup"
        )
    if args.spot_volume:
        volume = ec2("describe-volumes", "--volume-ids", args.spot_volume)["Volumes"][0]
        subnet = ec2("describe-subnets", "--subnet-ids", cfg["subnet"])["Subnets"][0]
        if (
            volume["State"] != "available"
            or not volume["Encrypted"]
            or volume["Size"] != 88
            or volume["AvailabilityZone"] != subnet["AvailabilityZone"]
            or {"Key": "ManagedBy", "Value": "rlock"} not in volume.get("Tags", [])
        ):
            raise ValueError(
                "expected an available, encrypted 88 GiB rlock volume in the worker zone"
            )
    is_spot = args.spot or args.spot_volume or args.spot_snapshot or args.start
    if args.spot_snapshot:
        snapshot = ec2(
            "describe-snapshots",
            "--owner-ids",
            "self",
            "--snapshot-ids",
            args.spot_snapshot,
        )["Snapshots"][0]
        if (
            snapshot["State"] != "completed"
            or not snapshot["Encrypted"]
            or snapshot["VolumeSize"] != 88
            or {"Key": "ManagedBy", "Value": "rlock"} not in snapshot.get("Tags", [])
        ):
            raise ValueError("expected a completed encrypted rlock data snapshot")
    script = bootstrap.user_data(directory, cfg, is_spot, fresh=args.spot)
    devices = [
        {
            "DeviceName": "/dev/sda1",
            "Ebs": {
                "VolumeSize": 12,
                "VolumeType": "gp3",
                "Encrypted": True,
                "DeleteOnTermination": True,
            },
        }
    ]
    options = []
    tags = [
        "ResourceType="
        + kind
        + ",Tags=[{Key=ManagedBy,Value=rlock},{Key=Name,Value=rlock-worker}]"
        for kind in ["instance", "volume"]
    ]
    if is_spot:
        options = [
            "--instance-market-options",
            "MarketType=spot,SpotOptions={SpotInstanceType=persistent,InstanceInterruptionBehavior=stop}",
        ]
        tags.append(
            "ResourceType=spot-instances-request,Tags=[{Key=ManagedBy,Value=rlock}]"
        )
    if not args.spot_volume and not args.start:
        devices.append(
            {
                "DeviceName": "/dev/sdf",
                "Ebs": {
                    "VolumeSize": 88,
                    "VolumeType": "gp3",
                    "Encrypted": True,
                    "DeleteOnTermination": False,
                },
            }
        )
    if args.start:
        tags[0] = tags[0][:-1] + ",{Key=Replaces,Value=" + args.start + "}]"
        tags = [
            tag[:-1] + ",{Key=RlockDisk,Value=" + cfg["data_volume"] + "}]"
            for tag in tags
        ]
    if cfg.get("worker"):
        name = cfg["worker"]
        if not re.fullmatch(r"[a-z][a-z0-9-]{0,30}", name):
            raise ValueError("invalid worker name")
        tags = [tag[:-1] + ",{Key=RlockWorker,Value=" + name + "}]" for tag in tags]
    if args.spot_snapshot:
        devices[-1]["Ebs"]["SnapshotId"] = args.spot_snapshot
    else:
        options.extend(["--subnet-id", cfg["subnet"]])
    if args.dry_run:
        options.append("--dry-run")
    with tempfile.NamedTemporaryFile() as data:
        data.write(script)
        data.flush()
        result = ec2(
            "run-instances",
            "--image-id",
            cfg["ami"],
            "--instance-type",
            kind or cfg["type"],
            "--security-group-ids",
            cfg["group"],
            "--metadata-options",
            "HttpTokens=required,HttpPutResponseHopLimit=1",
            "--instance-initiated-shutdown-behavior",
            "stop",
            "--block-device-mappings",
            json.dumps(devices),
            "--user-data",
            "fileb://" + data.name,
            "--tag-specifications",
            *tags,
            *options,
        )
    key = result["Instances"][0]["InstanceId"]
    print(key, flush=True, file=sys.stderr)
    (directory / "launch-id").write_text(key)
    if args.spot_volume:
        ec2("wait", "instance-running", "--instance-ids", key)
        ec2(
            "attach-volume",
            "--volume-id",
            args.spot_volume,
            "--instance-id",
            key,
            "--device",
            "/dev/sdf",
        )
    return key


if aws("sts", "get-caller-identity")["Account"] != cfg["account"]:
    sys.exit("AWS profile account mismatch")
if not (1 <= cfg["slots"] <= 32 and 60 <= cfg["idle_seconds"] <= 3600):
    raise ValueError("invalid slots or idle timeout")


def finish(key, discover=False):
    host = None
    for attempt in range(1 if discover else 100):
        instance = describe(key)
        if {"Key": "ManagedBy", "Value": "rlock"} not in instance.get("Tags", []):
            raise RuntimeError("missing worker tag")
        state = instance["State"]["Name"]
        if state not in ("pending", "running") and not (
            discover and state == "stopped"
        ):
            raise RuntimeError(state)
        console = ec2("get-console-output", "--latest", "--instance-id", key).get(
            "Output", ""
        )
        host = re.search(r"RLOCK_HOST (ssh-ed25519 [A-Za-z0-9+/=]+)", console) or host
        if host and "RLOCK_READY" in console:
            (directory / (key + ".hosts")).write_text(key + " " + host[1] + "\n")
            config = {
                k: cfg[k]
                for k in ("profile", "account", "region", "hourly_usd", "projects")
            }
            config["instance"] = key
            path = directory.parent / "ec2.json"
            path.with_suffix(".new").write_text(json.dumps(config, indent=2) + "\n")
            path.with_suffix(".new").replace(path)
            print("Ready", key, file=sys.stderr)
            break
        if not discover:
            time.sleep(8)
    else:
        raise RuntimeError(
            "bootstrap did not report readiness, check console output and stop worker"
        )


def discover():
    current = json.loads((directory.parent / "ec2.json").read_text())
    if any(current[k] != cfg[k] for k in ("profile", "account", "region")):
        raise ValueError("Spot settings and active config disagree")
    (vol,) = ec2("describe-volumes", "--volume-ids", cfg["data_volume"])["Volumes"]
    if not vol["Encrypted"] or recovery.tags(vol).get("ManagedBy") != "rlock":
        raise ValueError("unexpected volume")
    if len(vol["Attachments"]) != 1 or vol["Attachments"][0]["State"] != "attached":
        sys.exit("Spot recovery is moving the retained disk")
    key = vol["Attachments"][0]["InstanceId"]
    vm = describe(key)
    if (
        not recovery.disk_owner(vm, cfg)
        or recovery.tags(vm).get("RlockDisk") != cfg["data_volume"]
    ):
        raise ValueError("disk owner does not match recovery settings")
    prices = ec2(
        "describe-spot-price-history",
        "--availability-zone",
        vm["Placement"]["AvailabilityZone"],
        "--instance-types",
        vm["InstanceType"],
        "--product-descriptions",
        "Linux/UNIX",
        "--start-time",
        time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime()),
    )["SpotPriceHistory"]
    cfg["hourly_usd"] = float(prices[0]["SpotPrice"])
    cfg["projects"] = current["projects"]
    finish(key, discover=True)


if args.start or args.discover:
    if args.dry_run or args.finish:
        sys.exit("recovery cannot be combined with --dry-run or --finish")
    with (directory / "capacity.lock").open("a") as guard:
        fcntl.flock(guard, fcntl.LOCK_EX)
        if args.discover:
            discover()
            sys.exit(0)
        try:
            spot.start(args.start, cfg, directory, ec2, describe, launch, finish)
        except spot.CapacityError:
            sys.exit(75)
else:
    finish(args.finish or launch())
