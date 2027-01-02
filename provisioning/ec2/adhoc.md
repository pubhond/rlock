# ⚡ EC2 worker for a few hours

```sh
rlock ec2 up             # -hours 6 is the longest life unless you say otherwise
rlock run -target ec2 -cores 4 -memory-mb 4096 -- go test ./...
rlock ec2 down           # or leave it idle for 10 minutes
```

`up` takes the zone and type with the best Spot capacity rating, and the cheapest of those that are equal. It installs the tools, runs a test job and then accepts jobs. Starting a worker works on macOS only, because a launchd job removes it again.

## Jobs that wait on this machine move there

While the worker is up, a job of an approved project that waits for the `heavy` lock goes to the worker as soon as there is room for it. When the PC is busy and the worker has room, a new job goes to the worker too, instead of waiting for the PC. A job that already waits at the PC leaves the queue there for the worker, as long as it has not started. You see its output and exit code as usual, and the files that it creates or changes come back. `rlock status` says why a job stays.

| | |
|---|---|
| **Goes along** | The checkout, and scripts and other files outside it that the command names, such as in `/tmp`. Paths are translated both ways |
| **Comes back** | Created and changed files, except those that Git ignores. A file that changed here meanwhile is left alone, and the worker's version is kept with the results. So are files that configure an agent or an editor, and [a few others](../../docs/pc.md#files-and-environment). rlock prints the name of every file that it writes. Files that the job deleted stay here |
| **Stays here** | Jobs that need Git history, Go jobs that need a private module (`go env GOPRIVATE`) that is not vendored and that you do not [send along](#private-packages), commits, `gh` or a container on this machine, jobs that use a path such as `/tmp/out` inside a container, programs that the worker lacks, everything that `remote.json` keeps off the PC, jobs that get something on standard input, jobs behind another one of the same worktree, and jobs with `-alone`, `-must-finish`, `-resource`, `-detach` or `-target here` |
| **Comes back to the queue** | A job whose worker disappears, that `down` cancels, or that the worker could not start, such as when the command itself is not there. It gets its old place. A job that ran keeps its exit code, also 75, 125 or 127, and does not run again by itself |

- `-target here` keeps a job here. `-target local` only rules out the PC, so such a job can move too. `"targets": {"ec2": {"allow": false}}` in `config.json` stops all moves.
- The project needs an entry in [`remote.json`](../../docs/configuration.md#remotejson), because that file says what may be uploaded. Without a PC, leave out `host`: `{"projects": {"/absolute/path/to/approved/git/checkout": {"exclude": ["private"]}}}`.
- `-needs cores=4,mem=3g` gives rlock the size of the job. Without it, rlock uses earlier runs, else 4 cores and 8 GB, or 8 cores and 16 GB for browser tests.
- Environment variables do not go along, except those in `forward_env` of the project. List a variable in `local_env` to keep jobs here while it is set. The worker removes the values when the job ends. Until then, other jobs on that worker can read them.
- A job that needs a service on this machine, such as a database on `localhost`, fails there. Keep it here with `-target here` or a `local` pattern in `remote.json`.
- Login files and hidden folders in your home folder never go along. A job that names one stays here.
- **When the disk fills up**, the worker makes room by itself. Below 20 GB it removes Go build results that no job used in the last 2 hours, oldest first. Below 5 GB no other job starts there until a running one ends, and no job moves there. If no job runs, it also removes the other build results, the containers that jobs left running and what Docker does not use. Results that were not collected stay. A job that failed meanwhile says in its log that the disk was full.
- The worker runs Linux. A job that fails there says so, with the command that repeats it here.

## Private packages

A worker has no login for your private repositories or registries, and it should not get one. Instead, rlock can send the packages themselves. It sends none until you list them in [`remote.json`](../../docs/configuration.md#remotejson):

```json
{
  "projects": {
    "/absolute/path/to/approved/git/checkout": {
      "send_go_modules": ["github.com/acme/*"],
      "send_folders": {"PIP_FIND_LINKS": "/absolute/path/to/wheels"}
    }
  }
}
```

- **Go:** `send_go_modules` takes patterns as in `GOPRIVATE`. rlock copies the versions that `go.mod` and `go.sum` name from the module cache of this machine, and Go on the worker reads them from there through `GOPROXY`. Your `go.mod` stays as it is, and Go still checks `go.sum`. A line with `.`, `..`, `!`, a backslash or an empty part in a module path or version is left out. If a version is not in the cache, run `go mod download` first.
- **Everything else:** `send_folders` sends a folder with every job and sets a variable to the place of the copy. Use the variable that your package manager reads, and keep the folder small:

| Tool | Variable | Folder with |
|---|---|---|
| pip | `PIP_FIND_LINKS` | wheels, from `pip download` or `pip wheel` |
| uv | `UV_FIND_LINKS` | wheels |
| anything that a script of yours installs | a name that you choose | what the script needs |

- A folder with a login file, such as `.npmrc`, or with a symbolic link is refused.
- The copies are deleted when the job ends. Go keeps unpacked modules in its cache, so rlock removes those before it makes the snapshot. What a job builds from them stays on the worker until that is deleted. On a [worker that you keep](setup.md), the modules stay in its cache.
- Every other job on the same worker can read them, because [jobs are not separated](../../SECURITY.md#what-rlock-does-not-protect-against). Do not list a package that the other projects on the worker may not see.
- An image that a job builds does not get them by itself. Pass them on as your Dockerfile expects, such as with `--build-context`.
- This is for EC2. A [second computer](../../docs/pc.md) can have a login of its own.

## What happens afterwards

| When | What |
|---|---|
| 10 minutes without a job (`idle_minutes` in `ec2-adhoc.json`, from 5 to 30), or `rlock ec2 down` | This machine collects all results, copies the downloads to a blank disk, saves a snapshot of that disk and deletes the worker, its disks and the security group |
| 40 minutes without a job | The worker deletes itself, in case this machine was asleep |
| 30 minutes before the end of `-hours` | No new jobs. The worker goes as soon as it is empty |
| 15 minutes before the end | Jobs that still run are cancelled and reported as lost, with the command to send them again |
| The end of `-hours` | This machine deletes the worker through AWS, also if it does not answer or refuses. Results that were not collected are lost and listed |
| You are signed out of AWS | Results are still collected and the worker deletes itself. A notification asks you to sign in, so that the security group can go too |

- Before the end of `-hours`, `rlock ec2 down` refuses while jobs run or wait there, and keeps a worker that does not answer. `-force` cancels the jobs. It also deletes a worker that does not answer, refuses or hangs, or whose results cannot be fetched, and lists the jobs that are lost.
- rlock waits at most 10 minutes for a worker to stop its jobs and hand over the results. Before the end of `-hours` it then tries again later, and what has arrived is kept.
- The worker also has a timer of its own, but a job can cancel it. The limit is certain only while this machine is awake and signed in to AWS.
- The snapshot holds downloads only: npm, Playwright browsers, Go modules and Docker images that were pulled. Jobs can change them, so read [what that means](../../SECURITY.md#what-rlock-does-not-protect-against). The disk it is made of never held project files or [private packages](#private-packages) that rlock sent. An image of your own that a job pulled from or pushed to a registry counts as pulled, so it is in the snapshot too. It is the only thing that stays.
- Every new worker installs the tools of [`tools.sh`](tools.sh) (Terraform, uv, Copier, ShellCheck, actionlint, TFLint, Trivy, sqlc, goose, misspell, docker buildx, buf, pnpm, agent-browser and Gremlins) as root, in `/usr/local`, which the account of the jobs cannot write. Node, Go and golangci-lint come the same way. If they cannot be downloaded, `rlock ec2 up` says so and the worker starts without them.
- A program that a job installs with `npm install -g` comes first, and only for that job. One from `go install` is found after the tools and the system programs: to run another version of a tool, name it in full, as in `"$(go env GOPATH)/bin/actionlint"`.
- The system `python3` of a worker has `openpyxl`, for tests that read or write Excel files.
- The log of the clean-up is `~/.local/state/rlock/ec2-cleanup.log`.

## Set it up once

Create `~/.config/rlock/ec2-adhoc.json`. `projects` are the absolute roots of approved checkouts, and each covers its linked worktrees and clones with the same `origin`. [Setup](setup.md#1-choose-the-account-and-network) shows how to find the image. The network must be a VPC with default public subnets.

A new AWS account may use 5 vCPUs of Spot instances, and the types below have 32. Ask for more first, in Service Quotas under **All Standard (A, C, D, H, I, M, R, T, Z) Spot Instance Requests**.

```json
{
  "profile": "your-profile",
  "account": "123456789012",
  "region": "us-east-1",
  "ami": "ami-REPLACE",
  "vpc": "vpc-REPLACE",
  "types": ["c7i.8xlarge", "c7a.8xlarge", "c8a.8xlarge"],
  "slots": 24,
  "projects": ["/absolute/path/to/approved/git/checkout"]
}
```

### arm64 workers

Graviton types, such as `c8g.8xlarge`, have an arm64 processor. To allow them, give `ami` an image for each processor and add the types:

```json
{
  "ami": {"x86_64": "ami-REPLACE", "arm64": "ami-REPLACE"},
  "types": ["c7i.8xlarge", "c8g.8xlarge"]
}
```

- [Setup](setup.md#1-choose-the-account-and-network) shows how to find the image. For arm64, write `arm64` instead of `amd64` in the name.
- `up` still takes the best capacity rating first and the lowest price second. To get an arm64 worker for certain, list only those types.
- Each processor has a snapshot of its own. A snapshot without the tag `RlockArch` counts as x86_64.
- Jobs get the Linux arm64 build of their packages and images. Keep a job that needs x86, such as one with Microsoft Edge or with an image for amd64 only, on this machine with a `local` pattern in [`remote.json`](../../docs/configuration.md#remotejson).
- If your permissions name instance types or images, add the new ones there too.

### Permissions

The profile needs these EC2 actions. Limit those that change something to your region and, where AWS allows it, to what has the tag `ManagedBy=rlock`. [Setup](setup.md#1-choose-the-account-and-network) has more on the account, the quota for Spot instances and the prices.

| For | Actions |
|---|---|
| Looking | `DescribeInstances`, `DescribeSubnets`, `DescribeVolumes`, `DescribeSnapshots`, `DescribeSecurityGroups`, `DescribeSpotInstanceRequests`, `DescribeSpotPriceHistory`, `GetConsoleOutput` |
| Starting | `RunInstances`, `CreateTags`, `CreateSecurityGroup`, `AuthorizeSecurityGroupIngress` |
| Removing | `TerminateInstances`, `CancelSpotInstanceRequests`, `DeleteVolume`, `DeleteSecurityGroup`, `RevokeSecurityGroupIngress` |

With `GetSpotPlacementScores` as well, `up` can read the capacity ratings; without it the cheapest offer is used. AWS can still take a worker back at any time, with two minutes notice. Its unfinished jobs are then lost and listed.

The snapshot needs these. Without them the worker still comes and goes, and the caches are downloaded again each time.

| Action | Resource | Condition |
|---|---|---|
| `ec2:CreateSnapshot` | `volume/*` | `ec2:ResourceTag/ManagedBy` is `rlock` |
| `ec2:CreateSnapshot` | `snapshot/*` | `aws:RequestTag/ManagedBy` is `rlock` |
| `ec2:CreateTags` | `snapshot/*` | the same request tag, and `ec2:CreateAction` is `CreateSnapshot` |
| `ec2:DeleteSnapshot` | `snapshot/*` | `ec2:ResourceTag/ManagedBy` is `rlock` |
| `ec2:RunInstances` | `snapshot/*` | `ec2:ResourceTag/ManagedBy` is `rlock` |

`up` refuses while `ec2.json` names a worker or pool that you keep. Everything it makes has the tags `ManagedBy=rlock` and `RlockAdhoc=yes`, and it never deletes anything without the second one.

---

[🏠 rlock](../../README.md) · [▶️ Run a batch](jobs.md) · [☁️ All EC2 guides](README.md)
