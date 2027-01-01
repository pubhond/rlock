# ☁️ Spot worker pools

A pool is a private list of workers in one account and region. Each worker owns a subnet, encrypted data disk, job queue and caches. Its EC2 instance can stop or be replaced. Use separate availability zones so a single Spot pool shortage affects fewer jobs.

```mermaid
flowchart TD
    C["rlock run -target ec2"] --> S{Eligible workers}
    S -->|parts 1 and 3| A[Worker A]
    S -->|parts 2 and 4| B[Worker B]
    A --- DA[(Disk A)]
    B --- DB[(Disk B)]
    A --> R[Collect by batch ID]
    B --> R
    L[Scheduled recovery] --> A
    L --> B
```

## Use a configured pool

```sh
rlock ec2 status
rlock ec2 list
rlock ec2 start b
rlock run -target ec2 -worker b -cores 8 -memory-mb 16384 -- npx playwright test --workers=8
rlock ec2 stop b
```

- Omit `-worker` for automatic placement. Use `-target ec2` explicitly. The local and PC rules stay unchanged.
- Submitting a job never starts a worker. Start one with `rlock ec2 start b`. rlock uses live CPU, memory and slot reservations to choose between the workers that run. Each worker independently admits parts, checks for competing resources and stops after its idle timeout. Manual stop refuses active jobs and transfers.
- A single command is indivisible. For parallelism, provide independent parts. Part names become `RLOCK_PART`. Commands that bind the same ports can run on different machines. A resource name serializes those jobs within each machine. It cannot protect an external database shared by multiple hosts.
- Your machine assigns parts when submitting and saves the worker names under `ec2/routes/BATCH_ID.json`. Preserve those private files and worker names until collection. Older batches default to A. Eligible queued parts can move when work stealing is enabled. Submitted jobs keep running when your machine is disconnected. If submission is interrupted, check the printed batch ID on each worker before resubmitting missing work.
- Run `rlock ec2 collect BATCH_ID` from the intended checkout. The workers owning the batch must be running. It retrieves the separate part directories under one local batch ID. Status and dashboard reads never start a worker.

## 🔄 Work stealing

Enable this on one coordinating machine with Python 3 and upgraded rlock workers. The coordinator needs access to the same private configuration, AWS profile and SSH keys as `rlock ec2 status`. From the rlock repository run

```sh
d="$HOME/.config/rlock/ec2"
install -d -m 700 "$d/provisioning/ec2"
install -m 600 provisioning/ec2/balance.py provisioning/ec2/move.py "$d/provisioning/ec2/"
printf '%s\n' '{"enabled":true}' > "$d/steal.json"
rlock ec2 balance
```

Schedule `rlock ec2 balance` every two minutes with launchd or cron. Use the full path to rlock and include the AWS CLI and Python in PATH. One pass moves at most two waves of queued parts to an already running peer. It leaves a small queue imbalance alone while both hosts have work. It never starts a stopped instance. If the coordinator sleeps, workers continue their own queues and transfers resume on the next pass.

- Only batches that this machine sent move, and only for the checkout and parts that it recorded. The batch IDs in `legacy` are the exception. The command, the copied files and variables are not checked, so enable this only if you trust the jobs on all these workers alike. After an update of rlock, run the `install` command above again.
- New detached multi-part batches with automatic placement are eligible. Jobs pinned with `-worker`, jobs with a named resource, and any part with an execution directory or checkpoints stay put. Both workers must allow the project. Use portable inputs and keep machine-specific dependencies on both hosts.
- Snapshots and inputs travel over the coordinator's authenticated SSH connections. The target stages the files before the source releases ownership under the queue lock. A transfer journal in `ec2/routes` lets the next pass finish an interrupted move. Keep both disks and the private routes directory until collection.
- Starting collection freezes placement for that batch. If a transfer was already in progress, rerun `rlock ec2 balance` and retry collection. To stop new moves set `enabled` to `false` and allow outstanding transfers to finish before removing the schedule.

## 🧪 Frontend batches

In a project with a Playwright config, partition the suite using Playwright's native sharding. For independent shards the following example can use two workers. Each host runs one shard at a time because both use the same ports.

```sh
rlock run -target ec2 -detach -wait 12h -parts 1,2,3,4 -cores 8 -memory-mb 16384 -resource host-ports -- \
  bash -ec 'npm ci --prefer-offline && npx playwright test --shard="$RLOCK_PART/4" --workers="$PLAYWRIGHT_WORKERS"'
```

