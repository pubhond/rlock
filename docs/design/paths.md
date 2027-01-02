# Design: named paths, sharing and containment

Stage 1 is built: the names in `config.json`, the checks and `rlock paths`. [Named folders](../paths.md) describes it. The dashboard does not show the names yet. The rest is a plan. It says where projects, data and outputs are on each machine, so that jobs and agents share one copy and a job gets only what it should.

## What is there today

| Thing | Where it is set | What a job gets |
|---|---|---|
| Dataset library | `datasets_dir` in `config.json`, or `RLOCK_DATASETS` in `worker.json` | `/datasets`, read-only, in every container |
| Caches | `RLOCK_CACHE_<name>` in `worker.json` | `/cache/<name>`, writable, with `-cache-mounts <name>` |
| Downloads | `downloads_dir` in `config.json` | nothing, `rlock download` writes `<dir>/<project>` |
| Projects | full paths in `remote.json`, `ec2-adhoc.json`, `runpod.json` | a fresh copy in `/workspace` |
| Output | chosen by rlock | `/artifacts` (`$RLOCK_ARTIFACTS`) |

This works, and stays. What is missing:

- Two files and two spellings for the same idea. A machine that is not a worker cannot name a cache at all.
- A job without a container gets no names, so scripts hold full paths that differ per machine.
- A project is known by a name that its own folder chooses (`project` in `.rlock.json`, or the Git remote). That is fine for the history. It is not fine for deciding who may write where.
- No folder that one project writes and another cannot see.
- Extensions have no folder of their own.

## The shape

One new key, `paths`, in the global `config.json` of each machine. A project's `.rlock.json` cannot set it.

```json
{
  "paths": {
    "project_roots": ["~/work/*", "~/clients/*/*"],
    "projects": {"shop": "~/clients/acme/shop"},
    "data": {
      "datasets":  {"dir": "/mnt/data/datasets", "mount": "/mnt/data"},
      "downloads": {"dir": "~/Downloads/rlock", "write": "project"},
      "weights":   {"dir": "/mnt/data/weights"},
      "hf":        {"dir": "/mnt/data/cache/hf", "write": "shared", "env": "HF_HOME"},
      "runs":      {"dir": "/mnt/data/runs", "write": "job", "projects": ["app"]},
      "notes":     {"dir": "/mnt/data/notes", "extensions": ["example"]}
    }
  }
}
```

### `paths.data.<name>`

A name is small letters, digits, `_` and `-`, at most 32, and starts with a letter or digit. It is the same word on every machine. Only the folder differs.

| Key | Meaning | Default |
|---|---|---|
| `dir` | Full path, or one that starts with `~/`. It has to exist. rlock never makes it | needed |
| `write` | Who of the jobs may write: `none`, `shared`, `project` or `job` | `none` |
| `projects` | Names of projects that may use it | all for `none`, all registered ones otherwise |
| `extensions` | Names of extensions that get the folder, writable | none |
| `env` | A variable that jobs get with the path, besides `RLOCK_PATH_<NAME>` | none |
| `mount` | A folder that has to be a mount point, or the path counts as missing | none |

What `write` means:

| `write` | A job gets | For |
|---|---|---|
| `none` | the folder, read-only | datasets, weights, anything shared and finished |
| `shared` | the folder, writable | caches of tools that lock for themselves (uv, HuggingFace) |
| `project` | `<dir>/<project>/`, writable. It does not get the folders of other projects | checkpoints and results that the agents of one project share |
| `job` | a new `<dir>/<project>/<job-id>/`, writable | large output that should stay on that machine and never collide |

Two names have a fixed role. `datasets` is the dataset library: only `rlock download -dataset` and the catalog write it, and `write` must be `none`. `downloads` is where a download without `-to` goes, and `write` must be `project`.

### `paths.projects` and `paths.project_roots`

They bind a project name to the place of its checkout on this machine. Write access goes by this name, so two checkouts must never get the same one by accident.

```json
{
  "paths": {
    "project_roots": ["~/work/*", "~/clients/*/*", "/mnt/big/src/*/*"],
    "projects": {"shop": "~/clients/acme/shop"}
  }
}
```

