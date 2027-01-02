# 🚀 RunPod batches

`rlock run -target runpod` runs a batch on a [RunPod](https://www.runpod.io) pod that rlock rents and starts when there is work. A pod costs money while it runs. It uses the same queue as [EC2 batches](../provisioning/ec2/jobs.md), so parts, `-inputs`, `-cores`, `-memory-mb` and collecting work the same way.

This has been tested against a fake RunPod API, not yet against RunPod itself. Watch the console on your first runs.

## Set it up

1. Create a RunPod API key that can manage pods and run commands on them (`pods:write`), and save it in a file that only you can read. In a team account the role also needs the Terminal permission.
2. Put `runpod.json` next to the global rlock config, `~/.config/rlock/runpod.json`:

```json
{
  "api_key_file": "~/.config/rlock/runpod-key",
  "image": "runpod/pytorch:REPLACE-WITH-A-TAG",
  "gpu": "NVIDIA GeForce RTX 4090",
  "projects": ["/absolute/path/to/checkout"],
  "max_hourly_usd": 1.0
}
```

```sh
rlock run -target runpod -detach -- python train.py     # prints a batch ID
rlock job status|logs|collect|cancel <batch_id>
rlock job edit <batch_id> -wait 48h                     # while it still waits
rlock runpod status|list|start|stop
rlock runpod delete -force                              # deletes the pod and its disk
```

| Setting | Meaning | Default |
|---|---|---|
| `image` | Container image. It has to run sshd from `PUBLIC_KEY`, as RunPod's official images do | required |
| `gpu`, `gpu_count` | GPU type ID and how many | `gpu_count` 1 |
| `cpu`, `vcpus` | CPU flavor, instead of `gpu`. Needs `network_volume_id` | `vcpus` 4 |
| `projects` | Full paths of the checkouts that may be sent | required |
| `volume_gb`, `network_volume_id` | What is kept in `/workspace`: queue, results and caches | 50 GB volume disk |
| `disk_gb` | Container disk, which a stop empties | 40 |
| `jobs` | Parts that may run at once. They share the GPUs | 1 |
| `idle_minutes` | The pod stops itself after this long without work | 10 |
| `max_hours` | RunPod stops the pod this long after the last submission, whatever happens | 24 |
| `max_hourly_usd` | No new work goes to a pod that costs more per hour. A new one is deleted again | no limit |
| `cloud`, `data_centers` | `SECURE` or `COMMUNITY`, and where | `SECURE` |
| `api_key_file` | File with the key. Without it, `RUNPOD_API_KEY` | |

## What it costs, and what stops it

- **Running time.** The pod stops itself when idle. As a backstop it is created with a stop time, which every submission and `rlock runpod start` moves to `max_hours` from then. A part that is still running when the pod stops ends with exit 125: its log and files are kept, and it is not run again. Parts that had not started run when the pod is next started.
- **Disk.** A stopped pod is still billed for its volume disk. `rlock runpod delete -force` ends that too. A network volume is billed until you delete it in RunPod.
- **A new pod that never becomes usable**, say because its image has no sshd, is deleted again.
- **Turned off** with `"allow": false` for `runpod` in the global config, nothing new is sent and `rlock runpod start` is refused. What was already sent can still be collected or cancelled while the pod runs. To wake a stopped pod for that, turn RunPod on again first.
- **A stopped pod can lose its GPU** to someone else, so that starting it fails. Your results are on its disk. Start it later, or delete it and submit again. With a network volume, the results outlast the pod: `rlock runpod start` rents a new one that sees them.
- Only `rlock run -target runpod` and `rlock runpod start` rent or start a pod. `status`, `list`, `logs`, `collect`, `cancel` and `edit` never do. On a stopped pod, `collect`, `cancel` and `edit` say so: run `rlock runpod start` first. Starting it also lets batches that wait there run, including one that you want to cancel.
- The [hook](projects.md#claude-code-and-codex) asks you before an agent runs `rlock run -target runpod` or `rlock runpod start`.

## Good to know

- A changed `image`, `gpu` or disk size takes effect on a new pod. Collect your results, then run `rlock runpod delete -force`.
- A network volume serves one machine. rlock does not set up a pod whose volume holds the queue of another machine, because pods run as root and a job there could change what this one gets back. If that machine no longer uses the volume, remove its `/workspace/rlock/rlock-…` folder, from a terminal on any pod with the volume.
- Files are copied over SSH to the pod's public address. A pod gets a new host key at each start. rlock asks RunPod for it, by running a command on the pod through the API, and connects only to a pod that has that key. It does not connect when RunPod cannot run the command, or when the image keeps its host keys outside `/etc/ssh`. An image that was published with host keys in it gives every pod the same ones, so the check proves little there. rlock only refuses a shared volume for new work: what was sent before can still be collected and cancelled.
- The pod has no database or Docker services, unlike an EC2 worker.
- Your own API key is not sent to the pod. RunPod puts a key of its own into each pod, which it describes as limited to that pod. rlock leaves it out of a job's environment, but a job runs as the same user as the worker and can still read it. Expect that a job can stop or delete its pod, or move its stop time, so run only code that you trust there.
- In a RunPod team account, add `~/.config/rlock/runpod/key.pub` to the account's SSH keys, as team pods ignore `PUBLIC_KEY`.

---

[🏠 rlock](../README.md) · [🧩 Optional parts](optional-parts.md) · [📦 Jobs](jobs.md)