For frontend mutation testing, assign disjoint file groups to the parts and have the project's runner select its group from `RLOCK_PART`. Save each report under `RLOCK_OUTPUT`. Size the job for Node, browsers and any containers, and set the tool's own concurrency limit. A Spot interruption can repeat the current part. The [Gremlins journal](gremlins/README.md) only covers Go mutation tests.

## Add a worker

Complete [setup](setup.md) for A first. Use the same profile and region. Keep the approved project list up to date. The examples below assume a shell at the repository root with `AWS_PROFILE` and `AWS_REGION` exported. Choose a public subnet in a second zone of the same VPC. Allow this subnet in the private launch policy and check Spot capacity, prices and quota. Each example worker has 100 GiB of gp3 storage including its root, or roughly $8/month in us-east-1. Two 32-vCPU workers need 64 Spot vCPUs. A third overlapping replacement can need 96.

```sh
set -eu
umask 077
d="$HOME/.config/rlock/ec2"
b="$d/workers/b/ec2"
test ! -e "$b/launch-id"
install -d -m 700 "$b"
ln -s ../../../worker "$b/worker"
install -m 600 "$d/worker.pub" "$b/worker.pub"
subnet=subnet-REPLACE
zone=$(aws ec2 describe-subnets --subnet-ids "$subnet" --query 'Subnets[0].AvailabilityZone' --output text)
kind=c7i.8xlarge
rate=$(aws ec2 describe-spot-price-history --instance-types "$kind" --availability-zone "$zone" \
  --product-descriptions Linux/UNIX --start-time "$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
  --query 'SpotPriceHistory[0].SpotPrice' --output text)
jq --arg subnet "$subnet" --arg kind "$kind" --argjson rate "$rate" \
  'del(.data_volume) | .worker="b" | .subnet=$subnet | .type=$kind | .hourly_usd=$rate' \
  "$d/spot.json" > "$b/settings.json"
python3 -B provisioning/ec2/launch.py "$b/settings.json" --spot --dry-run
```

The next step launches billable Spot compute. Use `--finish` with the recorded launch ID if setup is interrupted. Avoid launching twice.

```sh
python3 -B provisioning/ec2/launch.py "$b/settings.json" --spot
instance=$(jq -r .instance "$b/../ec2.json")
volume=$(aws ec2 describe-instances --instance-ids "$instance" --output json | \
  jq -er '.Reservations[0].Instances[0].BlockDeviceMappings[] | select(.DeviceName=="/dev/sdf" and .Ebs.DeleteOnTermination==false) | .Ebs.VolumeId')
jq --arg volume "$volume" '.data_volume=$volume' "$b/settings.json" > "$b/spot.json"
cp -R "$d/provisioning" "$b/"
printf '%s\n' '{"workers":["b"]}' > "$d/pool.json"
rlock ec2 status
```

A is implicit. The active worker list in `pool.json` controls placement. Keep the peer's `projects` array synchronized with the primary for approved new worktrees. Add more lowercase names to the array for more workers. Use a unique name and subnet per disk. Workers must share the AWS profile, region and account. Only projects listed in both the primary and destination configs are eligible. Refresh the trusted launcher scripts in each directory after an upgrade. To install the optional [Gremlins tools](gremlins/README.md) on B, use `d="$HOME/.config/rlock/ec2/workers/b/ec2"` in that guide.

## 🔁 Recover and resize

Deploy [Spot recovery](recovery.md) with every worker included. For each template generation command, pass the primary settings first and one `--peer` per additional worker. The same Lambda checks each disk separately.

```sh
d="$HOME/.config/rlock/ec2"
python3 -B provisioning/ec2/controller.py "$d/spot.json" \
  --peer "$d/workers/b/ec2/spot.json" --enable > "$d/controller.json"
```

For an older primary created before worker tags, verify that its instance and Spot request carry the matching `RlockDisk` tag before scoping a shared controller. Use the deployment and dry-run verification commands from the recovery guide. Verify a result for every name. The controller keeps the interrupted worker's request if a replacement cannot be secured. During recovery the disk remains in its own availability zone.

To reduce the pool temporarily, allow idle shutdown. For permanent removal, finish and collect jobs, stop the worker, remove its name from the pool list, and redeploy recovery with the remaining workers. Retire only that worker's Spot request, instance and unneeded disk. Keep any shared security group, key and controller used by other workers.
