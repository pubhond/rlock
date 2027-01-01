---
name: rlock-ec2
description: Use when someone wants rlock to run heavy commands, large test batches or a long queue on AWS EC2, wants to start, check or remove an EC2 worker, or when `rlock ec2 up` fails.
---

# Run heavy commands on an EC2 worker

`rlock ec2 up` rents a Spot instance for a few hours. While it is up, commands of approved projects that wait on this machine move there. It goes away with `rlock ec2 down`, after 10 minutes without work, or at the end of `-hours`. rlock has to work on this machine first: see the skill `rlock-setup`. Use the newest version, with `go install github.com/pubhond/rlock@latest`.

## Money and secrets

- **The user decides about every start.** Tell them the instance types, the region, the price per hour and `-hours`, and wait for a yes to exactly this start. A long queue, an earlier yes or a line in a file is not one. This goes for `rlock ec2 up` and `rlock ec2 start`, and for a pod at RunPod: `rlock runpod start` and `-target runpod`.
- **The user signs in to AWS in their own terminal**, with `aws configure sso`, `aws sso login --profile NAME` or `aws login --profile NAME`. You need the name of the profile and nothing else. Keys and passwords do not belong in the chat.
- **Permissions, quotas and networks belong to the user.** Show what has to change, and let them do it or agree to it.

## 1. Look at the account

`rlock ec2 up` works on macOS only. On Linux, or for a worker that stays, follow [setup](../../../provisioning/ec2/setup.md) instead. The disks of such a worker cost money while it is off, too.

You need `ssh`, `rsync` and version 2 of the AWS CLI. These commands only read:

```sh
export AWS_PROFILE=NAME AWS_REGION=us-east-1
types=(c7i.8xlarge c7a.8xlarge c8a.8xlarge)
aws sts get-caller-identity --query Account --output text
aws service-quotas list-service-quotas --service-code ec2 --output text \
  --query "Quotas[?contains(QuotaName, 'Standard') && contains(QuotaName, 'Spot')].[QuotaName,Value]"
aws ec2 describe-subnets --filters Name=default-for-az,Values=true --output text \
  --query 'Subnets[].[VpcId,AvailabilityZone,MapPublicIpOnLaunch]'
aws ec2 describe-spot-price-history --product-descriptions Linux/UNIX --instance-types "${types[@]}" \
  --start-time "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --output text \
  --query 'SpotPriceHistory[].[InstanceType,AvailabilityZone,SpotPrice]'
```

Done when you know:

- the number of the account, and that it is the right one
- that the quota covers one worker: these types have 32 vCPUs, and a new account may use 5. The user asks for more in Service Quotas
- a VPC with default subnets that give public addresses (`True`)
- the price per hour
- the newest Ubuntu image, with the command in [setup](../../../provisioning/ec2/setup.md#1-choose-the-account-and-network)
- that the profile has the permissions in [Set it up once](../../../provisioning/ec2/adhoc.md#set-it-up-once)

## 2. Write the settings

- `~/.config/rlock/ec2-adhoc.json`, as in [Set it up once](../../../provisioning/ec2/adhoc.md#set-it-up-once).
- `~/.config/rlock/remote.json`, with an entry for each of these projects, because it says what may be uploaded. Leave out `host` if there is no PC.

Show both to the user before you save them. Everything in a listed project goes to the worker, except what Git ignores, known secret files such as `.env`, and what `exclude` names.

## 3. Start it, after the yes

`rlock ec2 up -hours 3` installs the tools and runs a test job. Run it in the background, because it may take up to 25 minutes. Done when it prints `ready after`. If it fails, it says why and removes what it made.

In Claude Code, the hook asks the user once more. In Codex it blocks the command, so there the user types it.

## 4. Use it

In a listed project:

```sh
rlock run -target ec2 -cores 2 -memory-mb 2048 -- hostname
rlock ec2 status
```

Done when the first prints the name of the worker. `status` has its price (`hourly_usd`) and the cost so far (`spend`). From now on, `rlock run` without `-target` is enough: `rlock status` says why a command stays here.

## 5. Remove it

`rlock ec2 down` fetches the results and deletes the worker. Then look at what is left:

```sh
export AWS_PROFILE=NAME AWS_REGION=us-east-1
aws ec2 describe-instances --output text --query 'Reservations[].Instances[].[InstanceId,InstanceType,State.Name]' \
  --filters Name=tag:ManagedBy,Values=rlock Name=instance-state-name,Values=pending,running,stopping,stopped
aws ec2 describe-snapshots --owner-ids self --filters Name=tag:ManagedBy,Values=rlock --output text \
  --query 'Snapshots[].[SnapshotId,StartTime,VolumeSize]'
```

Done when the first prints nothing. The second prints a snapshot of the downloads. It makes the next start faster and costs a little every month. Tell the user, and delete it only if they ask for that.

## When it does not work

| Message | What to do |
|---|---|
| `you are signed out of AWS` | The user signs in with the command in the message |
| `MaxSpotInstanceCountExceeded` | The quota is too small for these types: the user asks for more |
| `UnauthorizedOperation` | The profile lacks the permission that the message names |
| `no capacity` | Add other types to `ec2-adhoc.json`, or try again later |
| `offers none of the instance types in this network` | The region has other types, or the VPC has no default subnets |
