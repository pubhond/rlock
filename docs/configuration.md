# Settings

Every setting of every config file, and every environment variable. `rlock help config` prints this page in a terminal.

All files are optional. Without any, rlock queues the heavy commands of this machine, one at a time.

- **`config.json`** holds the settings of this machine, for all projects.
- **`.rlock.json`** holds the settings of one project, in its own folder.
- **`remote.json`** names a second computer that takes over jobs.
- **`worker.json`** is on that second computer, and says how it runs them.
- **`ec2-adhoc.json`** describes an EC2 worker that you start for a few hours.
- **`ec2.json`** names the EC2 worker that is up. rlock writes it.
- **`runpod.json`** describes a RunPod pod.

They are in `~/.config/rlock`, except `.rlock.json`. rlock never sends them anywhere. Keep them out of Git, apart from `.rlock.json`, because they hold the names of your machines and accounts.

## config.json and .rlock.json

Both files take the same settings. rlock starts with its own defaults, adds `config.json`, and then the `.rlock.json` in the folder of the command or the nearest folder above it. The search stops at the top of the Git repository. A worktree inside its main checkout counts as part of it. A nested repository or a submodule does not see the file of the one around it.

rlock only reads a `.rlock.json` that is a regular file, belongs to you or root, and that not everyone can write. It skips any other, and `rlock run` says so. A `resource` may only hold letters, digits, `.`, `_` and `-`, starts with a letter or digit, and is not `history` or `incoming`. rlock does not use another one, and `rlock run` says so.

