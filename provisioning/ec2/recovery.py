import base64
import hashlib
import json
import logging
import os
import time

USER_DATA = ""
BOOTS = {0: USER_DATA}
MOVE = "RlockMove"
HISTORY = "RlockSpotHistory"
INTERRUPTED = {"instance-stopped-no-capacity", "instance-stopped-by-price"}
CAPACITY = {
    "InsufficientInstanceCapacity",
    "MaxSpotInstanceCountExceeded",
    "SpotMaxPriceTooLow",
    "UnfulfillableCapacity",
}


def tags(resource):
    return {i["Key"]: i["Value"] for i in resource.get("Tags", [])}


def require(ok, message):
    if not ok:
        raise ValueError(message)


def worker(vm, cfg):
    return (
        tags(vm).get("ManagedBy") == "rlock"
        and vm.get("InstanceLifecycle") == "spot"
        and vm.get("SpotInstanceRequestId")
        and vm["SubnetId"] == cfg["subnet"]
        and vm["InstanceType"] in cfg["types"]
        and vm["ImageId"] == cfg["ami"]
        and {s["GroupId"] for s in vm["SecurityGroups"]} == {cfg["group"]}
    )


def owns_tag(vm, cfg):
    marks = tags(vm)
    return marks.get("RlockDisk") == cfg["data_volume"] or (
        "worker" in cfg and marks.get("RlockWorker") == cfg["worker"]
    )


def disk_owner(vm, cfg):
    return worker(vm, cfg) and any(
        m["DeviceName"] == "/dev/sdf"
        and m["Ebs"]["VolumeId"] == cfg["data_volume"]
        and not m["Ebs"]["DeleteOnTermination"]
        for m in vm["BlockDeviceMappings"]
    )


def instances(api, cfg):
    response = api.describe_instances(
        Filters=[
            {"Name": "tag:ManagedBy", "Values": ["rlock"]},
            {"Name": "subnet-id", "Values": [cfg["subnet"]]},
            {
                "Name": "instance-state-name",
                "Values": [
                    "pending",
                    "running",
                    "stopping",
                    "stopped",
                    "shutting-down",
                ],
            },
        ]
    )
    require(not response.get("NextToken"), "ambiguous worker inventory")
    return {
        vm["InstanceId"]: vm for r in response["Reservations"] for vm in r["Instances"]
    }


def interruption(api, vm, *, cancelled=False):
    (request,) = api.describe_spot_instance_requests(
        SpotInstanceRequestIds=[vm["SpotInstanceRequestId"]]
    )["SpotInstanceRequests"]
    if not (
        request.get("InstanceId") == vm["InstanceId"]
        and request["Type"] == "persistent"
        and request.get("InstanceInterruptionBehavior") == "stop"
        and tags(request).get("ManagedBy") == "rlock"
    ):
        return None
    status = request["Status"]
    state = vm["State"]["Name"]
    if cancelled:
        return (
            request["State"] == "cancelled"
            and state == "stopped"
            and vm.get("StateReason", {}).get("Code") == "Server.SpotInstanceShutdown"
        )
    marked = request["State"] == "active" and status["Code"] == "marked-for-stop"
    warning = (
        marked
        and state == "running"
        and "capacity" in status.get("Message", "").lower()
    )
    confirmed = state == "stopped" and (
        (request["State"] == "disabled" and status["Code"] in INTERRUPTED)
        or (
            (
                marked
                or (
                    request["State"] == "open"
                    and status["Code"] == "capacity-not-available"
                )
            )
            and vm.get("StateReason", {}).get("Code") == "Server.SpotInstanceShutdown"
        )
    )
    if not warning and not confirmed:
        return None
    stamp = status.get("UpdateTime")
    when = int(stamp.timestamp() if stamp else time.time())
    if warning and (time.time() - when > 180 or when < vm["LaunchTime"].timestamp()):
        return None
    return when, marked


def history(api, disk, vm, cfg, event):
    records = []
    for row in tags(disk).get(HISTORY, "").split():
        stamp, kind, boot = row.split(":")
        records.append((int(stamp), kind, boot))
    key = hashlib.sha256(f"{vm['InstanceId']}/{vm['LaunchTime']}".encode()).hexdigest()[
        :12
    ]
    if event and not any(r[2] == key for r in records):
        records.append((event[0], vm["InstanceType"], key))
        encoded = " ".join(f"{t}:{k}:{b}" for t, k, b in records)
        while len(encoded) > 256:
            encoded = encoded.split(" ", 1)[1]
        api.create_tags(
            Resources=[cfg["data_volume"]], Tags=[{"Key": HISTORY, "Value": encoded}]
        )
    recent = {}
    for stamp, kind, boot in records:
        if stamp >= time.time() - 7200:
            recent[kind] = recent.get(kind, 0) + 1
    return recent


