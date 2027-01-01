# ☁️ Personal EC2 worker

Choose EC2 for large test batches, mutation testing and browser suites, or for a day with a long queue on your own machine. Only checkouts that you approve go there. Without it, rlock needs no AWS configuration.

**Start with the [ad hoc worker](adhoc.md).** `rlock ec2 up` starts one, `rlock ec2 down` or 10 idle minutes remove it, and only a snapshot of the caches stays. Only you start it: sending a job never does. The other guides are for a worker or pool that you keep.

| Task | Guide |
|---|---|
| ⚡ Worker for a few hours | [`rlock ec2 up` and `rlock ec2 down`](adhoc.md) |
| 🔧 First launch of one to keep | [Account, network, SSH key and private config](setup.md) |
| 🖥️ Add capacity | [Worker pools and frontend shards](pool.md) |
| 🔁 Run overnight | [Enable unattended Spot recovery](recovery.md) |
| ▶️ Submit work | [Batch flags, databases, browser suites and results](jobs.md) |
| 🧪 Resume locally | [Import mutation results and run local diffs](mutations.md) |
| 🧹 Manage storage | [Migrate the disk or remove the worker](maintenance.md) |

```mermaid
flowchart LR
    You[Your machine] -->|AWS CLI| EC2[Spot worker]
    You -->|SSH and rsync| Q[Durable queue]
    Q --> S[CPU and RAM scheduler]
    S --> A[Part A and PostgreSQL]
    S --> B[Part B and PostgreSQL]
    A --> D[(Encrypted data disk)]
    B --> D
    D -->|Collect results| You
    E[EventBridge] --> L[Recovery Lambda]
    L -->|Check capacity| EC2
    EC2 --> Q
```

**Cost** starts when a worker launches. A worker that you keep stops after 10 idle minutes by default, and its volumes remain billable. The dashboard is read-only. Sending jobs and collecting results never start a worker.

**Trust boundary** — Only use this with trusted repositories. Jobs share one Linux account, disk, Go caches and loopback network. PostgreSQL servers use separate data directories and ports with the en_US.UTF-8 database locale. They trust local connections. Docker group membership also gives jobs root-equivalent access on this dedicated machine. Anyone who can execute a job can read other projects on this worker.

---

[🏠 rlock](../../README.md) · [📊 Dashboard](../../docs/dashboard.md)