- Lists of patterns add up: a project adds to the global list and cannot shorten it.
- For all other settings the project wins. `fair` and `disabled` are on as soon as one of the files says `true`.
- `project` only counts in `.rlock.json`. Settings under "Only in config.json" only count there.
- A pattern is a [Go regular expression](https://pkg.go.dev/regexp/syntax). In JSON, write each backslash twice.
- An amount of memory is a number with `m` or `g` behind it, such as `500m` or `3g`.
- rlock ignores a setting that it does not know, so check the spelling when one has no effect.

```json
{
  "jobs": 2,
  "match": ["make (integration|ui-e2e)(\\s|$)"],
  "ignore": ["--dry-run"]
}
```

### Which commands wait

- **`match`** (list of patterns): more commands that the agent hook sends to the queue. A pattern has to fit at the start of a command. The usual test and build commands are built in, see [projects](projects.md). `rlock run` queues every command, also without a pattern. Example: `["make (test|e2e)(\\s|$)"]`
- **`ignore`** (list of patterns): commands that the hook lets through, although they fit `match`. A pattern may fit anywhere. Built in: `--watch`, `watch` and `--ui`. Example: `["--dry-run"]`
- **`disabled`** (true or false, default `false`): `true` makes the hook let every command through. `rlock run` keeps working. Example: `true`
- **`resource`** (name, default `"heavy"`): the name of the lock that commands take. On this machine all commands take turns, whatever the name. On a second computer each name has a lock of its own. On an EC2 worker, jobs with the same name never run at the same time. A command with another name than `heavy` does not move to an EC2 worker by itself. Most setups never need it. Example: `"host-ports"`
- **`project`** (name, default the name of the Git repository): the name in the queue and the history. Example: `"my-app"`

### Commands that skip the queue

Small commands skip it by themselves. See [fast lane](fast-lane.md).

- **`fast_lane`** (true or false, default `true`): `false` makes every command wait. Example: `false`
- **`fast_lane_limits`** (names with numbers): what still counts as a small command. Raise them on a large machine. A name that you leave out keeps its default. Example: `{"seconds": 60, "cores": 8}`
  - **`fast_lane_limits.seconds`** (number, default `30`): how long it takes. A single run may take four times as long.
  - **`fast_lane_limits.cores`** (number, default `4`): how many processor threads it uses on average.
  - **`fast_lane_limits.memory_gb`** (number, default `3`): how much memory it uses at most.
- **`exclusive`** (list of patterns): commands that always wait, because they need a port, a database or something else that measurements do not show. A pattern may fit anywhere. Built in: `e2e`, `playwright`, `cypress`, `docker`, `compose`, `integration`, `up`, `dev` and `serve`. Example: `["smoke", "--port"]`
- **`isolated`** (list of patterns): scripts that give the command behind them a database and ports of its own. A test of named files behind one may skip the queue, although it fits `exclusive`. A pattern has to fit at the start of a command. Example: `["(\\S*/)?scripts/with-db\\.sh"]`
- **`quick`** (list of patterns): commands that skip the queue from the first run. A pattern has to fit the whole command. Example: `["pnpm run check"]`
- **`quick_runs`** (number, default off): any command skips the queue after this many successful runs, if each took at most 10 seconds and 1 GB. Example: `2`

### Several commands at once

See [several runs at once](parallel.md). `share_worktrees`, `fair` and `hold_memory` only count when `jobs` is above 1.

- **`jobs`** (number, default `1`): how many heavy commands may run at the same time on this machine. The next one starts only when it fits in the free memory and processor time. Example: `2`
- **`share_worktrees`** (list of project names): projects whose worktrees may run at the same time. Without it, commands of one project take turns. Example: `["my-app"]`
- **`ports`** (list of patterns): commands that use a fixed port. They never skip the queue. Projects in `share_worktrees` run them one after the other, and not next to browser tests. A pattern may fit anywhere. Example: `["with-server\\.sh"]`
- **`fair`** (true or false, default `false`): `true` makes agents take turns, so that one with ten commands does not hold up one with a single command. Example: `true`
- **`hold_memory`** (number from just above 0 to 1, default `1`): how much of the memory that running commands were expected to need, and do not use, stays free for them. Less lets more commands run at once, and more of them are stopped when memory runs out. Example: `0.5`
- **`must_finish_extra`** (amount, default `"2g"`): memory that stays free on top of what a command with `-must-finish` needs. Example: `"3g"`
- **`fill_gaps`** (true or false, default `true`): whether short commands may still start in front of one with `-alone` or `-must-finish` that has waited for 30 minutes, when they end in time. Example: `false`

### Downloads

- **`download_rate`** (speed, default no limit): the most that all downloads of `rlock download` and the [catalog](catalog.md) use together, in bytes per second. `k` is a thousand and `m` a million. See [downloads](downloads.md). Example: `"700k"`

### Only in config.json

- **`extensions`** (names with true, false or settings): switches [extensions](extensions.md) on. All are off by default, and a project's `.rlock.json` cannot name one. An extension with settings of its own takes them here, beside `"on"`. `rlock extensions` lists what there is. Example: `{"catalog": true, "hello": {"on": true, "greeting": "Good morning"}}`
- **`features`** (names with true or false): switches [optional parts](optional-parts.md) on. All are off by default. On a machine with a `worker.json`, all but `downloads` and `catalog` are on by default (`datasets` once it has a folder). Example: `{"detach": true}`
  - **`features.detach`**: `rlock run -detach`, which sends a job and returns at once.
  - **`features.containers`**: `rlock run -image`, which runs a command in a Podman or Docker container.
  - **`features.gpu`**: `rlock run -gpu`, with a queue of its own for NVIDIA cards.
  - **`features.downloads`**: `rlock download`, which lets downloads take turns.
  - **`features.datasets`**: `rlock datasets`, one library of public data for all projects.
  - **`features.catalog`**: the older way to write `"extensions": {"catalog": true}`, which still works. `extensions` wins when both are there.
- **`downloads_dir`** (folder, default none): where downloads without `-to` go, in a folder named after the project. The folder has to exist. The same as `paths.data.downloads.dir`. Example: `"~/Downloads/rlock"`
- **`datasets_dir`** (folder, default none): the dataset library of this machine. The folder has to exist. The same as `paths.data.datasets.dir`. Example: `"/mnt/data/datasets"`
- **`paths`** (names of folders): the folders of this machine that have a name, so that all settings of a folder are in one place. A project's `.rlock.json` cannot set it. `rlock paths` lists the names, and [named folders](paths.md) explains them. Jobs do not get the names yet. Example: `{"data": {"weights": {"dir": "/mnt/data/weights"}}}`
  - **`paths.data`** (names with settings): one entry for each folder with data. A name is small letters, digits, `_` and `-`, at most 32, and starts with a letter or digit. `datasets` is the dataset library and `downloads` is where downloads without `-to` go.
  - **`paths.data.<name>.dir`** (folder, needed): a full path, or one that starts with `~/`. The folder has to exist, and rlock never makes it. Example: `"/mnt/data/weights"`
  - **`paths.data.<name>.write`** (`none`, `shared`, `project` or `job`, default `none`): who of the jobs may write the folder. `none` is nobody. `shared` is every job. `project` gives each project a folder of its own in it. `job` gives each job one. `datasets` has to be `none`. `downloads` has to be `project`, which is also its default.
  - **`paths.data.<name>.projects`** (list of project names, default all): the projects that may use the folder. Example: `["app"]`
  - **`paths.data.<name>.extensions`** (list of names of extensions, default none): the extensions that get the folder. It is read and checked, but not used yet. Example: `["example"]`
  - **`paths.data.<name>.env`** (name of a variable, default none): a variable that jobs will get with the path. It cannot start with `RLOCK_`. Example: `"HF_HOME"`
  - **`paths.data.<name>.mount`** (folder, default none): a folder that has to be a mount point, with `dir` in it or the same. While nothing is mounted there, the name counts as not mounted. Example: `"/mnt/data"`
  - **`paths.projects`** (names with folders): gives the checkout in a folder a project name of your choice. rlock reads and checks it. Nothing uses it yet. Example: `{"shop": "~/clients/acme/shop"}`
  - **`paths.project_roots`** (list of patterns): folders that hold checkouts. Each `*` stands for one folder level. rlock reads and checks it. Nothing uses it yet. Example: `["~/work/*"]`
- **`catalog_parallel`** (number, default `2`, at most 8): how many requests of the [catalog](catalog.md) download at once on this machine. Example: `1`
- **`catalog_budget`** (size, default no limit): the size that the dataset library may reach through requests. `k`, `m`, `g` and `t` are thousands, millions and so on. Example: `"100g"`
- **`catalog_approve_over`** (size, default off): larger requests, and those of an unknown size, wait until you approve them. Example: `"20g"`
- **`catalog_copy_from`** (list of SSH aliases, default none): machines to copy a dataset from before the internet is used, when they have it from the same source. Needs `rsync` and a login by key from this machine to them. Example: `["my-pc"]`
- **`dashboard_hosts`** (list of host names): more names under which the [dashboard](dashboard.md) answers, for a proxy of your own. The [login](dashboard.md#sign-in) stays, but the dashboard speaks plain HTTP, so let the proxy add TLS and never open it to a public network. Example: `["rlock.internal"]`
- **`dashboard_login`** (true or false, default true): `false` switches the [login of the dashboard](dashboard.md#sign-in) off. Everyone who reaches its port can then read it and change things. It is read when the dashboard starts. Example: `false`
- **`draw`** (names with lists of patterns): how [`rlock draw`](commands.md#plots) sorts commands that it does not know, such as your own scripts. The patterns come on top of the built-in ones and may fit anywhere. A command that fits several is a browser test first, then a test, then a check. Example: `{"browser": ["make preview"]}`
  - **`draw.browser`**, **`draw.tests`** and **`draw.checks`** (lists of patterns): what counts as a browser test, as another test, and as a check, such as a linter or a build.
- **`targets`** (names with rules): the places where commands may run: `local`, `pc`, `ec2` and `runpod`. See [where runs may go](optional-parts.md#where-runs-may-go). Example: `{"ec2": {"allow": false}}`
  - **`targets.<name>.allow`** (true or false, default `true`): `false` makes rlock refuse to send anything there. It has no effect on `local`, which is this machine.
  - **`targets.<name>.use_for`** (text): what the place is for. rlock shows it to agents and cannot check it.

## remote.json

On the computer where you type the commands. It names one other computer that rlock reaches over SSH. See [run jobs on a PC](pc.md). rlock refuses a file with a setting that it does not know.

```json
{
  "host": "my-pc",
  "projects": {
    "/home/me/code/example": {
      "auto": [],
      "worktrees": true,
      "exclude": ["private"],
      "artifacts": ["test-results"]
    }
  }
}
```

- **`host`** (name, default none): the other computer, as in your `~/.ssh/config`. Leave it out if you have no PC and only use `projects` for EC2 or RunPod. Example: `"my-pc"`
- **`hosts`** (list of names, default only `host`): every other computer that may keep datasets, for the [catalog](catalog.md) and the dashboard. Jobs only go to `host`, which is the first of the list when you leave it out. Example: `["my-pc", "gpu-box"]`
- **`user_binary`** (true or false, default `false`): `true` uses `~/.local/bin/rlock` on the other computer instead of the `rlock` on its path. Example: `true`
- **`local`** (list of patterns): commands that never leave this machine. A pattern may fit anywhere in the command or in a script that it names. Example: `["localhost:5432"]`
- **`ml_sync`** (true or false, default `false`): `true` changes how Python projects are copied from a Linux machine: folders such as `.venv` stay behind, and each worktree has its own copy to compare with. Example: `true`
- **`projects`** (full paths with settings): the Git checkouts whose commands may go there. EC2 and RunPod use the same entries to decide which files are sent. Example: see above.
  - **`projects.<path>.auto`** (list of rules, default none): extra steps for single commands. Every other command of the project can go there too.
    - **`projects.<path>.auto.dir`** (folder): the folder in the project in which the rule applies. Example: `"api"`
    - **`projects.<path>.auto.args`** (list of words): the command that the rule is for. Example: `["go", "test", "./..."]`
    - **`projects.<path>.auto.extra_arg`** (pattern): what each further word of the command has to fit as a whole. Without it, the rule is only for exactly those words. Example: `"-run=\\w+"`
    - **`projects.<path>.auto.npm_ci`** (true or false, default `false`): `true` runs `npm ci` first. Example: `true`
    - **`projects.<path>.auto.reports`** (list of folders in the project): more `artifacts`, for this command. Example: `["web/test-results"]`
  - **`projects.<path>.worktrees`** (true or false, default `false`): `true` includes the linked worktrees of the checkout. Example: `true`
  - **`projects.<path>.local_env`** (list of variable names): a command stays here while one of them is set. Example: `["DATABASE_URL"]`
  - **`projects.<path>.forward_env`** (list of variable names, `*` for any ending): variables that are sent along. Nothing else of your environment is. Example: `["GOFLAGS", "PUBLIC_*"]`
  - **`projects.<path>.npm_setup`** (shell command): what to run after `npm ci`. Example: `"npx svelte-kit sync"`
  - **`projects.<path>.exclude`** (list of paths in the project, default none): files and folders that are never sent, on top of the built-in list of secret files. Example: `["private"]`
  - **`projects.<path>.include`** (list of paths in the project): single files to send, although they are in an excluded folder. Example: `["private/example.json"]`
  - **`projects.<path>.send_go_modules`** (list of patterns, as in `GOPRIVATE`; default none): private Go modules that go to an EC2 worker with the jobs that need them. See [Private packages](../provisioning/ec2/adhoc.md#private-packages). Example: `["github.com/acme/*"]`
  - **`projects.<path>.send_folders`** (variables with the full path of a folder, default none): folders that go to an EC2 worker with every job. There, the variable names the copy. Example: `{"PIP_FIND_LINKS": "/home/me/wheels"}`
  - **`projects.<path>.artifacts`** (list of folders in the project, default none): folders that are copied to `.rlock-artifacts` in the project after every command. Example: `["test-results"]`

## worker.json

On the computer that runs jobs for another one. Its presence makes the machine such a worker. It has groups of settings, which jobs get as environment variables. A name without `RLOCK_` in front is passed on as it is. Never put a password or key here: every job can read it.

- The group `"*"` is for all jobs, and `"my-app"` for those of one project. The project wins.
- A group `"my-app:second"` allows a second job of the same project next to the first, with these settings. Leave it empty when nothing is shared. See [resources](resources.md).
- All values are text, so write numbers in quotes.

```json
{
  "*": {"RLOCK_JOBS": "2", "RLOCK_MEMORY_GB": "8", "RLOCK_CLEANUP": "daily"},
  "my-app": {"DB_PORT": "5432"},
  "my-app:second": {"DB_PORT": "5433"}
}
```

### Limits

- **`RLOCK_JOBS`** (number, default `1`): how many jobs may run at once. For GPU jobs the default is the number of cards. Example: `"2"`
- **`RLOCK_CPUS`** (list of processor threads, default all): the threads that jobs may use. Example: `"0-7"`
- **`RLOCK_HOT_CPUS`** (list of processor threads, default off): the threads that a job keeps from 90 °C until the processor is below 80 °C. Example: `"0-5"`
- **`RLOCK_MEMORY_GB`** (number, default no limit): a job that uses more is stopped with exit code 137. It is also the memory limit of a container. Example: `"8"`
- **`RLOCK_MIN_FREE_GB`** (number or `auto`, which is 30; default off; only under `*`): no new job starts with less free disk space than this. Example: `"auto"`

### Containers and data

See [jobs](jobs.md).

- **`RLOCK_CONTAINER_ENGINE`** (`podman` or `docker`, default Podman if it is there): what runs containers. Under `*` it is also what `rlock cleanup` cleans, which is Docker by default. Example: `"podman"`
- **`RLOCK_IMAGE_<name>`** (image): what `-image <name>` stands for. Example: `"RLOCK_IMAGE_ml": "docker.io/pytorch/pytorch:latest"`
- **`RLOCK_CACHE_<name>`** (full path): the folder that `-cache-mounts <name>` shows to a container as `/cache/<name>`. The names `uv`, `huggingface`, `torch` and `triton` also set the variable of that tool. Example: `"RLOCK_CACHE_uv": "/srv/cache/uv"`
- **`RLOCK_DATASETS`** (folder, only under `*`): the dataset library. It wins over `datasets_dir`. Containers see it read-only as `/datasets`. Example: `"/mnt/data/datasets"`
- **`RLOCK_SHM_SIZE`** (amount, default that of the engine, `8g` with a GPU): shared memory of a container. Example: `"8g"`
- **`RLOCK_CONTAINER_PIDS`** (number, default `4096`, `-1` for no limit): how many processes and threads a container may have. Example: `"8192"`
- **`RLOCK_CONTAINER_CAPS`** (list with commas, default none): Linux capabilities that a container keeps. Example: `"SYS_PTRACE"`
- **`RLOCK_CONTAINER_USER`** (`uid`, `uid:gid` or `image`): the user in the container. The default is root for Podman without root rights, which is the user of the worker outside, and the user of the worker for Docker. `image` leaves it to the image. Example: `"1000:1000"`
- **`RLOCK_CONTAINER_SELINUX`** (`enable` or `disable`, default `enable`): `disable` is for machines where SELinux keeps containers from the project files. Example: `"disable"`
- **`RLOCK_CONTAINER_INIT`** (`on` or `off`, default `on`): `off` is for Podman without `catatonit`. Example: `"off"`

### Cleaning up

Only under `*`. See [cleaning up the PC](pc.md#cleaning-up-the-pc).

- **`RLOCK_CLEANUP`** (`daily`, default off): removes what old jobs left behind by itself. Without it, only `rlock cleanup -apply` does. Example: `"daily"`
- **`RLOCK_CLEANUP_KEEP`** (container names with commas): stopped containers that stay. Example: `"example-postgres-1"`
- **`RLOCK_CLEANUP_KEEP_LABELS`** (label names with commas): containers, images, networks and volumes with such a label stay, as do those with `rlock.keep=true`. Needs `RLOCK_CONTAINER_ENGINE`. Example: `"keep"`
- **`RLOCK_CLEANUP_DISK_GB`** (number, default `60`): Go modules and npm downloads go only when the disk holds more than this. Example: `"200"`
- **`RLOCK_CLEANUP_GO_BUILD_GB`** (number, default `20`): Go build results over this size go, oldest first. Example: `"40"`
- **`RLOCK_CLEANUP_UV_GB`** (number, default off): empties the uv cache when it is larger than this. Example: `"30"`
- **`RLOCK_CLEANUP_UV_DIR`** (full path, default `~/.cache/uv`): the uv cache. Example: `"/srv/cache/uv"`

### Wrappers for npm and Playwright

The scripts `npm` and `npx` in `provisioning/` read these on a worker where they are installed, see [Windows worker](../provisioning/README.md). Set them for a project, not under `*`.

- **`RLOCK_NPM_PROJECT`** (name): keeps the result of `npm ci` for the next job with the same lock file. Example: `"my-app"`
- **`RLOCK_MONOCART_PROJECT`** (name): keeps the history of Monocart test reports, for a project with its tests in `web`. Example: `"my-app"`

## ec2-adhoc.json

For [an EC2 worker for a few hours](../provisioning/ec2/adhoc.md), which you start with `rlock ec2 up`. It costs money while it is up. All settings are needed. rlock refuses a file with a setting that it does not know.

- **`profile`** (name): the profile of the AWS command line tool. Example: `"my-profile"`
- **`account`** (12 digits): the AWS account. rlock stops when the profile belongs to another one. Example: `"123456789012"`
- **`region`** (name): where the worker runs. Example: `"us-east-1"`
- **`ami`** (ID, or one for each processor): the image, an Ubuntu 24.04. A single ID is for amd64. For [arm64 types](../provisioning/ec2/adhoc.md#arm64-workers) too: `{"x86_64": "ami-REPLACE", "arm64": "ami-REPLACE"}`
- **`vpc`** (ID): the network. It needs default public subnets. Example: `"vpc-REPLACE"`
- **`types`** (list of instance types): what may be rented. rlock takes the cheapest of those that AWS has most room for. Example: `["c7i.8xlarge", "c7a.8xlarge"]`
- **`slots`** (number from 1 to 32): how many jobs may run at once for each 32 processor threads. Example: `24`
- **`projects`** (list of full paths): the Git checkouts that may be sent. Each also needs an entry in `remote.json`. Example: `["/home/me/code/example"]`

## ec2.json

The EC2 worker that is up. `rlock ec2 up` writes this file and `rlock ec2 down` removes it. For [a worker that you keep](../provisioning/ec2/setup.md), `launch.py` writes it. Change only `projects` and `hourly_usd` yourself.

- **`profile`**, **`region`**, **`account`**: as in `ec2-adhoc.json`.
- **`instance`** (ID): the instance. Example: `"i-0123456789abcdef0"`
- **`hourly_usd`** (number): the price for one hour, for the cost in the dashboard. Example: `0.62`
- **`projects`** (list of full paths): as in `ec2-adhoc.json`.
- **`adhoc`**: only for a worker of `rlock ec2 up`. **`launched`** is when it started, and **`until`** when it is removed at the latest.

### Files for a worker that you keep

They are in `~/.config/rlock/ec2`. The guides show how to make them: [setup](../provisioning/ec2/setup.md), [several workers](../provisioning/ec2/pool.md) and [recovery](../provisioning/ec2/recovery.md).

- **`spot.json`**: what is needed to start a replacement: `profile`, `account`, `region`, `ami`, `types`, `slots`, `hourly_usd` and `projects` as above, and these:
  - **`type`** (instance type): the first choice when the worker is made. Example: `"c7i.8xlarge"`
  - **`subnet`** and **`group`** (IDs): the subnet and the security group. Example: `"subnet-REPLACE"`, `"sg-REPLACE"`
  - **`data_volume`** (ID): the disk that is kept. Example: `"vol-REPLACE"`
  - **`worker`** (name, default `a`): the name of the worker. Example: `"b"`
  - **`idle_seconds`** (number from 60 to 3600): the worker stops after this long without a job. Example: `600`
- **`pool.json`**: **`workers`** (list of names) names the workers besides `a`. Example: `{"workers": ["b"]}`
- **`steal.json`**: **`enabled`** (true or false) lets a free worker take jobs that wait on another one. **`legacy`** (list of batch IDs) names batches of an older rlock that may move too. Example: `{"enabled": true}`

## runpod.json

For [batches on a RunPod pod](runpod.md), which costs money while it runs, and for its disk also while it is stopped. rlock refuses a file with a setting that it does not know.

- **`image`** (image, needed): the container image. It has to start an SSH server that takes the key from `PUBLIC_KEY`, as the images of RunPod do. Example: `"runpod/pytorch:REPLACE-WITH-A-TAG"`
- **`projects`** (list of full paths, needed): the checkouts that may be sent. Example: `["/home/me/code/example"]`
- **`gpu`** (name): the type of card. Either this or `cpu` is needed. Example: `"NVIDIA GeForce RTX 4090"`
- **`gpu_count`** (number, default `1`): how many cards. Example: `2`
- **`cpu`** (name): the type of processor, for a pod without a card. It needs `network_volume_id`. Example: `"cpu3c"`
- **`vcpus`** (number, default `4`, at least 2): how many processor threads, with `cpu`. Example: `8`
- **`api_key_file`** (path, default the variable `RUNPOD_API_KEY`): the file with your RunPod key. Only you may be able to read it. Example: `"~/.config/rlock/runpod-key"`
- **`disk_gb`** (number, default `40`): the disk of the container, which is emptied when the pod stops. Example: `80`
- **`volume_gb`** (number, default `50`): the disk that keeps the queue, results and downloads. Example: `100`
- **`network_volume_id`** (ID, default none): a RunPod network volume to use instead of that disk. Example: `"REPLACE"`
- **`cloud`** (`"SECURE"` or `"COMMUNITY"`, default `"SECURE"`): the kind of data centre. Example: `"COMMUNITY"`
- **`data_centers`** (list of names, default any): where the pod may run. Example: `["EU-RO-1"]`
- **`jobs`** (number, default `1`): how many jobs may run at once. They share the cards. Example: `2`
- **`idle_minutes`** (number, default `10`): the pod stops after this long without a job. Example: `20`
- **`max_hours`** (number from 1 to 168, default `24`): the pod stops this long after the last job was sent, whatever happens. Example: `8`
- **`max_hourly_usd`** (number, default no limit): rlock sends nothing to a pod that costs more for one hour. Example: `1.0`

## Environment variables

### You can set these

- **`RLOCK_CONFIG`** (path, default `~/.config/rlock/config.json`): another place for `config.json`. rlock then looks for the other files beside it, except `worker.json`. Example: `/etc/rlock/config.json`
- **`RLOCK_DIR`** (folder, default `~/.local/state/rlock`): where the queue, the history and the logs are. Programs only take turns when they use the same folder. Example: `/tmp/rlock-test`
- **`RLOCK_OWNER`** (text): the name of an agent, for `fair`. Without it, rlock uses the session number that Claude Code, Codex or Paseo set: `CLAUDE_CODE_SESSION_ID`, `CODEX_THREAD_ID` or `PASEO_AGENT_ID`. Example: `agent-7`
- **`RLOCK_MIN_FREE_GB`** and **`RLOCK_CONTAINER_ENGINE`**: as in `worker.json`, which they win over. The first counts when a job arrives on a worker, the second for `rlock cleanup`.
- **`RLOCK_JOBS`** (number, default the number of cards): how many GPU jobs may run at once on this machine. For other commands use `jobs` in `config.json`. Example: `1`
- **`RUNPOD_API_KEY`** (key): your RunPod key, when `api_key_file` is not set.
- **`RLOCK_HF_TOKEN`** or **`HF_TOKEN`** (key): your HuggingFace token, for private and gated repos in the [catalog](catalog.md#private-and-gated-repos). The first wins over the second, and both over `tokens.json`. Set it on the machine that downloads.
- **`RLOCK_CONFIG_DIR`** (folder, default that of `config.json`): where `tokens.json` is. Example: `/etc/rlock`
- **`RLOCK_USE_CURL`** (any text): the catalog downloads with the `curl` program from the start, and not only after a network error. Example: `1`
- **`NO_COLOR`** (any text): no colours in `rlock logs`. `TERM=dumb` does the same. Example: `1`
- **`CODEX_HOME`** (folder, default `~/.codex`): where Codex keeps its sessions. rlock reads there, and from the process in `CLAUDE_PID`, in which folder a session started, to name the project of a temporary folder.
- **`RLOCK_GREMLINS_CHUNK`** (duration, default `7m`): set it inside a batch that uses the [patched Gremlins](../provisioning/ec2/gremlins/README.md). It is how long one step of a mutation run takes before the next one starts. Example: `5m`
- **`GIT_DIR`** (folder): a variable of Git. A command stays on this machine while it is set.
- **`AWS_CONFIG_FILE`** and **`AWS_SHARED_CREDENTIALS_FILE`** (paths): variables of the AWS command line tool. The job that removes an EC2 worker gets them too.

### rlock sets these for your commands

- **`RLOCK_HELD`** (names): the locks that this command holds. `rlock run` inside it then runs at once instead of waiting for itself.
- **`RLOCK_WORKER`**: set in jobs that another computer sent.
- **`TMPDIR`** (folder): a folder of its own for a second command that runs next to the first, and for `golangci-lint` outside the queue.
- **`RLOCK_ARTIFACTS`** (folder): in detached, container and GPU jobs. What a job writes there comes back with `rlock job collect`.
- **`RLOCK_SOURCE`** (folder), **`RLOCK_BRANCH`** and **`RLOCK_COMMIT`** (text): on a second computer: the copy of the project, and the branch and commit that it was made from.
- **`RLOCK_DATASETS`** (folder): in a container: the dataset library.
- **`CUDA_VISIBLE_DEVICES`** and **`CUDA_DEVICE_ORDER`**: the cards that a GPU job may use.
- **`RLOCK_PART`** (name), **`RLOCK_INPUT`** and **`RLOCK_OUTPUT`** (folders): in batches on EC2 and RunPod: the name of this part, the files of `-inputs`, and the folder for results.
- **`GOMAXPROCS`**, **`GOMEMLIMIT`** and **`PLAYWRIGHT_WORKERS`**: in batches: what the job asked for with `-cores` and `-memory-mb`.
- **`PLAYWRIGHT_HTML_OPEN`** and **`PLAYWRIGHT_HTML_OUTPUT_DIR`**: in batches: where the Playwright report goes, so that it is collected.
- **`COMPOSE_PROJECT_NAME`**: in batches: a name for Docker Compose that no other job uses.
- **`DATABASE_URL`**, **`DATABASE_MIGRATION_URL`** and **`DB_PORT`**: in batches on EC2: the PostgreSQL server that the worker starts for each part.
- **`LOCAL_SERVICES`** (path): in batches on EC2: a program that prints the address of that server when it is called with `postgres`.

### rlock sets these for the program of an extension

A third-party [extension](extensions.md) is a program that rlock starts for each call. It gets:

- **`RLOCK_EXT_API`**: the number of the contract that this rlock speaks. Example: `1`
- **`RLOCK_EXT_NAME`**: the name of the extension.
- **`RLOCK_EXT_DIR`**: its own folder, with `extension.json`.
- **`RLOCK_EXT_STATE`**: a folder for what it keeps, `extensions/<name>` in rlock's state folder. rlock makes it, for your user only.
- **`RLOCK_EXT_SETTINGS`**: its settings from `extensions` in `config.json`, as JSON. Example: `{"greeting":"Good morning"}`
- **`RLOCK_BIN`**: the rlock that started it, to ask rlock for something: `"$RLOCK_BIN" status -json`.

### Internal

rlock sets these for itself. Leave them alone.

- **`RLOCK_LOGGED`**: tells a nested `rlock run` that its output is already recorded.
- **`RLOCK_POD`**, **`RLOCK_CORES`**, **`RLOCK_MEMORY_MB`** and **`RLOCK_WORK`**: tell the scheduler on a pod its size and its folder.
- **`RLOCK_GREMLINS_JOURNAL`**: tells a [patched Gremlins](../provisioning/ec2/gremlins/README.md) where to save its progress.
- **`RLOCK_RUNPOD_API`**: another address for the RunPod API, only on `127.0.0.1`, for tests.

---

[🏠 rlock](../README.md) · [🧩 Optional parts](optional-parts.md) · [📁 Project settings](projects.md) · [⌨️ Commands](commands.md)