- **`project_roots`** is a list of patterns. Each `*` stands for one folder level, and nothing else in a pattern is a wildcard. `~/work/*` is one root with the projects directly in it. `~/clients/*/*` is a root with a group level: `<root>/<group>/<project>`. There may be several roots.
- **The name** of a checkout that a pattern finds is every part that a `*` stood for, joined with a dot: `~/work/app` is `app`, and `~/clients/acme/shop` is `acme.shop`. The group is part of the name, so `acme/shop` and `globex/shop` are two projects.
- **`projects`** gives one checkout a name of your choice, here `shop`. It wins over the patterns, and that checkout then has only this name.

What keeps two checkouts apart:

- Before rlock grants a writable path, it works out which folders on this machine have the name, from `projects` and from every pattern. Links are resolved first, and names are compared without regard to capitals, because the name becomes a folder on disks that do not tell `App` from `app`.
- If more than one folder has the name, none of them gets a writable path. `rlock run` and `rlock paths` name the folders and say how to solve it: give one of them a name under `projects`. This catches `~/work/acme.shop` beside `~/clients/acme/shop`, a project under two roots, and a name in `projects` that a pattern also makes.
- One folder that two patterns find under two different names has the name of the pattern that is listed first.
- A folder whose parts do not make a valid name, such as one with a space or a leading dot, is not registered by a pattern. `rlock paths` says so, and `projects` can still name it.

The rest of the convention:

- A name is letters, digits, `.`, `_` and `-`. It is the folder in `downloads` and in every `project` and `job` path, and the group in `worker.json`.
- Linked Git worktrees may be anywhere. rlock counts one as the project only when the registered checkout itself lists it (`.git/worktrees/<id>/gitdir` points back at it). A `.git` file that merely points at the checkout is not enough.
- If `.rlock.json` says another `project` than the registration, the queue and history keep the name of the file, as today. Paths go by the registration, and `rlock run` says that the two differ.

Why a registration: the name a folder gives itself cannot be trusted. Without it, a folder could call itself `app` and get the writable folders of `app`.

`remote.json` keeps its full paths. Later a key there may be a registered name instead.

## How a job asks

```
rlock run -paths hf,runs -- python train.py
rlock run -image ml -paths weights -- python eval.py
rlock paths                      # name, folder, who writes, where it was set, there or missing
rlock paths -pc
```

In `.rlock.json`, and as a default for all projects in `config.json`:

```json
{"use_paths": ["datasets", "hf"]}
```

The job then gets `RLOCK_PATH_<NAME>` for each name (`RLOCK_PATH_HF`), plus `env` if set. Scripts read the variable and hold no path.

For a path in the command itself, write `{path:datasets}/wikitext-103`. rlock replaces it on the machine that runs the command. A shell leaves it alone, while `$RLOCK_PATH_DATASETS` would be filled in too early, on the machine that sends the job.

## How a name is resolved

The machine that runs the job resolves the name, from its own files. Only names travel.

| Where the job runs | Who resolves | From | The job sees |
|---|---|---|---|
| This machine, plain process | `rlock run` | `config.json` here | the real folder |
| This machine, `-image` | `rlock run` | `config.json`, then `worker.json` here | `/paths/<name>`; `datasets` stays `/datasets` |
| PC, plain process | the worker on the PC | `config.json`, then `worker.json` of the PC | the real folder on the PC |
| PC, `-image` | the worker on the PC | the same | `/paths/<name>`, `/datasets`, `/cache/<name>` |
| EC2 worker, RunPod pod | the scheduler there | `paths` in `ec2-adhoc.json`, `spot.json` or `runpod.json`, sent when the worker starts | a folder on the disk that is kept |

- The machine that sends the job checks that the project is registered and sends the project name and the names asked for. The PC trusts that, as it trusts everything else that comes over its SSH account.
- A name that the running machine lacks stops the job before it starts, with the list of names that machine has. This is what a missing cache does today.
- Later, names can steer routing: a run that needs a name that only the PC has goes to the PC.
- Cloud workers are the last stage. Until then a batch that asks for a name is refused, and `send_folders` stays the way to bring files to EC2.

