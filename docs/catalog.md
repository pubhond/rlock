# Catalog: ask for models and datasets

The catalog is a list of models and datasets and how far each is on every host. An agent asks for one, the host that should have it downloads it, and the dashboard shows the progress.

The catalog is an [extension](extensions.md) that comes with rlock. Switch it on in the global `config.json` of each host that keeps files, and of the machine that runs the dashboard, together with a `datasets_dir` (see [downloads](downloads.md)):

```json
{"extensions": {"catalog": true}, "features": {"datasets": true}, "datasets_dir": "/mnt/data/datasets"}
```

`"features": {"catalog": true}` is the older way to write it and still works.

## Ask

```
rlock catalog request org/name -host gpu-box
rlock catalog request https://example.com/images.zip -licence cc0 -unpack
rlock catalog status
rlock catalog cancel|retry|approve <name> [-host alias]
```

`-host` is an SSH alias from `remote.json`. Without it, this machine is used if it keeps datasets, else the default worker. `request` returns at once; the answer is `ready` with the path a job sees, or `queued`, `downloading`, `unpacking`, `approval` or `failed`. Asking twice gives the same request.

A licence is required: give `-licence` when the source does not state one. The name of the folder comes from the source, in small letters; `-name` sets another.

`rlock mcp` offers the same as `request_data`, `data_status`, `cancel_data` and `retry_data`.

## Keep a list, and sync by hand

```
rlock catalog add openai-community/gpt2
rlock catalog add https://huggingface.co/datasets/org/set -name my-set -licence cc0
rlock catalog add https://example.com/images.zip -about "Photos of birds" -licence cc0 -sha256 ...
rlock catalog list
rlock catalog sync [-pc] gpt2
rlock catalog rm [-files] gpt2
```

- **`add`** takes a HuggingFace `org/name`, `org/name:revision` or repo URL, or the address of one file. A model and a dataset may share a name: `-kind dataset` or the dataset's URL picks the dataset. An entry never replaces one from another source: use `-name`, or `rm` the other first.
- An address with a `?` part is refused, because that part may hold a key and the catalog does not keep it. `rlock download -dataset` takes such an address.
- **`sync`** waits for its turn with every other download and keeps to `download_rate`. It checks the size and, where the source gives one, the SHA-256. When a checksum changed at the source since `add`, it stops until you `add` the entry again.
- **`sync -pc`** downloads on the PC and reconnects like `rlock download -pc`. The PC needs `"extensions": {"catalog": true}` in its own `config.json`, and a dataset library.
- **`rm -files`** also deletes the files that a sync or request brought into the library of this machine, with what was unpacked from them. Anything else in the folder stays, and a dataset that the catalog did not make is refused.

A folder in the library that came from somewhere else is never filled or replaced by the catalog.

## Private and gated repos

The machine that downloads needs the token, so with `-pc` or `-host` that is the other machine. It reads `RLOCK_HF_TOKEN`, then `HF_TOKEN`, then `tokens.json` beside its `config.json`:

```json
{"huggingface": "hf_..."}
```

Make that file with mode `0600`, or use the Configure page of the dashboard for the machine that runs it. Storing a token, asking for a download and approving one on the dashboard need its [login](dashboard.md#sign-in). The token goes to huggingface.co only, after it refused a request without one, and not to the servers it redirects to.

## Several hosts

`remote.json` may list more machines than the default `host`:

```json
{"host": "pc", "hosts": ["pc", "gpu-box"]}
```

The dashboard shows what each has. A host counts as having an entry only when the dataset is complete and from the same source.

## Unpacking

`-unpack` unpacks zip, tar, tar.gz, tgz and tar.bz2 files into a folder beside them. Links and names that would leave the folder are refused. An archive that was just downloaded is removed afterwards; one that was already in the library is kept, because a job may be reading it.

## The downloader

A request starts `rlock catalog worker -until-idle` on the host. It does not survive a reboot: after one, the next request starts it again. To resume by itself, run `rlock catalog worker` as a service.

Settings in the host's `config.json`:

| Setting | Meaning |
|---|---|
| `download_rate` | Speed limit that all downloads share, such as `700k` |
| `catalog_parallel` | Downloads at once, 2 by default |
| `catalog_budget` | Size the library may reach, such as `100g` |
| `catalog_approve_over` | Requests above this size wait for approval. Off by default |
| `catalog_copy_from` | SSH aliases to copy from before using the internet, when they have the dataset from the same source. Needs `rsync` and key login from this host to them |

The budget is checked against the download size when you ask, and against the unpacked size when unpacking. Approval looks at the download size only.
