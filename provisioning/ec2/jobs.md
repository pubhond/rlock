# ▶️ Run EC2 batches

Use the absolute root of a checkout listed in your private `ec2.json`. These commands need a worker that is up. Only `rlock ec2 up`, or `rlock ec2 start` for a worker that you keep, starts one. Jobs that wait on your own machine can also [move to an ad hoc worker by themselves](adhoc.md#jobs-that-wait-on-this-machine-move-there).

```sh
cd /absolute/path/to/approved/git/checkout
rlock run -target ec2 -cores 4 -memory-mb 4096 -- go test ./...
rlock run -target ec2 -cores 8 -memory-mb 16384 -- npx playwright test --workers=8
rlock run -target ec2 -detach -wait 12h -parts a,b,c -cores 2 -memory-mb 3072 -- \
  bash -ec 'echo "$RLOCK_PART" > "$RLOCK_OUTPUT/part.txt"'
rlock ec2 list
rlock ec2 status
```

Wait for the batch ID before disconnecting. Run `rlock ec2 collect BATCH_ID` from the intended checkout to follow and retrieve results in `~/.local/state/rlock/ec2-results/BATCH_ID/PART/files`. They are removed after 14 days. None of these commands starts a worker. If an ad hoc worker is deleted before a job is done, `collect` says so and prints the command that sends it again. On macOS, run `rlock service install` after a binary upgrade. On Linux run `rlock dashboard` on loopback.

## Change or cancel a batch

```sh
rlock job status BATCH_ID
rlock job logs BATCH_ID -tail 200
rlock job edit BATCH_ID -wait 48h -memory-mb 8192    # parts that still wait
rlock job cancel BATCH_ID                            # or rlock ec2 cancel BATCH_ID
```

A detached batch gives up on parts that have not started after 24 hours unless you give `-wait`, at most 72h. These commands send the current worker script along, so workers set up earlier need no update. They need a worker that is up. For a batch that an older rlock sent, which this machine has no record of, use `rlock ec2 cancel` and `collect`. An edited or cancelled batch is no longer moved by work stealing. See [batches](../../docs/jobs.md#batches) for the differences from other jobs.

## Scheduling, storage and retries

- Run from an allowed Git checkout. An entry also covers linked worktrees and clones with the same `origin`. rlock preserves the relative working directory and sends a filtered Git snapshot including non-ignored untracked files. `exclude` and `include` of the project in [`remote.json`](../../docs/pc.md) apply here too, also to its linked worktrees and clones, and to RunPod. Without an entry there, nothing is sent to EC2. If that file cannot be read, nothing is sent. The last completed snapshot per checkout stays on disk for incremental transfers. Git metadata, the environment variables of your machine and local absolute paths are unavailable to the command.
- The optional inputs directory is copied separately. Only pass files you intend to share. It rejects symlinks and known credential filenames. Neither filter can detect arbitrary secrets embedded in source files. Avoid credentials in arguments.
- Each part runs the same argument vector with a distinct `RLOCK_PART` (default `main`). Use `-inputs DIR` and `RLOCK_INPUT` for shared inputs: the name of that folder is shown with the job, without a random end such as `.x7Yq2A`. Use `RLOCK_OUTPUT` for results. The worker starts a PostgreSQL server for each part and supplies `DATABASE_URL`, `DATABASE_MIGRATION_URL` and `DB_PORT` for scripts that create their own migrated database. `LOCAL_SERVICES` is a program that prints the address of that server when it is called with `postgres`.
- `-cores` and `-memory-mb` are scheduling estimates per part, defaulting to 2 vCPUs and 3072 MiB. The scheduler budgets all vCPUs, reserves the larger of 1 GiB or 1/16 of RAM, checks live available RAM and fills gaps with smaller jobs. It sets GOMAXPROCS and GOMEMLIMIT. These are soft limits. Include PostgreSQL, subprocesses and the checkout when estimating memory. Temporary workspaces and databases share a temporary filesystem capped at 38% of RAM. Logs and reports stay on EBS. The queue timeout applies per part from submission. An impossible request exits 2 and an expired wait exits 75.
- Wait for the printed batch ID from `-detach` before disconnecting. The queue survives logout. On reboot of an EC2 worker, unfinished parts start over, so commands must tolerate retries. Each finished part keeps its verdict even if another fails. A foreground invocation streams output and retrieves reports under `~/.local/state/rlock/ec2-results/<id>/<part>/files`. A file there that [configures an agent or an editor](../../docs/pc.md#files-and-environment) has `.held` behind its name, and links stay on the worker. `collect` returns the first nonzero part code in submission order. Repeat it after a connection loss. Monitor retained results and free disk space.
- `status`, `list` and the dashboard never start an instance. Listing needs a running worker. The dashboard adds ready time across Spot boots on the retained disk. It samples the scheduler heartbeat every five seconds and includes idle grace. It excludes provisioning, stopped time and On-Demand runs. The estimated rate comes from the active configuration or the zone's historical Spot price at the start of a previously unseen boot. The dashboard retains its last estimate while offline and flags missing rates as partial. Exclude disk, IP, transfer and taxes from comparisons with compute. Refresh the configured price when Spot prices change.
- The worker stops after the configured idle period even if the machine that sent the jobs is asleep. A persistent Spot interruption can leave it waiting for capacity in this zone. If `rlock ec2 start` encounters a capacity shortage, rlock retries every 30 seconds for up to eight minutes. Keep your ID and collect when capacity returns.

## 🧬 Checkpoint Gremlins

The optional [Gremlins setup](gremlins/README.md) keeps individual verdicts and test maps on the retained disk. It works for explicit EC2 jobs, including scripts that invoke `gremlins unleash`, when the job puts `~/queue/tools` first on its own `PATH`. A resumed part still prepares its tests and database. The dashboard counts saved verdicts separately from completed parts.

## Browser and Compose jobs

The Ubuntu worker installs Node 26, npm, Playwright 1.66.1 with Chromium, Firefox, WebKit, Google Chrome and Microsoft Edge, Xvfb, Docker Engine, Compose v2 and Buildx. The npm and Playwright caches live on the data disk. Run in the directory with your Playwright config.

```sh
rlock run -target ec2 -cores 8 -memory-mb 16384 -- npx playwright test --workers=8
rlock run -target ec2 -resource host-ports -- bash scripts/run-stack-tests.sh
```

For direct Node, npm and npx commands and recognised browser suites, rlock runs `npm ci --prefer-offline` at the nearest enclosing lockfile when available. Explicit npm install and ci commands handle their own installation. Scripts invoked from a repository root should install dependencies in nested web directories themselves.

Playwright and e2e commands default to eight cores and 16 GiB. The worker sets `PLAYWRIGHT_WORKERS` and collects the HTML report, `test-results` and `blob-report` from the working directory. Copy other results into `$RLOCK_OUTPUT`. Start any required app servers, migrations or Compose stack in the same job.

Commands mentioning Playwright, e2e or `docker compose` share the `host-ports` resource. Specify `-resource host-ports` for custom wrappers. Use a different name only for stacks with disjoint ports. Compose gets a job-specific project name. The worker removes containers, networks and volumes labelled with that generated project on exit. Keep raw Docker runs self-cleaning with `--rm` and tear down custom Compose project names in your script.

---

[🏠 rlock](../../README.md) · [📊 Monitor jobs](../../docs/dashboard.md) · [🔁 Spot recovery](recovery.md)
