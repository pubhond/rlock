---
name: rlock-setup
description: Use when someone wants to install, set up, update or remove rlock on the computer they work on, when an agent starts tests or builds without waiting for a turn, or when commands wait longer than expected.
---

# Set up rlock on this machine

Works on macOS and Linux. The guides that this skill links to are in the rlock repository, but the program does not need a copy of it. `rlock help <command>` explains every flag and `rlock help config` every setting. Read them instead of guessing.

The files in the user's home folder are theirs. Before you change one, such as `~/.claude/settings.json`, show what you will add, and keep everything that is in it.

## 1. Install the program

```sh
go install github.com/pubhond/rlock@latest
```

This needs Go 1.27.5 or newer. Done when `command -v rlock` prints a path in a new shell. If it does not, add `export PATH="$(go env GOPATH)/bin:$PATH"` to the shell profile.

## 2. See one command wait for another

Start `rlock run -- sleep 20` in the background, and then `rlock run -- echo "my turn"`. Done when `rlock status` shows one that runs and one that waits, and both end with exit code 0.

## 3. Add the hook

The hook stops an agent that starts a heavy command, and tells it to use `rlock run`. Use the path that `command -v rlock` prints. Add the three entries from [Claude Code and Codex](../../../docs/projects.md#claude-code-and-codex) under `hooks` in `~/.claude/settings.json`, in `~/.codex/hooks.json`, or in both. Then ask the hook about a command:

```sh
printf '{"hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"%s"},"cwd":"%s"}' "go test ./..." "$PWD" | rlock hook
```

Done when the settings file is still valid JSON and the answer has `"permissionDecision":"deny"`. Tell the user that sessions which are open now need a restart, and that Codex asks them to approve the hook with `/hooks`.

## 4. Add the projects

Ask which projects start heavy commands. In each of them:

1. Run `rlock init`. It writes `.rlock.json` with the Makefile targets that look like tests.
2. Read the Makefile, `package.json` and the scripts. The hook sees only what an agent types, not what a script starts. So add every target and script that runs tests, builds, browsers or Docker to `match`, and light forms of them to `ignore`.
3. Ask the hook about each of these commands, as in step 3, from the folder of the project.

Done when every heavy command of the project gives `deny`, and `git status` gives no answer.

## 5. Show the queue

`rlock dashboard` serves http://127.0.0.1:7373 for as long as it runs. A browser signs in once with a link. Ask the user to run `rlock dashboard link` in their own terminal and open what it prints. Do not run it yourself: the link is a key, and it would end up in your transcript. On macOS, `rlock service install` starts it at every login. Ask before you install that.

## When commands wait too long

`rlock status` gives the reason after "because".

| Reason | What helps |
|---|---|
| one run at a time may go | `{"jobs": 2}` in `~/.config/rlock/config.json`, if the computer has room for two. Read [Several runs at once](../../../docs/parallel.md) first |
| another run of the same project or worktree | `share_worktrees`, in the same guide, for projects whose runs share no port and no database |
| it needs more free memory | Close programs. For a script, give an estimate: `rlock run -needs cores=2,mem=2g,time=5m -- ./check.sh` |
| too much work for one computer | A second computer (skill `rlock-second-pc`) or a rented one (skill `rlock-ec2`) |

## Update and remove

- **Update:** step 1 again. If the dashboard is a service, run `rlock service install` too.
- **Remove:** `rlock service uninstall` on macOS, then the hook entries and the program itself. The settings in `~/.config/rlock` and the history in `~/.local/state/rlock` go only if the user says so.
