# 🖥️ Run jobs on a PC

The PC is a second computer that rlock reaches over SSH: Linux, or Windows with WSL2. rlock calls it "PC" everywhere, also when it is a server. Prepare it first, with [a Linux PC](#prepare-a-linux-pc) below or [Windows and WSL2 provisioning](../provisioning/README.md). Then configure the machine that sends the jobs.

```mermaid
sequenceDiagram
    participant M as This machine
    participant P as PC over SSH
    M->>P: Check capacity and locks
    alt PC accepts work
        M->>P: Sync changed files and submit
        P-->>M: Stream logs and return results
    else Local run eligible
        M->>M: Use local queue
    end
```

## Prepare a Linux PC

1. On the PC, install `rsync`, `git` and `flock` (part of util-linux), and the tools of your projects, such as compilers, Node and Docker.
2. Make an account there for the jobs. All jobs share it, and an account that may use Docker has the rights of root, so only send code that you trust.
3. On the machine that sends the jobs, add the PC to `~/.ssh/config`, here as `my-pc`, with a key that works without a question. Connect once by hand, compare the fingerprint and accept it: rlock refuses a host that SSH does not know.
4. Put rlock on the PC. Both machines need the same version.

   ```sh
   env -u GOBIN GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go install github.com/pubhond/rlock@latest
   ssh my-pc 'mkdir -p .local/bin'
   scp "$(go env GOPATH)/bin/linux_amd64/rlock" my-pc:.local/bin/rlock
   ssh my-pc .local/bin/rlock status
   ```

   For a PC with an ARM processor (`uname -m` prints `aarch64`), use `GOARCH=arm64` and the folder `linux_arm64`. On a Linux machine of the same type as the PC, Go writes to `$(go env GOPATH)/bin/rlock` instead. Set `"user_binary": true` in `remote.json`, so that rlock uses the program in `~/.local/bin`. Leave that out if you install it in `/usr/local/bin` on the PC.
5. Optionally write `~/.config/rlock/worker.json` on the PC, for limits, containers and cleaning up. See [settings](configuration.md#workerjson) and [resource limits](resources.md).

## Enable a checkout

Without a config everything runs locally. To use a PC, on the submitting machine, put `remote.json` next to the global rlock config. Use absolute Git worktree roots and a trusted SSH alias.

```json
{
  "host": "my-pc",
  "projects": {
    "/Users/me/code/example": {
      "auto": [{"dir": "api", "args": ["go", "test", "./..."]}],
      "worktrees": true,
      "local_env": ["DATABASE_URL"],
      "exclude": ["private"],
      "artifacts": ["api/test-results"]
    }
  }
}
```

Then try it in that checkout:

```sh
rlock status -pc
rlock run -target pc -- hostname
```

The first prints `my-pc / heavy: free` or what runs there, and the second prints the name of the PC. If something is missing, both say what: an unknown host key, a key that is refused, or a program that the PC lacks.

## Routing and overflow

- **The PC comes first.** Every command from an enabled project goes to the PC unless something ties it to this machine. rlock then prints the reason. `-target local` keeps a run off the PC, though it can still [move to an EC2 worker](../provisioning/ec2/adhoc.md) that is up. `-target here` keeps it here, and `-target pc` fails instead of falling back.
- **This machine helps when the PC is busy.** If the PC's lock is taken, a run stays here as long as at most one other run is going or waiting here and it fits in free memory. So this machine never has more than one run going and one waiting because of a busy PC. All other runs wait on the PC. rlock decides when the command starts, so a run that already waits on the PC stays there. Use `-target pc` for commands that only work on Linux.
- A run stays here when `local` in `remote.json` matches it (a list of regular expressions beside `host`), when a variable listed under `local_env` is set, when it uses a project that is not enabled, when it changes the repository (`git commit`, `git push`), when it calls `gh`, or when it needs something that is not copied: an excluded folder, a program built for this machine, or more than 100 MB of files outside the project. So does a run that uses a path such as `/tmp/out` inside a container, in the command or in a script that it gives to the container, because rlock changes such paths for the other machine.

## Files and environment

- **Wrapper scripts work.** rlock reads the scripts a command names and copies every enabled worktree and outside file they mention, such as `/tmp/run.sh` and its log folder. Paths in those scripts are rewritten to the copies on the PC, and paths in the output are rewritten back.
- **Git history** goes along when a command reads it (`git diff`, `git log`). rlock pushes the commits it needs, pushed to GitHub or not, over SSH to the PC, into one store per repository, or per set of repositories that a job needs, in `~/.cache/rlock/git/objects/repos`. A store stays there so later runs only send new commits. It holds every file those commits contain, including files under `exclude`. A known credential file that is staged and not committed stays here. A job with `-image` sees the store of its own project only, once rlock is updated on both machines. Update the PC first or at the same time: an older rlock on your own machine sends a history that a newer one on the PC does not show to such a job. To clean up, remove `~/.cache/rlock/git` on the PC while no job runs: the next runs send what they need again.
- **Changed files come back** when the job ends: logs outside the project, and files in the worktree that Git does not ignore. That includes `.gitignore` files the job creates, such as those in generated folders. If a file changed here while the job ran, rlock leaves it alone and saves the PC's version under `.rlock-artifacts/<job-id>/returned/`. Deletions are reported, not applied. rlock prints the name of every file that it writes.
- **Some files are held back.** They go to the same `returned` folder, and rlock prints where:
  - Files that tell an agent or an editor what to do, or that a tool runs by itself, in any folder: `.claude`, `.codex`, `.agents`, `.gemini`, `.cursor`, `.windsurf`, `.zed`, `.vscode`, `.idea`, `.husky`, `.githooks`, `.devcontainer`, `CLAUDE.md`, `CLAUDE.local.md`, `AGENTS.md`, `AGENTS.override.md`, `GEMINI.md`, `copilot-instructions.md`, `opencode.json`, `.mcp.json`, `.cursorrules`, `.windsurfrules`, `.envrc`, `.mise.toml`, `mise.toml`, `.pre-commit-config.yaml`, `lefthook.yml`, `.lefthook.yml`, `.pnpmfile.cjs`, `.yarnrc.yml` and `.rlock.json`. The copy gets `.held` behind that name, so that no tool picks it up there.
  - Files whose folder here is a link, or is reached through one.
  - New files with letters such as `é` in a name that was not sent, because a Mac can read such a name in more than one way. A new file in a folder that was sent comes back.
  - Outside the project: scripts, programs, build files such as `package.json`, and hidden files in your home folder.
- **Outside the project, name the folder for the output**, such as `/tmp/my-run`. Nothing is copied back into a folder that everything shares, such as `/tmp` or your home folder, except a file that the command names. rlock prints what it left out.
- **Artifacts and reports** come back whole, scripts included. Only the files and folders that are listed above, and `.git`, get `.held` behind their name.
- Links never come back, and neither do names with characters that nobody sees. If Git cannot tell which files it ignores, no file of that worktree comes back, and rlock says so.
- `forward_env` lists variables to send along (`GOFLAGS`, `PUBLIC_*`). When a command uses Node tools, rlock runs `npm ci` first for each lockfile whose `node_modules` exists here, then `npm_setup` if set. It finds those tools in the command itself, and in the project scripts and Makefile targets the command runs.
- Rules under `auto` add to this: `reports` collects that suite's output folders, `npm_ci` forces an install, and `extra_arg` is a regular expression each additional argument must match in full for the rule to apply. With `worktrees` enabled, linked worktrees of the repository are included.
- `"ml_sync": true` in `remote.json` is for Linux submitters and Python projects. Each worktree gets a copy of its own on the PC to compare with, so worktrees do not undo each other's. A copy that was not used for 30 days is removed. It recognises paths such as `/home` and `/workspace`, leaves `.venv`, `__pycache__` and similar folders behind, and copies large files back without loading them into memory. Older versions of rlock refuse a `remote.json` with this key.
- Both machines need rsync. The machine that sends the jobs needs rsync 3.5.0 or later, 3.2.8 or later on Ubuntu, or the openrsync that comes with macOS. rlock sends and collects nothing with an older one, because a job could use its flaws to reach files on that machine. Set `user_binary` to true beside `host` to run the worker, and read its status, from `.local/bin/rlock` in the SSH account’s home instead of the system installation. The Unix worker needs the same version of rlock on its noninteractive SSH path, a verified SSH host key and a dedicated account with the project's test tools. Jobs share the account and its caches. Only run trusted code.
- Only changed files are uploaded. The PC keeps the last copy of each repository in `~/.cache/rlock/base` and rlock compares by content. The PC needs `flock`.
- Each run gets a fresh copy of tracked and nonignored untracked files, including local edits and respecting deletions. node_modules, credential files and dotenv files except `.env.example` are excluded. Credential files are `.ssh`, `.aws`, `.kube`, `.gnupg`, `.huggingface`, `.docker/config.json`, `.dockercfg`, `.dockerconfigjson`, `.git-credentials`, `.netrc`, `.npmrc`, `.pypirc`, `.vault-token`, `.credentials.json`, `credentials.json`, `credentials.yaml`, `application_default_credentials.json`, `id_rsa`, `id_ed25519`, `id_ecdsa`, `id_dsa` and files that end in `.pem`, `.key` or `.p12`. This holds with and without `ml_sync`, also for files outside the project that a command names, and such a file does not come back either. Review project-specific secrets and add them to `exclude`. Exact file names in `include` can restore required files under excluded directories. Built-in credential exclusions still apply. Uploads to [EC2](../provisioning/ec2/jobs.md) and [RunPod](runpod.md) follow the same two lists. Submodules and symlinks outside the worktree are unsupported.
- The command runs with the worker environment, without interactive input. The worker streams stdout and stderr separately. Failed or uncertain runs also save combined output in `run.log` and metadata in `result.json` under `.rlock-artifacts/<job-id>/`. If the project is read-only, rlock prints the path to a private temporary directory instead. Declared reports go under `.rlock-artifacts/<job-id>/` in the local worktree. Paths are relative to the worktree root. Leave `artifacts` empty when no reports are expected.
- Jobs run at a lower priority on the PC (`nice` 10). When the processor is full, the databases in Docker go first, so a job's tests wait less for their queries.
- The worker takes its own lock. The submitting machine stores the returned result and host in history. The dashboard shows which machine each job ran on. Run `rlock status -pc` for the worker queue. The dashboard refreshes it separately from local locks.

## Cancellation and connection loss

- Cancelling a run cancels it on the PC. The job gets 5 seconds to end by itself, then rlock stops every process it started and removes the job folder.
- **A job stops when its caller is gone.** If the `rlock run` that sent a job is killed, the PC stops the job after about 30 seconds, waiting or running, in the same way as a cancelled one. If the submitting machine goes silent (asleep or offline), this takes about 2 minutes. The PC keeps the run in its own history as interrupted.
- **A dropped connection does not end the job.** The run tries to reconnect for 5 minutes. The PC keeps the job for about 2 minutes, not counting time in which the PC itself stood still. The run then carries on in the same place in the queue and prints the output it missed. If the PC does not answer in that time, the run ends with exit code 125. When the connection was gone for longer than the PC waits, the message says that the job was stopped. A job sent with [`-detach`](jobs.md) does not depend on the connection.
- If the PC cannot be reached, the run waits for a turn on this machine and moves to the PC if it comes back first. A failure after dispatch never triggers a second execution. On an infrastructure error (exit 125) the PC stops the job within 2 minutes, unless it finishes first. `ssh my-pc rlock worker result JOB_ID` shows the result of a job that did finish. Use `ssh my-pc rlock worker clean JOB_ID` after collecting any remaining files. Successful retrieval removes the workspace automatically.

## Cleaning up the PC

`rlock cleanup` on the PC lists what old jobs left behind, and `rlock cleanup -apply` removes it. With `RLOCK_CLEANUP` set to `daily` under `*` in the PC's `worker.json`, rlock does this by itself after a job ends: once a day when no other job is running or waiting, and at least every 2 days on a PC that is always busy. Downloads and images can be in use by a running job, so those always wait for a quiet moment. The Docker part runs more often: at most once an hour, after a job ends. Results go to `~/.local/state/rlock/cleanup.log`.

- **Job folders** untouched for 3 days, unless a process or container still uses them.
- **Containers** stopped for a day, and networks without containers. Containers that restart by themselves stay, and so do the names in `RLOCK_CLEANUP_KEEP` (separated by commas).
- **Images** without a name that no container uses. Containers, networks and images go in the first quiet moment of each hour.
- **Docker volumes** without a name that no container uses, a day after they were created. This also happens while jobs run, at most once an hour: a job cannot pick up such a volume again.
- **Go build results** (`~/.cache/go-build`) over 20 GB (`RLOCK_CLEANUP_GO_BUILD_GB`), oldest first. Results used in the last 6 hours stay. This also happens while jobs run, at most once an hour: a job that misses a result builds it again.
- **Go modules and npm downloads**, only when the disk holds more than 60 GB (`RLOCK_CLEANUP_DISK_GB`). Jobs download them again.

The container part uses Docker unless you choose otherwise. These settings under `*` in `worker.json` are off by default:

- **`RLOCK_CONTAINER_ENGINE`** set to `podman` or `docker` picks the engine to clean. Anything labelled `rlock.keep=true` then stays, as does anything with a label named in **`RLOCK_CLEANUP_KEEP_LABELS`** (separated by commas): images, containers, networks and volumes. A container also gets the labels of its image, so one started by hand from a kept image stays too. A container labelled `managed-by=rlock` does not. With Podman, images without a name stay for a day, because Podman builds reuse them. The same variable in the environment goes first for an `rlock cleanup` you run by hand. The cleanup after a job only reads `worker.json`.
- **`RLOCK_CLEANUP_UV_GB`** empties the uv cache when it holds more than this many GB and no job, uv or running container uses it. The cache is `~/.cache/uv`, or the absolute path in `RLOCK_CLEANUP_UV_DIR`.

It never removes Docker volumes with a name, or Playwright browsers, which are installed by hand. The command refuses to run on a machine without `worker.json`.

See [Windows provisioning](../provisioning/README.md) for a WSL2 runner. Run `bash remote/testdata/smoke.sh` to test dispatch, artifact return, exit codes and offline behaviour, and `smoke-git.sh`, `smoke-cancel.sh`, `smoke-standstill.sh`, `smoke-cleanup.sh`, `smoke-cleanup-engine.sh`, `smoke-overflow.sh`, `smoke-abandon.sh`, `smoke-reconnect.sh`, `smoke-memory.sh`, `smoke-heat.sh`, `smoke-lint.sh`, `smoke-drive.sh`, `smoke-download.sh`, `smoke-together.sh` and `smoke-mixed.sh` beside it to test Git history, cancelling, the daily cleanup, cleaning up with Podman, sharing work with a busy PC, jobs whose caller is gone, a dropped connection, the memory limit, cooling down, checks that skip the lock, a full Windows drive, downloads, several local runs at once and an older rlock in the same queue, locally with a stand-in SSH transport. `smoke-beside.sh` tests two runs at once and needs Linux, so run it on the PC.

---

[🏠 rlock](../README.md) · [🛡️ Resource limits](resources.md) · [☁️ EC2](../provisioning/ec2/README.md)
