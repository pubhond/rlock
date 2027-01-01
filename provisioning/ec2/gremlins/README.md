# 🧬 Resume a mutation run

Install once on a running [EC2 worker](../setup.md) from the rlock repository. The scripts and results stay under the worker account on encrypted EBS. Use your configured profile and region. Verify the instance is the expected disk owner before installing.

```sh
set -eu
d="$HOME/.config/rlock/ec2"
id=$(jq -er .instance "$d/../ec2.json")
ip=$(aws ec2 describe-instances --instance-ids "$id" --query 'Reservations[0].Instances[0].PublicIpAddress' --output text)
worker_ssh() {
  ssh -F /dev/null -i "$d/worker" -o IdentitiesOnly=yes -o StrictHostKeyChecking=yes \
    -o "HostKeyAlias=$id" -o "UserKnownHostsFile=$d/$id.hosts" "rlock@$ip" "$@"
}
tar -C provisioning/ec2/gremlins -cf - install.py runner.py journal.go.in watch.py smoke.sh |
  worker_ssh 'mkdir -p ~/queue/tools/src && cd ~/queue/tools/src && tar xf - && python3 -B install.py'
worker_ssh 'bash ~/queue/tools/src/smoke.sh && bash ~/queue/tools/src/smoke.sh legacy'
```

The installer checks the upstream Go module checksum, modifies a temporary copy of Gremlins v0.10.2 and installs a separate executable. Stock Gremlins stays in `/usr/local/bin`. The smoke tests interrupt a disposable package and compare resumed results with an independent run.

From an approved project run the usual command, for example

```sh
rlock run -target ec2 -detach -cores 2 -memory-mb 4096 -- \
  bash -ec '"$HOME/queue/tools/gremlins" unleash --test-selection --schemata --workers 1 ./internal/store -o "$RLOCK_OUTPUT/report.json"'
```

The job PATH ends with `~/queue/tools`, so a plain `gremlins` is the stock one. Call `"$HOME/queue/tools/gremlins"` for checkpoints. For a script that calls `gremlins` itself, start it with `PATH="$HOME/queue/tools:$PATH"`.

## What survives

- Test maps are shared by checkout identity and module across slots. Gremlins revalidates its own inputs.
- The journal under `~/queue/checkpoints/BATCH/PART/verdicts` saves each KILLED or LIVED result. Timeouts, errors and incomplete tests run again on retry. Keep inputs deterministic for the life of a batch. Submit a new batch when source, data or external dependencies change.
- Dispatch drains in seven-minute chunks within the same part. An in-flight mutation may take longer. Override with `RLOCK_GREMLINS_CHUNK=5m` inside the job. A chunk keeps the compiled tests, database and scheduler slot. A reboot still repeats setup.
- The worker polls IMDSv2 for Spot notices. On the dashboard, saved verdicts can include survivors. A completed report needs separate validation against the planned IDs, baseline and timeout policy.
- [Collect](../jobs.md) copies output files to the invoking checkout. A run on macOS does not automatically consume a Linux journal. Keep native caches outside the Go module and separate by environment. Compare the exact source, tests, dependencies, build options and planned IDs before using a report as a baseline.

Monitor free disk space. Retain the journal until results are verified and collected. Never delete checkpoints for running or queued parts.
