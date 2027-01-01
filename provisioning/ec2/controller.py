import argparse
import base64
import json
import re
import subprocess
from pathlib import Path

import bootstrap

NAME = "rlock-spot-recovery"


def template(cfg, data, enabled):
    account, region = cfg["account"], cfg["region"]
    worker = {k: cfg[k] for k in ("types", "data_volume", "subnet", "group", "ami")}
    if "worker" in cfg:
        if not re.fullmatch(r"[a-z][a-z0-9-]{0,30}", cfg["worker"]):
            raise ValueError("invalid worker name")
        worker["worker"] = cfg["worker"]
    if not re.fullmatch(r"\d{12}", account) or not re.fullmatch(
        r"[a-z]{2}-[a-z]+-\d+", region
    ):
        raise ValueError("invalid account or region")
    for key, prefix in (
        ("data_volume", "vol"),
        ("ami", "ami"),
        ("subnet", "subnet"),
        ("group", "sg"),
    ):
        if not re.fullmatch(prefix + r"-[0-9a-f]{8,17}", worker[key]):
            raise ValueError("invalid " + key)
    if len(set(worker["types"])) < 2 or not all(
        re.fullmatch(r"[a-z0-9-]+\.[a-z0-9]+", t) for t in worker["types"]
    ):
        raise ValueError("expected at least two distinct instance types")
    if not 1 <= cfg["slots"] <= 32 or not 60 <= cfg["idle_seconds"] <= 3600:
        raise ValueError("invalid slots or idle timeout")
    ec = f"arn:aws:ec2:{region}:{account}:"
    disk = ec + "volume/" + cfg["data_volume"]
    inst, vol, req = [
        ec + kind + "/*" for kind in ("instance", "volume", "spot-instances-request")
    ]
    log = f"arn:aws:logs:{region}:{account}:log-group:/aws/lambda/{NAME}:*"
    create = {
        "aws:RequestTag/ManagedBy": "rlock",
        "aws:RequestTag/RlockDisk": cfg["data_volume"],
    }
    managed = {"ec2:ResourceTag/ManagedBy": "rlock"}
    candidate = {**managed, "ec2:ResourceTag/RlockDisk": cfg["data_volume"]}
    statements = []

    def allow(action, resources, equals=None, **conditions):
        if equals:
            conditions["StringEquals"] = equals
        statement = {"Effect": "Allow", "Action": action, "Resource": resources}
        if conditions:
            statement["Condition"] = conditions
        statements.append(statement)

    allow(["logs:CreateLogStream", "logs:PutLogEvents"], log)
    allow(
        [
            "ec2:DescribeVolumes",
            "ec2:DescribeInstances",
            "ec2:DescribeSpotInstanceRequests",
        ],
        "*",
        {"aws:RequestedRegion": region},
    )
    allow(
        "ec2:RunInstances",
        inst,
        {
            **create,
            "ec2:InstanceType": cfg["types"],
            "ec2:InstanceMarketType": "spot",
            "ec2:MetadataHttpTokens": "required",
        },
    )
    allow(
        "ec2:RunInstances",
        vol,
        {**create, "ec2:VolumeType": "gp3"},
        Bool={"ec2:Encrypted": "true"},
        NumericLessThanEquals={"ec2:VolumeSize": "12"},
    )
    allow(
        "ec2:RunInstances",
        [
            f"arn:aws:ec2:{region}::image/" + cfg["ami"],
            ec + "subnet/" + cfg["subnet"],
            ec + "security-group/" + cfg["group"],
            ec + "network-interface/*",
            req,
        ],
    )
    allow(
        "ec2:CreateTags",
        [inst, vol, req],
        {**create, "ec2:CreateAction": "RunInstances"},
    )
    allow(
        ["ec2:CreateTags", "ec2:DeleteTags"],
        disk,
        managed,
        **{
            "ForAllValues:StringEquals": {
                "aws:TagKeys": ["RlockMove", "RlockSpotHistory"]
            }
        },
    )
    allow("ec2:GetConsoleOutput", inst, candidate)
    allow("ec2:AttachVolume", disk, managed)
    allow(["ec2:AttachVolume", "ec2:TerminateInstances"], inst, candidate)
    if "worker" in worker:
        initial = {**managed, "ec2:ResourceTag/RlockWorker": worker["worker"]}
        allow("ec2:TerminateInstances", inst, initial)
        allow("ec2:CancelSpotInstanceRequests", req, initial)
    allow("ec2:CancelSpotInstanceRequests", req, candidate)
    role = {
        "AssumeRolePolicyDocument": {
            "Version": "2012-10-17",
            "Statement": [
                {
                    "Effect": "Allow",
                    "Principal": {"Service": "lambda.amazonaws.com"},
                    "Action": "sts:AssumeRole",
                }
            ],
        },
        "Policies": [
            {
                "PolicyName": NAME,
                "PolicyDocument": {"Version": "2012-10-17", "Statement": statements},
            }
        ],
    }
    source = Path(__file__).with_name("recovery.py").read_text()
    code = source.replace(
        'USER_DATA = ""', "USER_DATA = " + repr(base64.b64encode(data).decode())
    )
    function = {
        "FunctionName": NAME,
        "Handler": "index.handler",
        "Runtime": "python3.13",
        "Timeout": 45,
        "MemorySize": 192,
        "ReservedConcurrentExecutions": 1,
        "Role": {"Fn::GetAtt": ["Role", "Arn"]},
        "Code": {"ZipFile": code},
        "Environment": {"Variables": {"WORKER": json.dumps(worker, sort_keys=True)}},
    }
    target = {"Fn::GetAtt": ["Function", "Arn"]}
    rule = {
        "Name": NAME,
        "ScheduleExpression": "rate(1 minute)",
        "State": "ENABLED" if enabled else "DISABLED",
        "Targets": [
            {"Arn": target, "Id": "Worker", "RetryPolicy": {"MaximumRetryAttempts": 0}}
        ],
    }
    permission = {
        "Action": "lambda:InvokeFunction",
        "FunctionName": target,
        "Principal": "events.amazonaws.com",
        "SourceArn": f"arn:aws:events:{region}:{account}:rule/{NAME}",
    }
    return {
        "Resources": {
            "Role": {"Type": "AWS::IAM::Role", "Properties": role},
            "Logs": {
                "Type": "AWS::Logs::LogGroup",
                "Properties": {
                    "LogGroupName": "/aws/lambda/" + NAME,
                    "RetentionInDays": 14,
                },
            },
            "Function": {
                "Type": "AWS::Lambda::Function",
                "DependsOn": "Logs",
                "Properties": function,
            },
            "Permission": {"Type": "AWS::Lambda::Permission", "Properties": permission},
            "Schedule": {
                "Type": "AWS::Events::Rule",
                "DependsOn": "Permission",
                "Properties": rule,
            },
        }
    }