## Who reads and who writes

| Who | Reads | Writes | Enforced or convention |
|---|---|---|---|
| Job in a container | `/workspace`, and the names it was granted | `/workspace`, `/artifacts`, granted names with `write` other than `none` | Enforced by the mounts. A `none` path is mounted read-only. Other names are not mounted |
| Job as a plain process | everything your user can | everything your user can | Convention. rlock sets variables and makes folders. It stops nothing |
| `rlock download`, the catalog | the library | `datasets`, `downloads`, and with `-pc -to` a folder in a cache | Enforced in rlock's own code: it writes through a folder handle (`os.Root`) and cannot leave it |
| Bundled extension | its own folders | its state folder, and data paths that name it | By construction: it gets folder handles, not paths. It is rlock's own code, reviewed like the rest |
| Third-party extension | everything your user can | everything your user can | Convention. It is a program that runs as you |
| A project's `.rlock.json` | nothing | nothing | It can only ask, see below |
| Dashboard | sizes and lists of the folders | nothing in data paths | rlock's own code |

The grant for a job, checked by rlock before it starts:

1. The name exists on the running machine and its folder is there.
2. The project is in `projects` of that entry, or the entry has none.
3. For `write` other than `none`: the checkout is registered, and no other folder on this machine has its name. A folder that is not registered only ever gets read-only paths.

Read-only is the default because the common case is many readers of one copy, and a mistake in a shared folder costs every project a download.

## What `.rlock.json` may do

A project folder is not trusted. Its file may:

- list names in `use_paths`. Lists add up with the global one, as other lists do.

It may not, and rlock ignores it with a line from `rlock run`:

- set `paths`, so it cannot say where a name points, add a name, or change `write`, `projects` or `extensions`;
- get a name that the global config does not grant to it;
- choose the project that paths go by. That is the registration.

A name from `.rlock.json` that is missing or not granted gives a warning, and the variable is not set. The same name given with `-paths` stops the run. The file travels between machines with different drives, and the flag is a deliberate request.

A flag is no more trusted than the file, because the agent that types it works in that folder. So all granting is in the global config, and the flag and the file are two ways to ask.

## Links, missing drives and two writers

**Links**

- `dir` is resolved once, when it is used, and the real folder is what is mounted. rlock refuses `/`, the home folder and anything that holds it (as today), and also the config folder, the state folder and a registered checkout.
- A writable entry and a `none` entry may not lie inside each other. That would make the read-only one writable through the other name. Two old settings that do this keep working, and `rlock paths` warns.
- In a container, a link that leads out of a mount leads nowhere. That is enforced by the engine.
- A plain process follows links. Nothing stops it.
- rlock's own writes stay inside, as downloads do today. `<dir>/<project>` and `<dir>/<project>/<job-id>` are made through a folder handle and have to be real folders. A link in their place is refused, because a plain job could have put it there.

**Missing drives**

- `dir` has to exist and rlock never makes it. That is today's rule, and it protects a folder inside a drive.
- `mount` closes the gap for the mount point itself: rlock compares the device of that folder with the one above it. If they are the same, nothing is mounted and the path counts as missing.
- A missing path stops only the jobs that asked for it. Other jobs run. A container without the library still starts, with a line that says so, as today.
- `rlock paths` and the dashboard show a missing path. rlock does not wait for a drive.
- A drive that goes away during a job gives that job read and write errors. rlock cannot help there.

**Two writers at once**

| `write` | What happens |
|---|---|
| `none` | Only the download queue writes. Files end in `.part` until complete, so a reader never sees half a file. A dataset is `ready` only when all files are |
| `job` | No two jobs share a folder |
| `project` | Jobs of one project can write at once, with `jobs` above 1, `share_worktrees` or a `:second` group. rlock does not lock the folder. Write to a new name and rename |
| `shared` | Left to the tool. uv and HuggingFace lock their caches. rlock adds nothing |

