# 🧩 Optional parts

A new install is a local lock with its history and dashboard. Everything else stays off, and out of the hook's advice, the dashboard and `rlock help`, until you set it up. `rlock help all` shows the help of all parts.

Switch parts on under `features` in `~/.config/rlock/config.json`. Only the global config counts, a project's `.rlock.json` cannot do it.

```json
{
  "features": {"downloads": true, "datasets": true, "containers": true, "gpu": true, "detach": true}
}
```

| Part | Turned on by | Also needs |
|---|---|---|
| [Remote execution](pc.md) | `remote.json` | an SSH alias for the other machine |
| [EC2 batches](../provisioning/ec2/README.md) (`-target ec2`, `rlock ec2`) | `ec2-adhoc.json` for [a worker for a few hours](../provisioning/ec2/adhoc.md), `ec2.json` for one that you keep | an AWS account |
| [RunPod batches](runpod.md) (`-target runpod`, `rlock runpod`) | `runpod.json` | a RunPod account |
| [Several runs at once](parallel.md) | `jobs` above 1 | |
| Lets agents take turns | `fair` | `jobs` above 1 |
| [Fast lane](fast-lane.md) | on by default, `"fast_lane": false` turns it off | |
| [Download queue](downloads.md) (`rlock download`) | `features.downloads` | [`downloads_dir`](#folders) to leave out `-to`, `download_rate` for a speed limit |
| [Dataset library](downloads.md#dataset-library) (`rlock datasets`) | `features.datasets` | [`datasets_dir`](#folders) or `RLOCK_DATASETS` where the library is |
| [Catalog](catalog.md) of models and datasets (`rlock catalog`), an [extension](extensions.md) | `"extensions": {"catalog": true}`, or the older `features.catalog` | `features.datasets` and a dataset library where the files go |
| [Detached jobs](jobs.md) (`-detach`, `-tag`) | `features.detach` | |
| [Container jobs](jobs.md) (`-image`, `rlock images`) | `features.containers` | Podman or Docker where the job runs |
| [GPU jobs](jobs.md) (`-gpu`, `rlock gpu status`) | `features.gpu` | an NVIDIA card where the job runs |
| MCP server (`rlock mcp`) | `features.containers` and `features.detach` | `remote.json` |
| [PC cleanup](pc.md#cleaning-up-the-pc) after jobs | `RLOCK_CLEANUP=daily` in `worker.json` | |

A machine with a `worker.json` runs jobs for others, so there `detach`, `containers`, `gpu` and (with a library folder) `datasets` are on unless the config sets them to `false`. `rlock job status|logs|cancel|collect` always work, so that switching a part off does not strand a running job.

EC2 has no switch under `features`: its private file is the switch. `rlock ec2 up` writes `ec2.json` and `rlock ec2 down` removes it. `-detach` with `-target ec2` works without `features.detach`.

## Where runs may go

A target is set up by its file: `remote.json` with a `host` for the PC, `ec2.json`, `runpod.json`. Under `targets` in the global `config.json` you can turn one off without removing the file, and say what each is for:

```json
{
  "targets": {
    "pc": {"use_for": "GPU work, and tests while this machine is busy"},
    "ec2": {"use_for": "test suites that would hold the local queue for over 30 minutes"},
    "runpod": {"allow": false}
  }
}
```

`rlock targets` lists them. The Claude Code hook puts the rules in front of an agent when it stops a heavy command, and sending a run to a target repeats its rule. A billed target without a rule of its own reads "nothing unless the user asks for it".

`allow` is enforced: rlock refuses to send there. `use_for` is advice that rlock cannot check. Starting a worker by hand (`rlock ec2 up`, `rlock ec2 start`, `rlock runpod start`) is refused too. The Claude Code hook asks you before an agent runs one of these, or `rlock run -target runpod`. `rlock job` still works for what was already sent, on a worker or pod that runs.

## Folders

Each machine names its own folders in its global `config.json`, under [`paths`](paths.md):

```json
{
  "paths": {
    "data": {
      "downloads": {"dir": "~/Downloads/rlock"},
      "datasets":  {"dir": "/mnt/data/datasets", "mount": "/mnt/data"}
    }
  }
}
```

| Name | What it is |
|---|---|
| `downloads` | Where a download without `-to` goes, in a folder named after the project |
| `datasets` | The [dataset library](downloads.md#dataset-library) of this machine |

A `dir` is a full path or starts with `~/`, and has to exist: rlock does not make it, so that a drive that is not mounted does not have its files written elsewhere. That only works for a folder inside the drive, not for the mount point itself, which stays behind as an empty folder. So name the mount point with `mount`, and rlock also checks that something is mounted there. With `-pc`, the settings of the PC count.

`rlock paths` lists every name of this machine with its folder, and says whether the folder is there. More names can be given, with who may write each. Jobs do not use them yet. See [named folders](paths.md).

The older settings still work, and mean the same:

```json
{"downloads_dir": "~/Downloads/rlock", "datasets_dir": "/mnt/data/datasets"}
```

| Setting | What it is |
|---|---|
| `downloads_dir` | The folder of the name `downloads` |
| `datasets_dir` | The folder of the name `datasets`. `RLOCK_DATASETS` under `*` in `worker.json` comes before it |

When an old setting and `paths` name two different folders for one name, rlock uses neither and says which two differ.

---

[🏠 rlock](../README.md) · [⚙️ Settings](configuration.md) · [🖥️ PC](pc.md) · [☁️ EC2](../provisioning/ec2/README.md)