def reserve(api, cfg, old, data, *, dry_run=False, recent=None):
    marks = [
        {"Key": "ManagedBy", "Value": "rlock"},
        {"Key": "Replaces", "Value": old["InstanceId"]},
        {"Key": "RlockDisk", "Value": cfg["data_volume"]},
        {"Key": "Name", "Value": "rlock-worker"},
    ]
    for kind in sorted(cfg["types"], key=lambda kind: (recent or {}).get(kind, 0)):
        if kind == old["InstanceType"] and not dry_run:
            continue
        token = hashlib.sha256(
            json.dumps([old["InstanceId"], str(old["LaunchTime"]), kind, cfg]).encode()
        ).hexdigest()
        try:
            result = api.run_instances(
                MinCount=1,
                MaxCount=1,
                ClientToken=token,
                DryRun=dry_run,
                ImageId=cfg["ami"],
                InstanceType=kind,
                SubnetId=cfg["subnet"],
                SecurityGroupIds=[cfg["group"]],
                UserData=data,
                InstanceMarketOptions={
                    "MarketType": "spot",
                    "SpotOptions": {
                        "SpotInstanceType": "persistent",
                        "InstanceInterruptionBehavior": "stop",
                    },
                },
                InstanceInitiatedShutdownBehavior="stop",
                MetadataOptions={
                    "HttpTokens": "required",
                    "HttpPutResponseHopLimit": 1,
                },
                BlockDeviceMappings=[
                    {
                        "DeviceName": "/dev/sda1",
                        "Ebs": {
                            "VolumeSize": 12,
                            "VolumeType": "gp3",
                            "Encrypted": True,
                            "DeleteOnTermination": True,
                        },
                    }
                ],
                TagSpecifications=[
                    {"ResourceType": r, "Tags": marks}
                    for r in ("instance", "volume", "spot-instances-request")
                ],
            )
            return result["Instances"][0]["InstanceId"]
        except Exception as exc:
            code = getattr(exc, "response", {}).get("Error", {}).get("Code")
            if dry_run and code == "DryRunOperation":
                continue
            if dry_run or code not in CAPACITY:
                raise
            print(f"{kind} unavailable: {code}")
    return None


