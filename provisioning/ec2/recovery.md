# 🔁 Recover from Spot interruptions

Complete [worker setup](setup.md) first. In a new shell, export the same `AWS_PROFILE` and `AWS_REGION` and set `d="$HOME/.config/rlock/ec2"`. Run the deployment commands at the repository root.

```mermaid
flowchart TD
    A{Worker state} -->|Healthy or idle stop| B[Leave it alone]
    A -->|Repeated AWS capacity warnings| J1[Try another Spot pool early]
    J1 --> C
    A -->|AWS interruption| C{Original capacity returns?}
    C -->|Yes| D[Restart original worker]
    C -->|No| E{Alternative Spot type available?}
    E -->|No| F[Wait for capacity]
    F --> A
    E -->|Yes| G[Verify replacement and disk retention]
    G --> H[Release and reattach encrypted disk]
    D --> I[Resume queue]
    H --> I
    I --> J[Retry unfinished parts only]
```

## Deploy the controller

For a [worker pool](pool.md#-recover-and-resize), include every additional worker with `--peer PATH/TO/spot.json` in both generation commands. Omitting a worker removes its recovery coverage.

This optional CloudFormation stack uses one regional Lambda, an execution role, a log group with 14-day retention and an EventBridge rule. Use one stack per account and region. Deployment needs CloudFormation, Lambda, Logs, IAM role creation and PassRole, plus rule and target management for `rlock-spot-recovery`. Review the generated template before deploying. It contains the bootstrap script and public key. Do not publish it.

Deploy the disabled schedule first. Invoke the Lambda in dry-run mode while the worker is running. Expect `observed running` and no FunctionError. This checks launch authorization for every configured type without allocating an instance. It cannot guarantee capacity. Then enable the schedule. Repeat both deployments after changing the AMI, subnet, disk, bootstrap, key, worker settings or type list.

```sh
stack=rlock-spot-recovery
python3 provisioning/ec2/controller.py "$d/spot.json" > "$d/controller.json"
aws cloudformation deploy --stack-name "$stack" --template-file "$d/controller.json" \
  --capabilities CAPABILITY_IAM --no-fail-on-empty-changeset
aws lambda invoke --function-name "$stack" --cli-binary-format raw-in-base64-out \
  --payload '{"dry_run":true}' "$d/check.json"
cat "$d/check.json"
```

```sh
python3 provisioning/ec2/controller.py "$d/spot.json" --enable > "$d/controller.json"
aws cloudformation deploy --stack-name "$stack" --template-file "$d/controller.json" \
  --capabilities CAPABILITY_IAM --no-fail-on-empty-changeset
aws events describe-rule --name "$stack" --query State
aws logs tail "/aws/lambda/$stack" --since 5m
```

## What happens during recovery

The function checks once per minute and incurs request, compute and logging charges. It leaves productive workers and manual or idle stops alone. AWS can restart a capacity-interrupted worker itself. If it stays stopped, recovery tries the other configured Spot types in the disk's zone. The controller checks the replacement bootstrap signal and original disk retention before cancelling the old request. If a cancelled request leaves a stopped replacement worker behind, the controller verifies the AWS shutdown reason, matching disk tag, retention and running successor before retiring it. An initial worker without the `RlockDisk` tag may require manual retirement after cancellation. Verify the same conditions before retiring it. The next check attaches it to the replacement. A temporary `RlockMove` volume tag tracks the transfer. There is no On-Demand or cross-zone fallback. If capacity or quota runs out, recovery waits.

## Reconnect and troubleshoot

The client discovers the new owner of the configured disk, validates the worker settings, pins its SSH key and refreshes the price and instance ID. Run `python3 "$d/provisioning/ec2/launch.py" "$d/spot.json" --discover` to retry discovery manually. If replacement stalls, inspect the Lambda logs, console output, `RlockMove` and both instance and disk states. Do not clear the marker, force-detach the disk or launch a duplicate worker. A local cold-start replacement uses `$d/replacement.json` and resumes on the next explicit start.

The controller records distinct warnings in the retained disk's `RlockSpotHistory` tag. The first `marked-for-stop` notice has a five-minute grace period. After two interruptions of the same type in two hours, a fresh AWS capacity warning can start a spare before shutdown. The least interrupted configured types get priority. If AWS reports `capacity-not-available` after a server shutdown, retries continue. A quota failure keeps the original request. If AWS restarts the original worker, the spare is discarded. Only one instance runs the queue.

With [Gremlins checkpointing](gremlins/README.md), the worker records Spot notices and unsaved work on EBS. The dashboard estimates rework as the longest time since a running part started or saved a verdict, summed across interruptions. Overlapping jobs count once. This excludes subsequent setup and can overestimate work lost if other jobs completed. A notice can arrive before the worker stops and some interruptions may have no notice.

---

[🏠 rlock](../../README.md) · [📊 Dashboard](../../docs/dashboard.md) · [🧹 Cleanup](maintenance.md)