Locks are per machine. Two machines that write the same network drive are not kept apart.

## Folders of extensions

| Folder | Where | Who writes |
|---|---|---|
| Program and manifest, third-party only | `~/.config/rlock/extensions/<name>/` | you, when you install it. rlock and the extension do not |
| State | `<RLOCK_DIR>/extensions/<name>/`, mode `0700`, made by rlock | the extension |
| Data | every `paths.data` entry that names it under `extensions` | the extension, and whoever else the entry allows |

- `extensions` becomes a reserved lock name, like `history` and `incoming`.
- A bundled extension gets its folders as handles. The catalog and downloads are the built-in writers of `datasets` and need no entry. The catalog's queue stays in `~/.local/state/rlock/requests`, where it is now.
- A third-party extension gets `RLOCK_EXT_STATE`, `RLOCK_EXT_DIR` and `RLOCK_PATH_<NAME>` for its data paths, and starts in its state folder. It is trusted code that runs as you. These variables tell it where to stay. They do not keep it there. The docs must say so where extensions are installed.
- A data path for an extension is granted in the global config only, by name, like enabling the extension.
- Removing an extension leaves its state and data. A separate command removes the state folder. rlock never deletes a data path.
- The frontend part of an extension gets no paths. It reaches files only through its backend.

## What containment really is

| Way to run | Files | Honest summary |
|---|---|---|
| Plain process, here or on the PC | none | It is your user. Names are for sharing and order, not for safety |
| Container with rootless Podman | mounts | Real. The job sees the project copy, its artifacts and granted names |
| Container with Docker | mounts | Real for the job itself. The account that may use Docker has the rights of root, as `SECURITY.md` says |
| EC2, RunPod | one shared account or root | As `SECURITY.md` says. Names do not change it |

We looked at confining a plain process:

- **Landlock** (Linux 5.13 and later) can be reached with the standard library, through raw system calls in a small helper that rlock starts before the command. But it only knows "allow these folders". It cannot say "everything, except writing to the library". So rlock would have to list every place a build tool touches: caches in the home folder, `/tmp`, sockets. That list is wrong for somebody on day one. And a job that may talk to Docker or to an SSH agent is past it anyway.
- **bubblewrap** is another program to install, needs user namespaces, which several systems switch off, also inside containers, and is Linux only.
- **macOS** has only `sandbox-exec`, which Apple marks as deprecated and does not document.

So: no confinement of plain processes. The doc and `SECURITY.md` say that read-only for a plain process is a convention. Who needs enforcement uses `-image`, or the system's own means, such as a library that is mounted read-only or owned by another account.

## Old settings

All keep working, with the same precedence as today. Nothing has to be changed.

| Old | Is the same as | Notes |
|---|---|---|
| `datasets_dir` | `paths.data.datasets.dir` | Both set to different folders is an error that names both |
| `RLOCK_DATASETS` in `worker.json` | the name `datasets` on that machine | Still wins over `config.json`. Still `/datasets` in containers |
| `downloads_dir` | `paths.data.downloads.dir`, `write: project` | Same error rule |
| `RLOCK_CACHE_<name>` under `*` | an entry `<name>` with `write: shared`, for all projects | Keeps `/cache/<name>` and the tool variables of `uv`, `huggingface`, `torch`, `triton`. Old names may have capitals and dots |
| `RLOCK_CACHE_<name>` under a project | the same, with `projects: [that one]` | The project is the name the job was sent with, as today |
| `-cache-mounts a,b` | `-paths a,b` | Still needs `-image`. `-paths` does not |
| `rlock download -pc -to data/my-set` | unchanged | The first part may be any name with `write: shared` |
| `projects` in `remote.json` | unchanged, full paths | Decides what is copied. `paths.projects` decides who writes where. Later a key may be a registered name |
| `send_folders` | unchanged | The way to copy a folder to EC2. A named path is the way not to copy |
| `share_worktrees` | unchanged | It is about time, not place. It uses the same project names. Its projects are the ones that can have two writers in a `project` path |
| `/workspace`, `/artifacts`, `RLOCK_ARTIFACTS`, `RLOCK_DIR`, `RLOCK_CONFIG` | unchanged | Fixed places. They are not names in `paths` |

