# 📦 Detached, container and GPU jobs

These need their switch under [`features`](optional-parts.md), and a run without the flags below follows the usual [routing](pc.md). With a `remote.json`, any of these flags means `-target pc`, and such a job never falls back to this machine; add `-target local` to run it here. Without a `remote.json` they run here.

```
rlock run -detach -target local -- make check                        # detached local run, prints {"job_id": ...}
rlock run -detach -image ml -gpu 1 -timeout 6h -- python train.py     # prints {"job_id": ...}
rlock job status|logs|cancel|collect <job_id>
rlock job list [-local]
rlock gpu status -pc
rlock images -pc
```

- **`-detach`** returns once the job is queued (or sent). The job stops after `-timeout` (1 hour unless you say otherwise, at most 24) and gives up if its turn has not come after 24 hours, unless you give `-wait`, at most 72h. A run that reaches its `-timeout` exits with 124. With `-target local`, the worker runs in its own session (`setsid`) so it survives if the caller's shell command is killed; `rlock job status|logs|cancel` auto-detect local jobs and `rlock job list -local` lists them.
- **`-image`** runs the command in a Podman or Docker container with the project in `/workspace`. Whatever it writes to `/artifacts` (`$RLOCK_ARTIFACTS`) is kept apart from the project. No `npm ci` runs first, because the image should have the dependencies. The container is removed before the next job gets its turn.
- **Files that Git ignores are not sent.** With any of these flags, rlock names the largest ones that stay behind.
- **`-gpu`** takes a number or `all`. GPU jobs wait in a queue of their own, in order, and not for the lock. A card with more than 10% of its memory in use outside rlock keeps the job waiting, and `rlock job status` says so.
- **`-cache-mounts`**, **`-shm-size`**, **`-engine`**, **`-env NAME=value`** and **`-tag`** set the rest. Values given with `-env` show up in the process list of this machine, so do not pass secrets that way.
- **`rlock job collect`** copies the [changed files](pc.md#files-and-environment) and artifacts back, on the machine that sent the job. If a changed file cannot be copied back, the rest still comes, the command fails, and `-clean` leaves the job where it is. With `RLOCK_CLEANUP` set to `daily`, finished jobs are removed after 3 days, also when nobody collected them.
- **`rlock mcp`** offers the same to agents, as an MCP server on stdin and stdout.

## Waiting, changing and cancelling

When the queue looks longer than a job may wait, rlock says so at once: a line on stderr, and `warning`, `expected_wait_sec` and `wait_limit_sec` in what `-detach` prints. The estimate comes from how long the runs ahead took before, so treat it as rough. It is left out when nothing is known about them, and for GPU jobs.

```
rlock job edit <job_id> -wait 48h        # counted from when it was queued
rlock job edit <job_id> -timeout 6h
rlock job cancel <job_id>
```

Only a job that still waits can be changed, and not one that an older rlock queued. To change its command, cancel it and send it again. `rlock job status` shows when it gives up.

## Batches

[EC2](../provisioning/ec2/jobs.md) and [RunPod](runpod.md) batches have a queue and flags of their own. With `-target ec2` or `runpod`, `-detach` prints the batch ID, and the other flags on this page are refused. `rlock job status|logs|cancel|collect|edit|list` take batch IDs too, with these differences:

- `logs` takes `-tail` lines per part, and no `-offset` or `-stream`.
- `edit` takes `-wait`, `-cores` and `-memory-mb`, and no `-timeout`, as batches have no time limit.
- `cancel` takes no `-grace` or `-force`. Commands get 15 seconds to stop by themselves. It starts a stopped worker, which would otherwise take up the batch again later.
- `collect` takes no `-clean`.
- `status`, `logs` and `list` never start a stopped worker. `list` asks about the 10 newest batches of the last week.

## Worker settings

Settings in `worker.json`, under `*` or a project:

| Setting | Meaning |
|---|---|
| `RLOCK_CONTAINER_ENGINE` | `podman` or `docker`. Under `*`, `rlock cleanup` uses it too |
| `RLOCK_IMAGE_<name>` | Image that `-image <name>` stands for. `rlock images` lists those under `*` |
| `RLOCK_CACHE_<name>` | Folder that `-cache-mounts <name>` mounts in `/cache/<name>`. `uv`, `huggingface`, `torch` and `triton` also set the variable of that tool |
| `RLOCK_MIN_FREE_GB` | Only under `*`: take no new jobs of any kind below this much free disk; `auto` is 30 |
| `RLOCK_DATASETS` | Only under `*`: folder that container jobs see read-only in `/datasets`, see [Dataset library](downloads.md#dataset-library) |
| `RLOCK_JOBS` | For GPU jobs, how many may run at once. Without it the number of cards decides |
| `RLOCK_MEMORY_GB` | Also the memory limit of a container |
| `RLOCK_SHM_SIZE`, `RLOCK_CONTAINER_PIDS`, `RLOCK_CONTAINER_CAPS`, `RLOCK_CONTAINER_USER` | Defaults for containers |
| `RLOCK_CONTAINER_SELINUX` | `disable` turns off SELinux separation, for hosts where it blocks the mounts |
| `RLOCK_CONTAINER_INIT` | `off` when Podman has no `catatonit` |

With rootless Podman, run `loginctl enable-linger` for the user on the worker, or its containers can end when the SSH session that started them does. Podman finds NVIDIA cards through CDI, so generate `/etc/cdi/nvidia.yaml` with `nvidia-ctk cdi generate`.

---

[🏠 rlock](../README.md) · [🧩 Optional parts](optional-parts.md) · [🖥️ PC](pc.md) · [📥 Datasets](downloads.md#dataset-library)
