# 📊 Monitor jobs

Run `rlock dashboard` and open the link that it prints. The link [signs the browser in](#sign-in); after that [the local dashboard](http://127.0.0.1:7373) opens by itself. On macOS you can keep it running at login.

```
rlock service install
rlock service status
rlock service uninstall
```

To open it as `http://r.lock:7373`, add the name to `/etc/hosts` once:

```
echo '127.0.0.1 r.lock' | sudo tee -a /etc/hosts
```

The dashboard accepts the `r.lock` host name and prints that URL once it resolves. The first time, type `r.lock:7373/` or `http://r.lock:7373`: `.lock` is not a public domain ending, so browsers otherwise treat it as a search.

Logs go to `~/.local/state/rlock/dashboard.log`. After installing a new rlock build, run `rlock service install` again to restart the dashboard on it.

## Sign in

The dashboard shows your commands and folders, and with the [catalog](catalog.md) it can start downloads and store a token. So a browser has to sign in once:

```
rlock dashboard link
```

prints a link such as `http://127.0.0.1:7373/login#key=...`. Open it in the browser. The browser then stays signed in, also when the dashboard or the machine restarts, for 400 days.

- **In a terminal**, `rlock dashboard` prints the same link when it starts. When its output is not a terminal (the service on macOS, a container, a pipe), it only prints which command to run, so that the key is in no log. A container that is started with a terminal (`docker run -t`, `tty: true`) or a recorded terminal does get the link into its log: start the dashboard without one there, or replace the key afterwards.
- **In a container**, run the command inside it: `docker exec <container> rlock dashboard link`. Give `-addr` the address that your browser uses if it is another one, such as `-addr 127.0.0.1:8080` for a published port. Behind a proxy with a name from `dashboard_hosts`, keep everything from `/login#key=` on and put your address before it. The page of the login also takes a pasted link or key.
- **A new key**: `rlock dashboard link -new` replaces it. Every browser is signed out at once, without a restart, and the new link signs one in again. Do this when the link went somewhere it should not.
- **After an update** from a version without the login, opening the dashboard leads to the page of the login, which names this command. A page that was left open from before shows the same sentence as an error until it is loaded again.

How it works:

- The key is 32 random bytes in `dashboard.key` beside `config.json`, readable by you only. rlock refuses a key file that others can read.
- The key stands after the `#` of the link. A browser sends that part to no server and puts it in no `Referer`, and the page of the login takes it out of the address bar at once and replaces the entry in the history. Tried in headless Chromium: going back does not show the key. What a desktop browser keeps in its own history was not tried. It is sent once, in the body of a request, and the dashboard writes no log of requests.
- The browser gets two values that are made from the key, and not the key itself: a cookie that scripts cannot read (`HttpOnly`, `SameSite=Strict`, named after the port, such as `rlock_7373`), and a second value that the page keeps for this address and port and sends with every request. Reading data and changing anything needs both. The cookie alone loads only the page without data and the page code of extensions. No other page can show the dashboard in a frame.
- The checks from before stay on top: only local host names, no request from another website, and the header of the page for extensions.

The reasons are in the [design](design/login.md). What the login does not do is in [SECURITY.md](../SECURITY.md): a program that runs as you can read the key, and plain HTTP protects nothing on a network.

`"dashboard_login": false` in the global `config.json` switches the login off, for a dashboard behind a login of your own. rlock says so when the dashboard starts. A project's `.rlock.json` cannot switch it off.

Nothing else reads the dashboard's address: the commands of rlock and `rlock mcp` read the files directly. A script of your own that asks `/api/...` has to send the cookie and the header `X-Rlock-Page` of a signed-in browser, or better use `rlock status -json` and the other commands.

## Choose a view

`rlock dashboard` serves a local page (loopback only. Other `Host` headers are refused, apart from names listed in `dashboard_hosts` in `config.json`, for a proxy of your own. The page [asks for a login](#sign-in) but speaks plain HTTP, so never open it to a public network) with these views:

- **Now**: what runs and waits on each machine, and whether something needs a look. A drawing of the last 3 hours shows each job as a band while it ran, and below them the number of jobs that waited. Open a job for its command, folder, usual run time, the jobs it waits behind and why it takes the lock. Fold a machine with the arrows in its heading to give the others its width. The strip that stays shows its state and job counts, and a click opens it again. The browser remembers this. A machine that cannot be reached and has no jobs starts folded.
- **Jobs**: every job of the last 30 days, 20 to a page, with search, filters and sorting. Pick a day to see what ended on it. A finished job also shows which jobs it waited behind and, when a job on the PC did not pass, where its output was saved.
- **Waiting**: how long jobs wait, whose jobs they waited behind, how many jobs ran meanwhile, how long the other machine had nothing to do at those times, which single jobs held up the most, and which quick jobs waited long.
- **Commands**: every kind of command per project and machine (runs, median and slowest 5% run time, lock time, average wait, CPU cores, peak memory, failures), or every test, build and lint step, such as `go test [integration]` or `vitest [browser]`. Open a command for the duration and memory of each run and for its command lines.
- **Machines**: busy hours, totals per machine, the locks and their queues, lock time per day by project (by command within one project), and pairwise comparisons of matching commands on the configured machines.
- **Datasets**, only with datasets switched on and a [dataset library](downloads.md#dataset-library): every dataset with its state, licence, sources and size, what other job folders use, and the free space on that disk. The PC measures this at most once a minute.

With private EC2 configuration, Now and Machines also show the worker while it is stopped or unreachable. Opening the dashboard never starts it. The run history and the graphs update every 5 seconds while the page is visible. EC2 is asked as often, but a check takes about 6 seconds, so its numbers are about 10 seconds old. Expand a live batch to inspect its parts. Gremlins progress counts only running parts that have reported a total. The bars show CPU and RAM usage and the ticks show reservations. Estimated compute cost uses uptime since boot and the configured hourly rate. Storage is billed separately.

The dashboard keeps 30 days of observed EC2 results under the local history directory, separate from scheduling data. Results that finish while the dashboard is closed appear the next time it observes the running worker. EC2 is excluded from idle capacity comparisons for automatic routing. Per-job CPU and peak memory measurements are unavailable for EC2.

The page refreshes itself and keeps your place, your filters and the jobs you opened. The view, filters, page and opened job are kept in the URL. The page is made for a desktop window of about half a screen (700 px) and wider.

Lists show a command without the set-up it starts with, such as `set -u`, `cd` to a full path or environment variables, and mark that with "…". An opened job shows the whole command.

The last 7 and 30 days are whole days and include today, so the days in a chart add up to the totals. The last 24 hours are the current hour and the 23 before it.

## Reading mutation progress

A running part can still be compiling or checking the unmodified code. **Mapping tests** means Gremlins is finding out which tests cover each line. This can take several minutes before the first mutation starts. **Preparing tests** means Gremlins has reported a planned total but no active mutation or result yet. **Testing** means a mutation is in flight. Open a batch and then a part for its counts and last output time. Completed parts leave the live progress denominator. A Spot restart can reset unfinished parts to zero.

## Why can jobs wait with spare slots?

Slots cap the number of concurrent jobs. Each part also needs enough unreserved CPU and RAM, enough currently available RAM and any named resource it requests. The system keeps the larger of 1 GiB or one sixteenth of RAM in reserve. The dashboard shows the limiting resource when all waiting jobs exceed the available budget.

For example, 15 jobs can occupy 30 of 32 cores and leave only 63 MiB in the scheduling budget. A job asking for 3 GiB waits even if actual RAM use is low. Raising the slot count alone cannot admit it.

## Alerts

Now calls attention to these conditions.

- a machine does not answer, or the history cannot be read,
- jobs wait while nothing has run on that machine for 30 seconds, or while the record of the running job cannot be read,
- a job has waited at least 5 minutes, and longer than 19 in 20 jobs on its machine,
- a job runs at least 5 minutes, twice as long as usual, and longer than all of its earlier runs, or
- a job gave up waiting in the last hour.

A command with fewer than 3 earlier runs is compared with every job on its machine: at least 5 minutes, and longer than 19 in 20 while others wait, or longer than any on record. The limits are rounded up to whole minutes. Other waits of 5 minutes, and other jobs that run longer than usual, are named without a warning. A failed check is a result, so it does not count as something wrong. "What is checked" on the page shows these rules with their current limits.

## Read the charts

**Whose jobs were they waiting behind?** divides each moment of waiting equally among the jobs that ran on that machine at that moment. Time in which no recorded job ran is listed apart: the machine may have been short of memory, or the job that held the lock was cut off before it was recorded.

**How many jobs ran while others waited?** also says for how long the other machine had nothing to do meanwhile: no job held its lock or waited for it. Not all of that time could have been used. Some jobs can only run on one machine, and rlock does not record when the PC could not be reached.

**Busy hours** has one row per date, for every day in the history, whatever range is chosen. Each cell shows how many jobs ran, or waited, at once on average in that hour. A run counts in the hours in which it ran: a run from 23:30 to 00:30 counts half an hour on each date. The totals add up all jobs, so a day can hold more than 24 hours. Open a day for its drawing per machine and a link to its jobs. The typical week next to it is an average. It covers full days only, says which dates it uses, and appears once the history holds two of every weekday.

**Same command across machines** pairs successful runs by project, worktree-relative directory, resource and full command. It shows the median run time, wait, both together or peak memory on each machine, with the number of runs and the difference. Each pair has its own scale. The range, project and lock filters apply. The machine filter leaves both sides visible for comparison. Transfer time is excluded. Command matches can still differ in source revision, cache state and concurrent load.

When the command runs a shell script (`bash /tmp/gate.sh`, `./run.sh`), rlock reads the script as it starts and records the steps inside it, so the dashboard groups scripts by what they run instead of by their file name, which agents change on every run. Build tags and vitest or playwright projects are kept; test names, file lists, redirects and pipes are not. Steps inside a script are not timed separately, and scripts never use the fast lane because their contents change from run to run.

The "Lock" column under Commands shows whether rlock lets those commands skip the lock (see the [fast lane](fast-lane.md)). The reason shows on hover and in the opened command. When the command lines in a row differ, it counts each outcome, such as "2 skip, 3 learning, 1 locked". Learning commands take the lock.

## How measurements work

Each local or PC run appends one JSON line to `~/.local/state/rlock/history/YYYY-MM-DD.jsonl`, including runs that gave up or were interrupted while queued. For runs on this machine with `jobs` above 1 it also holds what the caller expected (`said_ms`, `said_mem_bytes`, `said_cores`), and `waited_for` says how long it waited for what: its own `worktree`, `ports`, `memory`, `cores`, `threads`, free `places`, the `order` of the queue, or a run with `-alone` (`alone`) or `-must-finish` (`must_finish`). Day files older than 30 days are deleted when a new day starts. Nested runs (`RLOCK_HELD`) are not recorded twice.

What is measured, per run:

- **Wait** and **run** time (wall clock).
- **CPU**: user and system time from the OS when the command exits. This covers every descendant process that was waited for (test workers, browsers, `make` sub-shells). When the total seen while sampling is larger, that is recorded instead: macOS forgets what a shell has counted when the shell replaces itself with its last command, as in `bash -c 'go test ./...; tail x.log'`. The dashboard shows it as average cores in use (CPU time / run time).
- **Peak memory**: the process tree is sampled four times a second and the RSS of all processes in it is added up. On macOS the kernel is asked directly (about 0.5 ms per sample), because sandboxes such as Codex's refuse to run `ps`. The OS figure alone reports only the largest single process, so three 300 MB workers would show as 300 MB instead of 900 MB. The larger of the two is recorded. RSS counts shared pages once per process, so this overstates a little for browsers.
- **Result**: passed, failed, or `unknown` when the command exits with 0 but would also do so after a failed check. That is the case when a test, build or lint step is piped (`go test ./... | tail`), followed by something else (`; echo "exit=$?"`) or ignored (`|| true`), in the command itself or in a shell script it runs. `set -e`, `pipefail` and `exit $code` are understood. Unknown runs are left out of the failure rate.
- Not measured: work done inside Docker Desktop's VM (`docker compose up`, testcontainers), and processes that detach from the tree before the first sample.

---

[🏠 rlock](../README.md) · [⌨️ Commands](commands.md) · [🔁 Spot recovery](../provisioning/ec2/recovery.md)
