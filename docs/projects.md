# 📁 Configure a project

```
cd my-project && rlock init
```

Writes `.rlock.json`, seeded from Makefile targets containing `test`, `e2e`, `integration`, `fuzz` or `check` (skipping `-up`, `-down`, `-stop`, `-logs`, `-watch`, `-user`, `-status`).

```json
{
  "project": "my-app",
  "resource": "heavy",
  "match": ["make (integration|ui-e2e)(\\s|$)"],
  "ignore": ["--quick"],
  "disabled": false
}
```

- `match`: regexes anchored at the start of each shell segment (after `VAR=x`, `env`, `time`, `rtk`). Added to the built-ins: `go test`, `cargo test`, `pytest`, `playwright test`, `vitest`, `npm|pnpm|yarn|bun [run] test|e2e|check`, `svelte-check`, `docker build`, `docker compose build|run`, `docker compose up -d`.
- Matching sees through `bash|sh|zsh -c '...'` and `eval`, skips heredoc bodies unless a shell reads them, and ignores `make` flags (`-C`, `-f`, `-j N`) so `make -C web check` matches `make check`.
- `cd X && ...` and `make -C X` are matched against the `.rlock.json` of the directory they land in, so a command aimed at another project uses that project's patterns. Each command is also checked against the session directory's config. If the target project uses a different `resource`, the suggested wrapper adds `-resource`.
- `ignore`: regexes searched anywhere in the segment. Built-in: `--watch`, `watch`, `--ui`.
- `project`: the name runs are recorded and shown under. Without it, rlock uses the name of the git repository at `remote.origin.url`, and follows a clone of a local folder to that folder's own name. Without a remote it uses the repository's folder name. The name of a git worktree, or of a clone in a folder with another name, is recorded separately. A scratch copy is recorded under the project of the Claude Code or Codex session that ran it: a folder outside any git repository or project file, or a repository without a remote in a temporary folder such as `/tmp`. Only the project file sets this, not the global config. `rlock init` fills it in.
- `resource`: the name of the lock. On this machine all commands take turns, whatever the name. On a PC each name has a lock of its own, and on an EC2 worker jobs with the same name never run at the same time. Most projects leave it out.
- Global defaults: `~/.config/rlock/config.json` (same shape; `RLOCK_CONFIG` overrides the path).
- [Settings](configuration.md) lists everything that can go in these files.

State and history live in `~/.local/state/rlock/` (`RLOCK_DIR` overrides). `history` and `incoming` are reserved and cannot be used as resource names.

## Claude Code and Codex

One command, `rlock hook`, tells agents how to use rlock, so no `CLAUDE.md` or `AGENTS.md` has to. When a session or a subagent starts, it gives the general rules. When a Bash command matches a heavy pattern, the hook denies it and tells the agent why, how to re-run it wrapped (`rlock run -- ...`), what the queue does, and the current holder. The agent never releases anything by hand.

It denies instead of rewriting the command because other PreToolUse hooks (e.g. RTK) also rewrite `go test`/`make`/`npm`, and competing rewrites race.

[Install rlock](../README.md#-quick-start) first, then add these under `hooks` in `~/.claude/settings.json`, and in `~/.codex/hooks.json` for Codex:

```json
"PreToolUse": [{"matcher": "Bash", "hooks": [{"type": "command", "command": "~/go/bin/rlock hook", "timeout": 10}]}],
"SessionStart": [{"hooks": [{"type": "command", "command": "~/go/bin/rlock hook", "timeout": 10}]}],
"SubagentStart": [{"hooks": [{"type": "command", "command": "~/go/bin/rlock hook", "timeout": 10}]}]
```

- `~/go/bin` is where Go puts programs. If `command -v rlock` prints another path, use that one.
- Codex skips a new or changed hook until you approve it with `/hooks`.
- Before `rlock ec2 up`, `rlock ec2 start`, `rlock runpod start` or `rlock run -target runpod`, Claude Code asks you. Codex has no such question in its hooks, so there it is blocked and you run it yourself.
- It finds these behind `timeout`, `env`, `sudo` and the like, a full path, `if`, quotes, redirections, `eval`, `bash -c` and a heredoc that a shell reads. It also asks when the action or the `-target` is a variable. Text that only mentions a command, such as a commit message, does not count.
- A command that must stay on this machine in every session belongs in `local` in `remote.json`, not in the instructions of a project.

## Limits

- Only the duration of the wrapped command is locked. Containers or dev servers left running afterwards (`docker compose up -d`, `make api`) keep their ports; the lock does not.
- Commands inside Makefiles or scripts are not intercepted, only what the agent types. That goes for the question before a paid start too. Wrap at the entry point. A wrapper script like `./run.sh` is invisible to the hook unless you add it to `match`.
- Anything started outside Claude Code and Codex (editor test runners, plain terminals) bypasses the hook.
- `cd` is tracked linearly through a command, without modelling subshell scope.
- If `rlock` itself is `SIGKILL`ed the lock frees while its child may keep running.

---

[🏠 rlock](../README.md) · [⚡ Fast lane](fast-lane.md) · [⌨️ Commands](commands.md)
