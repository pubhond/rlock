# ⌨️ Commands and logs

```
rlock run [-target auto|here|local|pc|ec2|runpod] [-resource heavy] [-wait 30m] [-alone] [-must-finish] [-needs estimate] -- <command...>
rlock ec2 status|list|balance|collect|cancel BATCH_ID       inspect the worker, collect or cancel a batch
rlock ec2 up [-hours 6] | down [-force]                     start or remove an EC2 worker, which costs money (macOS)
rlock runpod status|list|collect|cancel|start|stop|delete   the same for the RunPod pod
rlock job status|logs|cancel|collect|edit <id>              one job or batch; list shows all
rlock targets                                               where runs may go and what for
rlock status [-pc] [-json]                                  who holds what, who is waiting
rlock history [-n 20] [-json]                               most recent recorded runs
rlock draw [-o file]                                        3D plots of what the jobs of the biggest projects cost
rlock logs [pid]                                            follow the output of running jobs
rlock dashboard [-addr 127.0.0.1:7373]                      serve the history dashboard
rlock dashboard link [-new]                                 print the link that signs a browser in
rlock service install|uninstall|status [-addr ...]          run the dashboard at login (macOS launchd)
rlock init [-f] [dir]                                       write .rlock.json for a project
rlock hook                                                  what the Claude Code or Codex hook runs
```

## Help

- `rlock help`, or `rlock` alone, lists the commands that this machine is set up for, and names the parts that are left out.
- `rlock help run`, or `rlock run -h`, explains one command, with its flags and examples.
- `rlock help all` explains every command, also those of parts that are not set up, and says what each part needs.
- `rlock help config` prints all [settings](configuration.md).

[Optional parts](optional-parts.md) shows how to switch a part on. `-alone`, `-must-finish` and `-needs` are for [several runs at once](parallel.md), and `-detach`, `-image` and `-gpu` for [detached, container and GPU jobs](jobs.md).

## Runs

`rlock run` exit codes: the command's own code, `75` if the wait for a turn or for memory hit `-wait` or the system refused another process, `124` if it reached its `-timeout`, `125` if the result is unknown, `127` if the command does not exist, `130` if interrupted while queued, `137` if stopped to protect the machine's memory.
Nested `rlock run` for a resource already held by the parent runs directly (`RLOCK_HELD`).

While a run waits, its message, `rlock status` and the dashboard say why.

## Plots

`rlock draw` makes one web page with a 3D plot for each of the five projects with the most jobs, and opens it. Each dot is a job from the history, placed by run time, cores used and peak memory, and coloured by the kind of work, which rlock works out from the command. For scripts of your own, set [`draw`](configuration.md#only-in-configjson) in `config.json`. The plots turn together, and a table below has the medians. Jobs without measurements, such as those on EC2, and jobs under 0.1 s or 10 MB are left out. The page works offline. With `-o` it goes to that file and is not opened. It contains commands from your history, so check it before you share it.

## Logs

`rlock logs` follows every running job, including jobs sent to the PC, and picks up new ones until Ctrl-C. `rlock logs <pid>` follows one job and exits when it ends. Each line starts with the project, the process number and where the job runs: `mac` or `linux` for this machine, `pc`, `ec2` or `runpod`.

Lines that start with `[rlock]` are from rlock itself: why a job waits (at most once a minute), a move to EC2 and back, a job that gave up or was stopped for memory, and an EC2 worker that starts or stops.

In a terminal, each job keeps a consistent prefix color while you follow it. Starts appear in bold cyan, successful exits in green and failures in red. Set `NO_COLOR=1` to disable rlock’s colors. Redirected output skips these colors. Jobs can still emit their own colors.

A job writing to a file is read from that file. Piped output is copied by a small helper process to a file in the state folder, emptied when it reaches 64 MB and removed by a later run. A job writing to a terminal or to `/dev/null` is listed but cannot be followed. So is a job that holds a lock but was not recorded, usually because it started before rlock was updated. Finished jobs are not kept.

## EC2

EC2 has a durable queue and separate output. With a [worker pool](../provisioning/ec2/pool.md), rlock assigns parts automatically. Use `-target ec2 -worker b` for a specific host or `rlock ec2 start b` and `rlock ec2 stop b` to manage it. Use [batch commands](../provisioning/ec2/jobs.md) for its flags, live status and result collection.

---

[🏠 rlock](../README.md) · [⚙️ Settings](configuration.md) · [📊 Dashboard](dashboard.md) · [🧭 Routing](pc.md)