One name defined by an old setting and by `paths.data` with different folders on the same machine is an error. `rlock paths` shows where each name came from.

## Rejected

- **Let `.rlock.json` define paths, limited to its own folder.** A link or `..` turns that into any folder, and the file comes from a folder that is not trusted.
- **Grant by the project name that the folder gives itself.** Any folder can take the name of another.
- **One shared file with the paths of all machines.** rlock never sends config files, and each machine already describes itself.
- **Put everything in `worker.json`.** It is a list of environment variables for jobs, every job reads it, and a machine without it could name nothing.
- **A key `paths` in `.rlock.json` with another type than in `config.json`.** Both files take the same settings. So the request is `use_paths`.
- **`$RLOCK_PATH_X` as the only way in a command.** The shell of the sending machine fills it in before rlock sees it.
- **`@name/…` in commands.** It collides with npm package names.
- **Mount new names under `/cache`.** A read-only folder of weights is not a cache. Old caches stay there.
- **Copy data to each job, or link it into the project copy.** That is the copying this design removes, and links do not cross into containers.
- **Landlock, bubblewrap or `sandbox-exec` for plain jobs.** See above.
- **Make `dir` when it is missing.** It fills the disk under a drive that is not mounted.
- **A separate `models` library.** The catalog keeps models and datasets in one library now. A second read-only name is one line of config for who wants it.

## Build plan

Each step leaves the tests passing.

1. **Names and a view.** This step is built, apart from the list on the dashboard.
   - `paths` in `match.Config`, read from the global config only, with `data.<name>.dir`, `write`, `projects`, `extensions`, `env` and `mount`.
   - One resolver that turns `paths.data`, `datasets_dir`, `downloads_dir`, `RLOCK_DATASETS` and `RLOCK_CACHE_*` into one list, with the source of each and the checks for names, `~/`, existence and differing doubles.
   - `OpenLibrary` and the default download folder ask the resolver. Their behaviour does not change.
   - `rlock paths [-json] [-pc]`, and the same list for the dashboard.
   - The state folder of an extension, and `extensions` as a reserved lock name.
   - `docs/configuration.md`, the Folders section of `docs/optional-parts.md`, `SECURITY.md`. Jobs do not change yet.
2. **Jobs use names.** `-paths`, `use_paths`, `RLOCK_PATH_<NAME>` and `env`, for plain processes and containers, here and on the PC. `none` and `shared` only. Mounts in `/paths/<name>`. The nesting rule.
3. **Projects.** `paths.projects` and `paths.project_roots`, the check for two folders with one name, the worktree check, then `write: project` and `job` with folders made through a handle.
4. **Extensions.** Handles for bundled ones, variables for third-party ones, `extensions` on an entry.
5. **Comfort.** `{path:name}` in commands, routing by names, registered names as keys in `remote.json`.
6. **Cloud workers.** `paths` in `ec2-adhoc.json`, `spot.json` and `runpod.json`.
7. **Maybe.** `"one_writer": true` on an entry, so that jobs that use it take turns. Cleanup of old `job` folders.

## Choices that later steps depend on

- **The words** are `paths`, `use_paths`, `-paths`, `RLOCK_PATH_<NAME>` and `/paths/<name>` in containers. They are hard to change once jobs use them, so they are fixed with step 1.
- **A folder that is not registered** gets read-only paths only. The looser rule, that it may also use `shared` caches, is what `RLOCK_CACHE` under `*` allows today, and that stays for caches that are set that way.
- **`project` and `job` output folders** come with step 3. Until then `/artifacts` is the place for what a job makes.
- **Plain processes are not confined**, and the docs say so. A Landlock switch on Linux would break some tools and would not exist on macOS.
- **Models and datasets share one library**, as in the catalog. A second read-only name is one line of config for who wants it.
- **Jobs that share a `project` folder do not take turns.** That is a convention until step 7 shows that it is needed.
