# 🔒 rlock

[![MIT licence](https://img.shields.io/badge/licence-MIT-blue)](LICENSE)
[![Go 1.27.5 or newer](https://img.shields.io/badge/Go-1.27.5%2B-00ADD8?logo=go&logoColor=white)](go.mod)
![macOS and Linux](https://img.shields.io/badge/macOS%20%7C%20Linux-lightgrey)
![Works with Claude Code and Codex](https://img.shields.io/badge/works%20with-Claude%20Code%20%7C%20Codex-8A63D2)

**Many AI coding agents, one computer, no fights.** rlock makes heavy commands, such as test suites, builds and browser tests, take turns instead of all starting at once. When the queue gets long, they can also run on a second PC or on a rented cloud machine.

![The dashboard of rlock. On the left the laptop, with one running and four waiting commands. On the right an EC2 worker, with nine running commands.](docs/images/now.png)

*The dashboard, with the names of our projects blurred. A coloured band is a command while it ran. The shape below the bands is the number of commands that waited.*

## 🚀 Quick start

**1. Install it.** You need Git and [Go](https://go.dev/dl/) 1.27.5 or newer.

```sh
go install github.com/pubhond/rlock@latest
```

If your shell cannot find `rlock` after that, add `export PATH="$(go env GOPATH)/bin:$PATH"` to your shell profile, such as `~/.zshrc` or `~/.bashrc`.

**2. See it work.** Start two commands, and the second one waits for the first:

```console
$ rlock run -- sleep 20 &
$ rlock run -- echo "my turn" &
$ rlock status
heavy: HELD by my-app (`sleep 20`, pid 47344) for 2s
  #1 waiting 1s: my-app (`echo 'my turn'`, pid 47428)
     because another run of the same project or worktree is still going
```

**3. Let your agents use it.** Add this under `hooks` in `~/.claude/settings.json` for Claude Code, and in `~/.codex/hooks.json` for Codex. Then start a new session.

```json
"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "~/go/bin/rlock hook", "timeout": 10}]}],
"SessionStart": [{"hooks": [{"type": "command", "command": "~/go/bin/rlock hook", "timeout": 10}]}],
"SubagentStart": [{"hooks": [{"type": "command", "command": "~/go/bin/rlock hook", "timeout": 10}]}]
```

- `~/go/bin` is where Go puts programs. If `command -v rlock` prints another path, use that one.
- Codex uses the hook only after you approve it there with `/hooks`.
- The hook knows common test and build commands. For your own scripts, run `rlock init` in the project and [add them](docs/projects.md).

**4. Watch the queue.** Run `rlock dashboard` and open the link that it prints, which signs your browser in at [127.0.0.1:7373](http://127.0.0.1:7373). On macOS, `rlock service install` keeps it running.

✨ **And then**

- `rlock help` lists the commands, `rlock help run` explains one, and `rlock help config` prints every setting.
- With `{"jobs": 2}` in `~/.config/rlock/config.json`, two heavy commands run at once when they fit.
- `rlock history` shows the last commands, and `rlock draw` plots the time, processor and memory that they used.
- 🤖 **An agent can set it up for you.** Clone this repository, start Claude Code in it, and type `/rlock-setup` for one machine, `/rlock-second-pc` for a second computer or `/rlock-ec2` for a cloud worker.

## 🤯 Why agents need a queue

One person starts one test suite at a time. Ten AI agents start ten, and they do it again after every change.

On one machine, those commands then need the same things at the same time:

- 🧠 **Memory and processor.** Everything slows down, until the system runs out of memory and stops programs.
- 🔌 **Ports, databases and Docker.** Two browser suites need the same port, and one of them fails.

A test that fails for such a reason looks like a bug, and the agent starts to look for one that does not exist.

rlock puts the commands of all agents and projects in one queue. An agent does not have to know about the others. It runs its command, sees why it waits, and gets the output and the exit code as usual.

### 📈 What it did for us

We run agents for many projects on one laptop with 16 GB of memory. From 17 to 31 December 2026, rlock recorded 11,632 commands:

- At the busiest moment, 23 commands ran or waited on the laptop. At another moment, the memory peaks of all that ran or waited added up to more than 36 GB.
- Of the 9,239 commands on the laptop, 32% were small enough to skip the queue. Half of the others waited less than 40 seconds, and one in ten waited more than 18 minutes.
- The other 2,393 commands ran on a second PC and on EC2. They took 415 hours of run time, about twice as much as all those on the laptop.

## ⚙️ How it works

1. **A command asks for its turn.** You or an agent types `rlock run -- go test ./...`. Agents learn this from a hook for Claude Code and Codex: it stops a heavy command and tells the agent how to run it through the queue.
2. **Small commands start at once.** rlock measures the time, processor use and memory of every command. One that was light in its last runs skips the queue, and so do most tests of named files. See [fast lane](docs/fast-lane.md).
3. **The others wait in line.** The next one starts when the one before it is done and there is enough free memory. You can also let [several run at once](docs/parallel.md), as long as they fit.
4. **The turn ends with the command**, also when it crashes or is stopped. Nobody has to release anything.

rlock always says why a command waits, and why it did not skip the queue:

![Details of one running command: since when it runs, how long it waited, the expected memory, and why it takes the lock.](docs/images/job.png)

It is one Go program without other dependencies, and there is no server to run. The history and the logs are files on your own machine. Nothing leaves it until you set up another machine.

## 🧭 Where a command runs

A new install uses only the machine that it is on. Each other place is optional.

```mermaid
flowchart TD
    start["rlock run -- command"] --> small{{"Small command?"}}
    small -->|yes| now["Starts at once on this machine"]
    small -->|no| pc{{"PC set up for this project?"}}
    pc -->|no| queue["Waits for its turn on this machine"]
    pc -->|yes| busy{{"PC busy, and room here?"}}
    busy -->|yes| queue
    busy -->|no| remote["Takes a turn on the PC"]
    remote -.->|PC does not answer| queue
    queue --> here["Runs on this machine"]
    queue -.->|EC2 worker is up and has room| cloud["Runs on the EC2 worker"]
```

| Place | What for | What you need |
|---|---|---|
| 💻 This machine | Everything, without any settings | macOS or Linux |
| 🖥️ [A PC](docs/pc.md) | The commands of projects that you list, over SSH | A computer with Linux, or Windows with WSL2 |
| ☁️ [EC2](provisioning/ec2/README.md) | Commands that wait here while a worker is up, and large batches | An AWS account. A worker costs money while it is up |
| 🎮 [RunPod](docs/runpod.md) | Batches on a rented GPU | A RunPod account. A pod costs money while it runs |

- rlock prints where a command goes and why. With `-target here`, `pc`, `ec2` or `runpod`, you choose the place yourself.
- Only projects that you list are sent to another machine. Known secret files, such as `.env`, stay behind.
- The output, the exit code and the files that the command changed come back. Files that Git ignores stay there, and [files that configure an agent](docs/pc.md#files-and-environment) are kept apart.
- Only you start an EC2 worker, with `rlock ec2 up`. Sending a command never does. A RunPod pod starts when you send it a batch.

## 💡 Good to know

- The hook recognises commands by their text. A heavy command that it does not know starts without a turn, until you [add it](docs/projects.md).
- rlock keeps heavy commands apart. It does not protect you from a command: it runs with your own rights, here and on a PC.
- Three things work on macOS only: `rlock ec2 up`, `rlock service`, and [stopping a command when memory runs out](docs/resources.md).

## 📚 Guides

| What | Guides |
|---|---|
| **Use it** | [Commands and logs](docs/commands.md) · [Dashboard](docs/dashboard.md) · [All settings](docs/configuration.md) |
| **Set up your projects** | [Projects and the hook](docs/projects.md) · [Fast lane](docs/fast-lane.md) · [Several runs at once](docs/parallel.md) · [Resource limits](docs/resources.md) |
| **Add more** · [Extensions](docs/extensions.md) | [Optional parts](docs/optional-parts.md) · [Detached, container and GPU jobs](docs/jobs.md) · [Downloads and datasets](docs/downloads.md) · [Named folders](docs/paths.md) · [Catalog of models and datasets](docs/catalog.md) · [Extensions](docs/extensions.md) |
| **Use other machines** | [A PC](docs/pc.md) · [Windows with WSL2](provisioning/README.md) · [EC2](provisioning/ec2/README.md) · [RunPod](docs/runpod.md) |

## 🔄 Update

Run `go install github.com/pubhond/rlock@latest` again. If the dashboard runs as a service, restart it with `rlock service install`. A PC and an EC2 worker that you keep have [their](provisioning/README.md#worker-updates) [own steps](provisioning/ec2/setup.md#4-install-replacement-support).

## 💬 Questions, ideas and changes

- 🐛 **Issues are welcome.** [Report a bug or suggest an idea](../../issues/new/choose), and we look at it when we can. Issues are public, so take out private names, paths and keys first.
- 🍴 **Pull requests are not accepted.** You may fork rlock and change it as you like. See [contributing](CONTRIBUTING.md).
- 🔐 **Security problems** go to us [in private](SECURITY.md).

## 📄 Licence

[MIT](LICENSE). You may use, change and share rlock, also at work. `rlock draw` contains [Plotly](https://github.com/plotly/plotly.js), which has the [MIT licence](draw/plotly-license.txt) too.
