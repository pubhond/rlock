#!/usr/bin/env python3
import json
import sys
from pathlib import Path

sys.path.insert(0, str(Path(__file__).resolve().parent))
from world import terminate, world

args = sys.argv[1:]
while args and args[0].startswith("--"):
    args = args[1:] if args[0] == "--no-cli-pager" else args[2:]
service, action, rest = args[0], args[1], args[2:]
flags, name = {}, None
for word in rest:
    if word.startswith("--"):
        name, given, value = word[2:].partition("=")
        flags[name] = [value] if given else []
    else:
        flags[name].append(word)


def one(flag):
    return flags[flag][0]


def stop(code, text=""):
    sys.exit(f"An error occurred ({code}) when calling {action}: {text}")


def tags(specs, kind):
    for spec in specs:
        if spec.startswith(f"ResourceType={kind},"):
            pairs = spec.split("Tags=[", 1)[1][:-1].strip("{}").split("},{")
            return [
                dict(part.split("=", 1) for part in pair.split(",")) for pair in pairs
            ]
    return []


def chosen(items):
    found = []
    for key, item in items.items():
        labels = {t["Key"]: t["Value"] for t in item.get("Tags", [])}
        for rule in flags.get("filters", []):
            field, values = rule.removeprefix("Name=").split(",Values=")
            if field.startswith("tag:"):
                ok = labels.get(field[4:]) in values.split(",")
            elif field in ("instance-id", "vpc-id", "default-for-az"):
                ok = field != "instance-id" or key in values.split(",")
            elif field in ("instance-state-name", "state"):
                state = item["State"]
                ok = (state if isinstance(state, str) else state["Name"]) in values
            else:
                stop("InvalidFilter", field)
            if not ok:
                break
        else:
            found.append(item)
    return found


def new(state, prefix):
    state["count"] = state.get("count", 0) + 1
    return f"{prefix}-{state['count']:08x}"


def run(state):
    subnet = one("subnet-id")
    if code := state["fail"].get(f"run-instances {subnet}"):
        stop(code)
    key, request = new(state, "i"), new(state, "sir")
    zone = next(s for s in state["subnets"] if s["SubnetId"] == subnet)
    specs, mappings = flags["tag-specifications"], []
    for device in json.loads(one("block-device-mappings")):
        disk = new(state, "vol")
        state["volumes"][disk] = {
            "VolumeId": disk,
            "State": "in-use",
            "Size": device["Ebs"]["VolumeSize"],
            "Tags": tags(specs, "volume"),
            "attached": key,
            "ends": device["Ebs"]["DeleteOnTermination"],
            "device": device,
        }
        mappings.append({"DeviceName": device["DeviceName"], "Ebs": {"VolumeId": disk}})
    state["requests"][request] = {
        "SpotInstanceRequestId": request,
        "State": "active",
        "InstanceId": key,
        "Tags": tags(specs, "spot-instances-request"),
    }
    state["instances"][key] = {
        "InstanceId": key,
        "State": {"Name": "running"},
        "InstanceType": one("instance-type"),
        "InstanceLifecycle": "spot",
        "PublicIpAddress": "192.0.2.1",
        "Placement": {"AvailabilityZone": zone["AvailabilityZone"]},
        "BlockDeviceMappings": mappings,
        "SecurityGroups": [{"GroupId": one("security-group-ids")}],
        "Tags": tags(specs, "instance"),
    }
    data = Path(one("user-data").removeprefix("fileb://")).read_bytes()
    state["launched"] = {"flags": flags, "data": data.hex()}
    return {"Instances": [state["instances"][key]]}


def answer(state):
    if said := state.get("signed_out"):
        sys.exit(said if isinstance(said, str) else "Error: Your session has expired. Please reauthenticate with aws login")
    if code := state["fail"].get(action):
        stop(code)
    match action:
        case "get-caller-identity":
            return {"Account": state.get("account", "012345678901")}
        case "describe-subnets":
            return {"Subnets": state["subnets"]}
        case "get-spot-placement-scores":
            zones = state.get("scores", {}).get(one("instance-types"), {})
            return {
                "SpotPlacementScores": [
                    {"Region": "us-east-1", "AvailabilityZoneId": zone, "Score": score}
                    for zone, score in zones.items()
                ]
            }
        case "describe-spot-price-history":
            if "query" in flags:
                found = [
                    price["SpotPrice"]
                    for price in state["prices"]
                    if price["AvailabilityZone"] == one("availability-zone")
                    and price["InstanceType"] == one("instance-types")
                ]
                return found[-1] if found else None
            return {"SpotPriceHistory": state["prices"]}
        case "describe-instances":
            found = chosen(state["instances"])
            if found and state.get("unlisted", 0) > 0:
                state["unlisted"] -= 1
                found = []
            if "query" in flags:
                return found[0] if found else None
            return {"Reservations": [{"Instances": [vm]} for vm in found]}
        case "describe-volumes":
            return {"Volumes": chosen(state["volumes"])}
        case "describe-security-groups":
            return {"SecurityGroups": chosen(state["groups"])}
        case "describe-spot-instance-requests":
            return {"SpotInstanceRequests": chosen(state["requests"])}
        case "describe-snapshots":
            for snap in state["snapshots"].values():
                if snap["State"] == "pending":
                    snap["polls"] = snap.get("polls", 0) + 1
                    if snap["polls"] > state.get("snapshot_polls", 1):
                        snap["State"] = state.get("snapshot_ends", "completed")
            return {"Snapshots": chosen(state["snapshots"])}
        case "get-console-output":
            return {"Output": state.get("console", "")}
        case "create-security-group":
            key = new(state, "sg")
            state["groups"][key] = {
                "GroupId": key,
                "GroupName": one("group-name"),
                "Tags": tags(flags["tag-specifications"], "security-group"),
                "open": [],
            }
            return {"GroupId": key}
        case "authorize-security-group-ingress":
            assert one("protocol") == "tcp" and one("port") == "22"
            state["groups"][one("group-id")]["open"].append(one("cidr"))
        case "revoke-security-group-ingress":
            state["groups"][one("group-id")]["open"].remove(one("cidr"))
        case "run-instances":
            return run(state)
        case "terminate-instances":
            for key in flags["instance-ids"]:
                terminate(state, key)
        case "cancel-spot-instance-requests":
            for key in flags["spot-instance-request-ids"]:
                state["requests"][key]["State"] = "cancelled"
        case "delete-volume":
            del state["volumes"][one("volume-id")]
        case "delete-security-group":
            key = one("group-id")
            for vm in state["instances"].values():
                if vm["State"]["Name"] != "terminated" and any(
                    g["GroupId"] == key for g in vm.get("SecurityGroups", [])
                ):
                    stop("DependencyViolation")
            del state["groups"][key]
        case "create-snapshot":
            key = new(state, "snap")
            state["snapshots"][key] = {
                "SnapshotId": key,
                "State": "pending",
                "VolumeId": one("volume-id"),
                "VolumeSize": 88,
                "StartTime": f"2026-12-31T12:00:{state['count']:02d}Z",
                "FullSnapshotSizeInBytes": 8 << 30,
                "Tags": tags(flags["tag-specifications"], "snapshot"),
            }
            return state["snapshots"][key]
        case "delete-snapshot":
            del state["snapshots"][one("snapshot-id")]
        case _:
            stop("UnknownOperation")
    return {}


with world() as state:
    state["log"].append(" ".join([action, *rest]))
    print(json.dumps(answer(state)))
