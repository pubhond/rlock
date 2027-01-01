# ⚡ Fast lane

Agents tend to wrap everything. `rlock run` runs a command straight away, alongside the lock holder, in two cases.

## Named tests and files

The following checks can skip the lock from the first run.

- `vitest` with test files or folders at least three levels deep (`src/lib/a.test.ts`, `src/lib/welcome`), or `go test` on named packages without `...`;
- `eslint` or `prettier --check` with files or folders at least three levels deep, or `golangci-lint run` or `go vet` on named packages or folders (`./internal/store/...`, but not `./...`). Options that change files, write reports or share a cache, such as `--fix`, keep the lock;
- nothing else in the command builds, checks the whole project or runs a full suite, and it is not a script, loop, benchmark or fuzz run.

They go back to the lock when that test type (such as `vitest [browser]`) proves heavy in the project: more than half of its last 20 finished runs, with at least 5 measured, went over a limit below. Failed runs count too.

A package or test file whose last run took over 2 minutes also takes the lock, whatever else is on the command line. Once a run of it finishes faster than that, it may skip the lock again.

## Commands with a history of light runs

Any other command, such as a small project's full suite, needs at least 5 successful runs of the same command line in the same project. Runs with an `unknown` result do not count as successful. Over the last 20, all the limits must hold. The same check comes first for named tests, so one slow test file takes the lock even when the rest of its type is light.

The limits are 30 s (slowest 5%), 4 CPU cores on average and 3 GB peak memory. One slower run of up to 2 minutes does not count, however few runs there are. [`fast_lane_limits`](#global-and-project-settings) changes them.

Commands matching an `exclusive` pattern always take the lock, because CPU and memory history cannot tell whether a command binds a port. Built in: `e2e`, `playwright`, `cypress`, `docker`, `compose`, `integration`, `up`, `dev`, `serve`. Scripts always take it too. A command that only checks named files skips this rule, because it reads the code and never runs it: `golangci-lint run --build-tags=integration ./internal/store` is fine.

`golangci-lint` refuses to start next to another copy that uses the same temp folder, so a run outside the lock gets a temp folder of its own.

The exception is a wrapper listed under `isolated`: a script that gives the command it runs a database, ports or other resources of its own. Named tests behind it, such as `scripts/with-db.sh go test -tags=integration -run TestX ./internal/store`, count as named tests and skip the `exclusive` check. `go test` needs `-run` here, because a whole integration package can take minutes.

Runs outside the lock share a budget of half the machine's cores and a third of its memory. Each counts for what its history shows (for named tests and checks, the level that three quarters of runs stay under), or 2 cores and 2 GB until there are 5 runs. A run larger than the whole budget may use all of it, so it skips the lock only when nothing else is running outside it. When a run does not fit, it queues normally. These runs are still measured, so a command that grows heavier goes back to taking the lock by itself. `rlock status` and the dashboard list them while in progress, and history marks them as `no lock`.

## Global and project settings

```json
{
  "exclusive": ["smoke", "--port"],
  "isolated": ["(\\S*/)?scripts/with-db\\.sh"],
  "fast_lane_limits": {"seconds": 60, "cores": 8, "memory_gb": 6}
}
```

`exclusive` adds patterns (regexes searched anywhere in the command). `isolated` adds wrappers (regexes matched at the start of a command, up to the command they wrap). `fast_lane_limits` sets how long, how busy and how large a small command may be, for a machine that is larger or smaller than most. A single slow run may take four times as long as `seconds`. `"fast_lane": false` turns the feature off; a later layer can turn it back on.

---

[🏠 rlock](../README.md) · [📁 Project settings](projects.md) · [🛡️ Resource limits](resources.md)
