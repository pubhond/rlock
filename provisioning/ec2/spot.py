import json
import sys
import time


class CapacityError(RuntimeError):
    pass


def retained_disk(vm, cfg):
    if (
        vm["State"]["Name"] != "stopped"
        or vm.get("InstanceLifecycle") != "spot"
        or not vm.get("SpotInstanceRequestId")
        or vm["SubnetId"] != cfg["subnet"]
        or {"Key": "ManagedBy", "Value": "rlock"} not in vm.get("Tags", [])
    ):
        raise ValueError("expected the stopped, tagged Spot worker")
    for item in vm["BlockDeviceMappings"]:
        if item["DeviceName"] == "/dev/sdf":
            disk = item["Ebs"]
            if (
                disk["VolumeId"] == cfg["data_volume"]
                and not disk["DeleteOnTermination"]
            ):
                return disk["VolumeId"]
    raise ValueError("worker has no matching retained data disk")


def retire(old, ec2, describe):
    vm = describe(old)
    if vm["State"]["Name"] in ("terminated", "shutting-down"):
        return
    if (
        vm["State"]["Name"] != "stopped"
        or {"Key": "ManagedBy", "Value": "rlock"} not in vm.get("Tags", [])
        or any(not m["Ebs"]["DeleteOnTermination"] for m in vm["BlockDeviceMappings"])
    ):
        raise ValueError("refusing to retire an active worker or one with a data disk")
    ec2(
        "cancel-spot-instance-requests",
        "--spot-instance-request-ids",
        vm["SpotInstanceRequestId"],
    )
    ec2("terminate-instances", "--instance-ids", old)


def connect_disk(cfg, old, key, ec2, describe):
    volume = cfg["data_volume"]
    ec2("wait", "instance-running", "--instance-ids", key)
    vm = describe(key)
    if (
        vm.get("InstanceLifecycle") != "spot"
        or vm["SubnetId"] != cfg["subnet"]
        or vm["InstanceType"] not in cfg["types"]
        or {"Key": "Replaces", "Value": old} not in vm.get("Tags", [])
        or {"Key": "ManagedBy", "Value": "rlock"} not in vm.get("Tags", [])
    ):
        raise ValueError("unexpected replacement worker")
    disk = ec2("describe-volumes", "--volume-ids", volume)["Volumes"][0]
    if (
        not disk["Encrypted"]
        or {"Key": "ManagedBy", "Value": "rlock"} not in disk["Tags"]
    ):
        raise ValueError("unexpected data disk")
    if disk["Attachments"]:
        owner = disk["Attachments"][0]["InstanceId"]
        if owner == key:
            return
        if owner != old or retained_disk(describe(old), cfg) != volume:
            raise ValueError("data disk is in use")
        ec2("detach-volume", "--volume-id", volume, "--instance-id", old)
    ec2("wait", "volume-available", "--volume-ids", volume)
    ec2(
        "attach-volume",
        "--volume-id",
        volume,
        "--instance-id",
        key,
        "--device",
        "/dev/sdf",
    )


def start(old, cfg, directory, ec2, describe, launch, finish):
    config = directory.parent / "ec2.json"
    current = json.loads(config.read_text())
    if any(current[k] != cfg[k] for k in ("profile", "account", "region")):
        raise ValueError("Spot settings and active config disagree")
    marker = directory / "replacement.json"
    if marker.exists():
        pending = json.loads(marker.read_text())
        old = pending["old"]
        key = pending["new"]
        if current["instance"] not in (old, key):
            raise ValueError("replacement does not match the active configuration")
    else:
        if current["instance"] != old:
            return
        vm = describe(old)
        if vm["State"]["Name"] != "stopped":
            return
        retained_disk(vm, cfg)
        try:
            ec2("start-instances", "--instance-ids", old)
            return
        except CapacityError:
            pass
        for kind in cfg["types"]:
            if kind == vm["InstanceType"]:
                continue
            print(
                f"[rlock] trying {kind} Spot in {vm['Placement']['AvailabilityZone']}",
                file=sys.stderr,
            )
            try:
                key = launch(kind)
                break
            except CapacityError:
                continue
        else:
            raise CapacityError("no configured Spot type is available")
        tmp = marker.with_suffix(".new")
        tmp.write_text(json.dumps({"old": old, "new": key}))
        tmp.replace(marker)
    if current["instance"] == old:
        connect_disk(cfg, old, key, ec2, describe)
        vm = describe(key)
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
        finish(key)
    retire(old, ec2, describe)
    (directory / (old + ".hosts")).unlink(missing_ok=True)
    marker.unlink()