def pool_template(settings, enabled):
    if not settings:
        raise ValueError("empty pool")
    first, boot = settings[0]
    result = template(first, boot, enabled)
    if len(settings) == 1:
        return result
    resources = result["Resources"]
    function = resources["Function"]["Properties"]
    statements = resources["Role"]["Properties"]["Policies"][0]["PolicyDocument"][
        "Statement"
    ]
    variables = function["Environment"]["Variables"]
    workers = [json.loads(variables["WORKER"])]
    for cfg, data in settings[1:]:
        if any(first[k] != cfg[k] for k in ("account", "region", "profile")):
            raise ValueError("pool identity mismatch")
        if any(
            w["subnet"] == cfg["subnet"]
            or w["data_volume"] == cfg["data_volume"]
            or w.get("worker", "a") == cfg.get("worker", "a")
            for w in workers
        ):
            raise ValueError("pool needs distinct names, subnets and disks")
        peer = template(cfg, data, enabled)["Resources"]
        for statement in peer["Role"]["Properties"]["Policies"][0]["PolicyDocument"][
            "Statement"
        ]:
            if statement not in statements:
                statements.append(statement)
        worker = json.loads(
            peer["Function"]["Properties"]["Environment"]["Variables"]["WORKER"]
        )
        if data != boot:
            worker["bootstrap"] = len(workers)
            function["Code"]["ZipFile"] += (
                "\nBOOTS["
                + str(len(workers))
                + "]="
                + repr(base64.b64encode(data).decode())
                + "\n"
            )
        workers.append(worker)
    variables["WORKER"] = json.dumps(workers, sort_keys=True)
    function["Timeout"] = min(55, 30 + 10 * len(workers))
    return result


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("settings", type=Path)
    parser.add_argument("--enable", action="store_true")
    parser.add_argument("--peer", type=Path, action="append", default=[])
    args = parser.parse_args()
    cfg = json.loads(args.settings.read_text())
    caller = subprocess.check_output(
        [
            "aws",
            "--profile",
            cfg["profile"],
            "--region",
            cfg["region"],
            "sts",
            "get-caller-identity",
            "--query",
            "Account",
            "--output",
            "text",
        ],
        text=True,
    )
    if caller.strip() != cfg["account"]:
        raise SystemExit("AWS account mismatch")
    data = bootstrap.user_data(args.settings.resolve().parent, cfg, True)
    settings = [(cfg, data)]
    for path in args.peer:
        peer = json.loads(path.read_text())
        settings.append((peer, bootstrap.user_data(path.resolve().parent, peer, True)))
    print(json.dumps(pool_template(settings, args.enable)))


if __name__ == "__main__":
    main()
