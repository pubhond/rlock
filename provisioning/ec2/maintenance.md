# 🧹 EC2 maintenance

This is for a worker that you keep. An [ad hoc worker](adhoc.md) is removed with `rlock ec2 down`.

Use the account and region from [setup](setup.md). Run commands from the repository root. Confirm the IDs again if the controller recently replaced the worker.

```sh
d="$HOME/.config/rlock/ec2"
group=$(jq -r .group "$d/settings.json")
aws sts get-caller-identity
rlock ec2 status
```

## Disable or remove the worker

If you have a [pool](pool.md), follow its removal instructions first. Deleting a shared controller or security group affects all workers.

To pause fallback, run `aws events disable-rule --name rlock-spot-recovery`. Check for an in-flight move first. AWS can still restart a persistent request it interrupted. To remove the controller, delete its stack and wait for deletion before retiring the worker. Collect all wanted reports, confirm no pending jobs, and check the current instance and volume IDs again. Cancelling a disabled Spot request can terminate the stopped instance.

```sh
aws cloudformation delete-stack --stack-name rlock-spot-recovery
aws cloudformation wait stack-delete-complete --stack-name rlock-spot-recovery
instance=$(jq -r .instance "$d/../ec2.json")
request=$(aws ec2 describe-instances --instance-ids "$instance" --query 'Reservations[0].Instances[0].SpotInstanceRequestId' --output text)
aws ec2 cancel-spot-instance-requests --spot-instance-request-ids "$request"
aws ec2 terminate-instances --instance-ids "$instance"
aws ec2 wait instance-terminated --instance-ids "$instance"
aws ec2 delete-security-group --group-id "$group"
```

Skip stack commands if you did not deploy it and skip request cancellation for On-Demand. The retained volume continues billing until explicitly deleted. Check the disk's tags, backups and contents before deleting it in EC2. Move the private `ec2.json` out of the config directory to remove the target from rlock. Keep the key and recovery settings secure until the worker has been retired.

## Moving the data disk to Spot

Collect important results and confirm the queue is empty. Verify the data disk has deletion on termination disabled, record its volume ID, then stop and retire the disposable On-Demand instance. Wait until the data volume is available. Set the approximate Spot rate in settings, then run the following command in the same zone.

```sh
python3 provisioning/ec2/launch.py ~/.config/rlock/ec2/settings.json --spot-volume vol-REPLACE
```

This creates a persistent Spot request with stop on interruption and attaches the existing disk. The root survives normal stop/start. A replacement loads the worker code from this checkout. For permanent removal, cancel the persistent request, retire the instance and decide separately whether to keep the data volume. Retained volumes keep accruing charges.

If a zone is short of capacity, take an encrypted snapshot of the idle data disk with the same `ManagedBy=rlock` tag. Wait for the snapshot to complete. With a default VPC and permission to use its public subnets, the following command lets EC2 choose a zone and creates the worker's data disk from the snapshot.

```sh
python3 provisioning/ec2/launch.py ~/.config/rlock/ec2/settings.json --spot-snapshot snap-REPLACE
```

Verify the attached disk, SSH host key, queue and saved reports before removing redundant volumes or snapshots. Update settings for the selected subnet and hourly rate.

After migration, repeat [replacement setup](setup.md#4-install-replacement-support) and regenerate the [recovery stack](recovery.md) for the new volume and zone.

---

[🏠 rlock](../../README.md) · [🔧 Setup](setup.md) · [🔁 Spot recovery](recovery.md)