def reconcile(api, cfg, data, observe=False):
    volume = cfg["data_volume"]
    (disk,) = api.describe_volumes(VolumeIds=[volume])["Volumes"]
    require(
        disk["Encrypted"]
        and disk["Size"] == 88
        and tags(disk).get("ManagedBy") == "rlock",
        "unexpected disk",
    )
    attached = disk["Attachments"]
    require(len(attached) <= 1, "multiple disk owners")
    if attached and attached[0]["State"] != "attached":
        return "disk changing"
    owner = attached[0]["InstanceId"] if attached else None
    marker = tags(disk).get(MOVE)
    vms = instances(api, cfg)
    if owner:
        current = vms.get(owner)
        if not current or current["State"]["Name"] == "shutting-down":
            return "worker changing"
        require(disk_owner(current, cfg), "unexpected owner")
    if observe:
        if owner and observe == "dry-run":
            reserve(api, cfg, current, data, dry_run=True)
        return "observed " + (current["State"]["Name"] if owner else "unattached")
    if owner and current["State"]["Name"] == "stopping":
        return "worker changing"
    event = (
        interruption(api, current)
        if owner and (not marker or marker.startswith(owner + ":"))
        else None
    )
    recent = history(api, disk, current, cfg, event) if event else {}
    repeated = bool(event and recent.get(current["InstanceType"], 0) >= 2)
    eligible = event and (repeated or not event[1] or time.time() - event[0] > 300)

    def mark(old, new):
        api.create_tags(
            Resources=[volume], Tags=[{"Key": MOVE, "Value": old + ":" + new}]
        )

    def clear():
        api.delete_tags(Resources=[volume], Tags=[{"Key": MOVE, "Value": marker}])

    if not marker:
        if not owner:
            return "no interruption"
        candidates = [
            key
            for key, vm in vms.items()
            if tags(vm).get("Replaces") == owner and tags(vm).get("RlockDisk") == volume
        ]
        require(len(candidates) <= 1, "ambiguous replacements")
        if not candidates and not eligible:
            return "no interruption"
        if not candidates and len(vms) != 1:
            return "another worker present"
        candidate = (
            candidates[0]
            if candidates
            else reserve(api, cfg, current, data, recent=recent)
        )
        if not candidate:
            return "waiting for capacity"
        mark(owner, candidate)
        return "replacement reserved"

    old, new = marker.split(":")
    require(old != new and owner in (None, old, new), "unexpected transfer")

    if owner == new:
        clear()
        return "disk transferred"
    vm = vms.get(new)
    require(
        vm
        and worker(vm, cfg)
        and tags(vm).get("Replaces") == old
        and tags(vm).get("RlockDisk") == volume,
        "unknown replacement",
    )
    require(
        all(
            b["DeviceName"] == vm["RootDeviceName"] and b["Ebs"]["DeleteOnTermination"]
            for b in vm["BlockDeviceMappings"]
        ),
        "replacement already has data",
    )
    state = vm["State"]["Name"]
    if (
        owner == old
        and state == "running"
        and not event
        and current["State"]["Name"] == "stopped"
        and owns_tag(current, cfg)
        and interruption(api, current, cancelled=True)
    ):
        fresh = instances(api, cfg).get(owner)
        if (
            not fresh
            or not disk_owner(fresh, cfg)
            or len(fresh["BlockDeviceMappings"]) != 2
            or not owns_tag(fresh, cfg)
            or not interruption(api, fresh, cancelled=True)
        ):
            return "source changed"
        api.terminate_instances(InstanceIds=[owner])
        return "retiring cancelled worker"

    if owner == old:
        if eligible and current["State"]["Name"] == "running" and state != "stopped":
            return "waiting for server shutdown"
        if (
            not eligible
            and current["State"]["Name"] == "stopped"
            and state != "stopped"
        ):
            return "waiting for transition"
        if not eligible or state == "stopped":
            api.cancel_spot_instance_requests(
                SpotInstanceRequestIds=[vm["SpotInstanceRequestId"]]
            )
            if state in ("running", "pending"):
                api.terminate_instances(InstanceIds=[new])
            clear()
            return "abandoned replacement"
        if state != "running" or current["State"]["Name"] != "stopped":
            return "waiting for transition"
        output = api.get_console_output(InstanceId=new, Latest=True).get("Output") or ""
        if "RLOCK_ATTACH" not in output:
            try:
                output = base64.b64decode(output, validate=True).decode(
                    errors="replace"
                )
            except ValueError:
                return "waiting for bootstrap"
        if "RLOCK_ATTACH" not in output or "RLOCK_FAILED" in output:
            return "waiting for bootstrap"
        fresh = instances(api, cfg).get(old)
        if (
            not fresh
            or fresh["State"]["Name"] != "stopped"
            or not disk_owner(fresh, cfg)
            or not interruption(api, fresh)
        ):
            return "source changed"
        api.cancel_spot_instance_requests(
            SpotInstanceRequestIds=[current["SpotInstanceRequestId"]]
        )
        return "releasing retained disk"
    if disk["State"] != "available" or state != "running":
        return "waiting for disk"
    api.attach_volume(VolumeId=volume, InstanceId=new, Device="/dev/sdf")
    return "attaching retained disk"


def handler(event, context):
    import boto3

    cfg = json.loads(os.environ["WORKER"])
    observe = (
        "dry-run" if event.get("dry_run") is True else event.get("observe") is True
    )
    api = boto3.client("ec2")
    if isinstance(cfg, dict):
        result = reconcile(api, cfg, base64.b64decode(USER_DATA), observe)
        print(result)
        return result
    return check_pool(api, cfg, observe)


def check_pool(api, workers, observe):
    results = {}
    errors = []
    for worker_cfg in workers:
        label = worker_cfg.get("worker", "a")
        try:
            data = base64.b64decode(BOOTS[worker_cfg.get("bootstrap", 0)])
            results[label] = reconcile(api, worker_cfg, data, observe)
        except Exception as exc:
            logging.getLogger(__name__).exception(
                "recovery failed for worker %s", label
            )
            results[label] = type(exc).__name__
            errors.append(exc)
    print(results)
    if errors:
        raise errors[0]
    return results
