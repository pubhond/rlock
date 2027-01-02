# 📂 Named folders

Each machine gives its folders with data a name, under `paths` in its global `config.json`. The name is the same word on every machine. Only the folder differs.

This is the first stage. rlock reads the names, checks them and shows them. The dataset library and the downloads folder can be set this way. Jobs do not change yet: they get no new variables and no new mounts. [The design](design/paths.md) says what is planned.

## Give a name

```json
{
  "paths": {
    "data": {
      "datasets":  {"dir": "/mnt/data/datasets", "mount": "/mnt/data"},
      "downloads": {"dir": "~/Downloads/rlock"},
      "weights":   {"dir": "/mnt/data/weights"},
      "hf":        {"dir": "/mnt/data/cache/hf", "write": "shared", "env": "HF_HOME"},
      "runs":      {"dir": "/mnt/data/runs", "write": "job", "projects": ["app"]}
    }
  }
}
```

A name is small letters, digits, `_` and `-`, at most 32, and starts with a letter or digit. A project's `.rlock.json` cannot set `paths`.

| Key | Meaning | Default |
|---|---|---|
| `dir` | A full path, or one that starts with `~/`. It has to exist. rlock never makes it | needed |
| `write` | Who of the jobs may write: `none`, `shared`, `project` or `job` | `none` |
| `projects` | Names of the projects that may use it | all |
| `extensions` | Names of the extensions that get the folder. Read and checked, but not used yet | none |
| `env` | A variable that jobs will get with the path | none |
| `mount` | A folder that has to be a mount point. `dir` is in it, or the same | none |

| `write` | Who writes |
|---|---|
| `none` | No job. For datasets, weights and anything that is shared and finished |
| `shared` | Every job. For caches of tools that lock for themselves |
| `project` | Each project, in a folder of its own |
| `job` | Each job, in a folder of its own |

Two names have a fixed role:

- `datasets` is the [dataset library](downloads.md#dataset-library). Its `write` has to be `none`.
- `downloads` is where a download without `-to` goes. Its `write` has to be `project`, and that is its default.

`mount` is for a drive that is not always there. rlock compares the device of that folder with the one above it. When they are the same, nothing is mounted, and the name counts as not mounted. Without `mount`, rlock only sees that a folder inside the drive is missing. It cannot tell an empty mount point from an empty drive.

Read-only is enforced in a container. For a job that runs as a plain process it is a convention, as [`SECURITY.md`](../SECURITY.md) says.

## Look at the names

```
rlock paths
rlock paths -json
rlock paths -pc
```

```
NAME       FOLDER                    WHO WRITES                       PROJECTS  SET IN                             STATE
datasets   /mnt/data/datasets        no job                           all       paths.data.datasets, datasets_dir  ok
downloads  /home/me/Downloads/rlock  each project, in its own folder  all       paths.data.downloads               ok
hf         /mnt/data/cache/hf        every job                        all       paths.data.hf, RLOCK_CACHE_hf      ok
runs       /mnt/data/runs            each job, in its own folder      app       paths.data.runs                    missing
uv         /home/me/.cache/uv        every job                        all       RLOCK_CACHE_uv                     ok
weights    /mnt/data/weights         no job                           all       paths.data.weights                 ok
```

Here `datasets_dir` and two caches in `worker.json` are still set. `SET IN` names every setting that gives the folder.

| State | Meaning |
|---|---|
| `ok` | The folder is there |
| `missing` | The folder is not there. Make it yourself, or mount the drive |
| `not mounted` | Nothing is mounted at `mount` |
| `wrong, see below` | A setting has to change. A line below the table says which. With `-json` the state is that line |

`-pc` asks the second computer for its names. Both machines need this version of rlock.

## Old settings

They all keep working, and nothing has to change. `rlock paths` shows them beside the new names.

| Old setting | Is the name | `write` |
|---|---|---|
| `datasets_dir` in `config.json` | `datasets` | `none` |
| `RLOCK_DATASETS` under `*` in `worker.json` | `datasets`. It still comes before `datasets_dir` | `none` |
| `downloads_dir` in `config.json` | `downloads` | `project` |
| `RLOCK_CACHE_<name>` under `*` in `worker.json` | `<name>` | `shared` |
| `RLOCK_CACHE_<name>` under a project | `<name>`, for that project | `shared` |

One name is one folder. When an old setting and `paths.data` give the same name two folders, that name cannot be used, and rlock says which two settings differ. Remove one of them, or make them the same. A name that is also a cache in `worker.json` needs `"write": "shared"`.

## Projects

`paths.projects` and `paths.project_roots` will say which folder is which project. rlock reads and checks them now, and `rlock paths` says what is wrong in them. Nothing uses them yet.

```json
{"paths": {"project_roots": ["~/work/*"], "projects": {"shop": "~/clients/acme/shop"}}}
```

---

[🏠 rlock](../README.md) · [⚙️ Settings](configuration.md) · [🧩 Optional parts](optional-parts.md) · [📥 Downloads](downloads.md)
