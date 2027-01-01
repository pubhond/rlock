# 🧵 Several runs at once on this machine

Off by default. In `config.json` or `.rlock.json`:

```json
{
  "jobs": 3,
  "share_worktrees": ["my-project"],
  "ports": ["with-server\\.sh", "\\bport[= ]\\d+"],
  "quick": ["node --test( \\S+\\.test\\.mjs)+", "pnpm run check"],
  "quick_runs": 2
}
```

- **`jobs`** is how many heavy runs may go at once. The next one starts when enough of the processor has been idle for 10 seconds and the expected memory of all of them fits, and what is running may still grow to what it is expected to use. If free memory falls below 1 GB, the later runs are stopped with exit code `137` and the first carries on.
- **`share_worktrees`** names projects whose worktrees may run at the same time. Two runs from the same worktree still wait for each other. Without it, runs of one project do.
- **`ports`** are patterns (regexes searched anywhere) for commands that use a fixed port. rlock also looks for them in the shell scripts a command runs, but not in scripts that those start. Such runs, and those that mention a browser, take turns and never skip the lock.
- **`quick`** are patterns for whole commands that skip the lock from the first run, like [named tests](fast-lane.md). They go back to it when more than half of the last 20 runs of that kind went over the limits there. `cd`, `tail` and similar commands around them are fine, anything else is not.
- **`hold_memory`** is how much of the memory that running jobs asked for but do not use is kept free for them, from just above 0 to 1. The default is 1, all of it. With `0.5`, half of it counts as room for the next job. More jobs then go at once, and more of them are stopped when several do need all they asked for: the guard below 1 GB stays.
- **`fill_gaps`** set to `false` stops runs from filling the gap in front of a run with `-alone` or `-must-finish` after its 30 minutes. It is on by default. Both the run and those that are going need a known time, from `-needs time=...` or from the longest of their last 5 runs, and rlock adds half to that of the run that passes. Runs that are over their time leave no gap, so the waiting run always gets its turn.
- **`must_finish_extra`** is the memory kept free on top of what a [run that must finish](#runs-that-must-finish) needs, such as `"3g"`. The default is `"2g"`.
- **`fair`** set to `true` lets agents take turns. A job counts from the moment it arrived, or from the last time its agent started one, whichever is later, and the lowest goes first. So an agent with ten jobs in the queue does not hold back one with a single job. The order of one agent's own jobs stays the same, and no job can be passed forever, because everything that arrives later counts from later. rlock knows the agent from `RLOCK_OWNER`, which you can set for any tool, or else from `PASEO_AGENT_ID`, `CLAUDE_CODE_SESSION_ID` or `CODEX_THREAD_ID`, and goes by project and worktree without them. While a job without this setting waits, for example of an older rlock, all go in order of arrival.
- **`quick_runs`** lets any other command skip the lock after this many successful runs, if every run so far took at most 10 seconds and 1 GB. Scripts always take the lock.

`rlock run -alone -- <command>` is for runs that measure time. It waits until nothing else runs, small runs included, and nothing starts before it ends. Runs behind it may pass it for 30 minutes, as it could not start then anyway. After that they wait for it, unless they fill a gap: a run that should end before the last of the running ones does may still go first. Use it while nothing else waits, because it can hold up all runs behind it.

## Runs that must finish

`rlock run -must-finish -- <command>` is for a run that cannot be stopped halfway, such as a long one that cannot resume. rlock never stops it for want of memory. In return it may wait longer:

- It starts when its expected memory and `must_finish_extra` are free, next to all that the running jobs asked for, whatever `hold_memory` says.
- While it runs, later jobs leave its full memory and the extra free. If free memory still falls below 1 GB, the other runs are stopped, the first one included.
- Runs behind it may pass it for 30 minutes while it waits. After that it goes first, and only runs that should end before the next running one does may still [fill the gap](#-several-runs-at-once-on-this-machine).

It always runs on this machine and always takes a turn. Give its memory with `-needs mem=...`, because the system itself may still end a program when a run needs far more than it said.

## Estimates

rlock learns from past runs of a command, but it cannot tell what a new script will do. It then assumes 3 GB and half the processor, and guesses from the text of the script whether it needs a port. The caller usually knows better:

```
rlock run -needs cores=4,mem=3g,time=10m,ports=none -- /tmp/check.sh
rlock run -needs cores=2,mem=4g,time=20m,ports=5020+5432 -- bash browser-tests.sh
```

Every part is optional, and a rough guess is fine. With `jobs` above 1:

- **`cores`** and **`mem`** count for scripts, and for other commands without past runs. Measured numbers win otherwise.
- **`time`** of at most 5 minutes lets a run pass one that waits for room, for up to 30 minutes. With `cores`, `mem` and no ports, a run within the limits of the [fast lane](fast-lane.md) (30 seconds, 4 cores, 3 GB) skips the lock. An estimate of a command that took over 2 minutes the last time does neither.
- **`ports`** is `none` or every fixed port the run uses, databases included. Runs that name different ports may go together, browser runs too. A run that does not say is kept apart from all others that use ports. On an EC2 worker that also goes for every run that mentions Docker. Saying it also has the effect of `share_worktrees`.
- **`writes=none`** says that the run changes no file in its worktree. Two such runs may go together in one worktree.

Afterwards rlock says what a script really used, as an estimate to copy, unless the one given was close. Nothing stops a run that uses more than it said, but the memory guard still applies. An estimate has no effect on the PC.

---

[🏠 rlock](../README.md) · [🛡️ Resource limits](resources.md) · [⚡ Fast lane](fast-lane.md)
