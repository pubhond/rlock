# Windows worker

Use a dedicated Ubuntu 24.04 WSL2 distribution on a trusted PC. The Windows setup account needs administrator access over SSH. The test account can control Docker and therefore has root-equivalent access inside the distribution. **Do not count on WSL to keep a job away from Windows.** Windows mounts and interop are off, but both are settings inside Linux: a job that is root there can probably mount a Windows drive or turn interop on again, with the rights of the logon task, which runs as administrator. Keep untrusted jobs off this machine.

An administrator step on Windows never takes a file that jobs can change on trust: copy scripts to Windows over the administrator's own access, or use [`send.sh`](#scripts-that-you-run-on-the-pc), which gives you a checksum to type along.

1. Run `ansible-playbook -i inventory.yml provisioning/windows.yml` to check Windows, virtualization, disks and SSH. The inventory group is `windows`. Set `ansible_shell_type` to the Windows OpenSSH default shell if it differs from cmd.
2. Run `import.ps1` on Windows over SSH with PowerShell. It imports the Ubuntu image into a new `rlock` distribution, in `D:\rlock` unless `-Root` names another folder. It gives that folder an access list for the user who runs it, SYSTEM and Administrators only, and stops when the folder or something in it belongs to another account. Check that this name and the destination directory are unused before the first run. On a PC that was set up before, run it once more to protect the folder that is there: stop the `rlock-runner` task, run `wsl --shutdown`, run the script (with `-Root` if the disk was [moved](#moving-the-distribution-to-another-drive)), and start the task again. It then downloads nothing.
3. Cross-compile the Linux binary on your own machine with `env -u GOBIN GOOS=linux GOARCH=amd64 CGO_ENABLED=0 go install github.com/pubhond/rlock@latest`. Go puts it in `$(go env GOPATH)/bin/linux_amd64/rlock`, or in `$(go env GOPATH)/bin` when your own machine runs Linux on amd64 too. Transfer the binary, a dedicated runner public key and the provisioning scripts over SSH. In the new distribution install the binary as `/usr/local/bin/rlock`, the public key as `/root/runner.pub`, `start.sh` as `/usr/local/sbin/start-rlock` and `console.py` as `/usr/local/sbin/rlock-console.py`. The logon window shows commands, queue events, test output and exit codes. SSH activity goes to `/var/log/rlock-ssh.log` in the distribution, because an SSH server that logs to the window stops accepting connections while the window is paused, for example when text in it is selected. Test output may include sensitive values. The console reads the existing per-job logs as the runner account and keeps no separate copy. Run `bash ubuntu.sh` as root in that distribution. It installs one exact version of Go and of Node, and takes them only with the SHA-256 that is in the script, from [go.dev/dl](https://go.dev/dl/) and the `SHASUMS256.txt` of [that Node release](https://nodejs.org/dist/v26.15.1/SHASUMS256.txt). Name more Ubuntu packages behind it if your projects need them. For browser suites run `bash browsers.sh` inside the dedicated distribution as root. This installs Chrome and Edge in the distribution and downloads the other browser builds into the test account. Record the printed Linux host fingerprint over the authenticated setup connection.
4. Terminate only the new distribution after provisioning to apply its WSL settings. Windows mounts and interop are disabled. Run `register.ps1 -ListenAddress PC_IP -ClientAddress MY_IP` on Windows with start.ps1 alongside it, both copied to Windows over the administrator's own access and not through the distribution. This registers a logon task for the current interactive user, which runs Linux without a window and opens a window that shows the jobs. Closing that window stops nothing, and it opens again at the next sign-in. The task exposes port 2222 only to `MY_IP`, the address of the machine that sends the jobs. Reserve both LAN addresses. The user must sign in after reboot.
5. Verify the forwarded SSH host fingerprint before pinning it. On your own machine, configure an SSH alias to use the dedicated runner key, port 2222, strict host checking and user `rlock`. Verify `rlock status`, Docker, a real remote test and cleanup before enabling any automatic routes. Remove temporary Windows setup access once provisioning is complete.

## Worker updates

rlock can use a Linux binary in the runner account when `user_binary` is on in `remote.json`. Upload the cross-compiled binary over SSH to `~/.local/bin/rlock.next`, verify the checksum, then rename it to `~/.local/bin/rlock`. Existing jobs continue running the previous executable.

The worker optionally reads `~/.config/rlock/worker.json` on the PC. Each project entry supplies environment variables for that project's jobs. Only put non-sensitive settings here. Checked-out code can choose its project name.

If the address of your own machine changes, the PC drops its connections. Run `Set-NetFirewallRule -Name rlock-runner, rlock-windows -RemoteAddress MY_IP` in an administrator PowerShell, and reserve the address in the router.

## Commands on Windows from your own machine

Linux cannot start Windows programs, and some work, such as compacting the Linux disk file, needs Linux to be off. `windows-ssh.ps1` sets up the SSH server of Windows for that. Only the address of your own machine can reach it, only with its own key, and passwords are refused. The key gives administrator rights on the PC, so keep it on your own machine.

Make the key, and send the script with its values to the PC:

```sh
ssh-keygen -t ed25519 -N '' -C rlock-windows -f ~/.ssh/rlock_windows_ed25519
bash provisioning/send.sh my-pc provisioning/windows-ssh.ps1 -ListenAddress PC_IP -ClientAddress MY_IP -PublicKey "'$(cat ~/.ssh/rlock_windows_ed25519.pub)'"
```

Then type the line that it prints, once, in an administrator PowerShell on the PC. It does not disturb running jobs.

The script stops when `C:\ProgramData\ssh` or a file in it belongs to another account, or when others can change it, because somebody may have put it there. Look at what is in it, run `Stop-Service sshd` if that service runs, move the folder away and type the line again.

The script leaves the Windows account name and the server's public key in `~/.cache/rlock/windows-ssh` on the PC. Use them for a `rlock-windows` entry in your own `~/.ssh/config`, with strict host checking.

To remove the access, run `Stop-Service sshd; Set-Service sshd -StartupType Disabled; Remove-NetFirewallRule -Name rlock-windows` in an administrator PowerShell.

`test-windows-ssh.ps1`, `test-import.ps1`, `test-start.ps1` and `test-send.ps1` test these scripts with stand-ins for the Windows commands, in any PowerShell 7. `test-ubuntu.sh` tests the downloads of `ubuntu.sh`.

## Scripts that you run on the PC

Jobs can change every file of the account `rlock`, so a file there is not safe to run as administrator. `send.sh` on your own machine puts a script in that account's home folder, as `w`, and prints one line to type on the PC. The line reads `w` once and runs it only when its SHA-256 starts with the 16 digits that your own machine computed.

## Startup script updates

`start.sh` and `console.py` belong to root on the PC, and `start.ps1` to the Windows administrator. Send them from your own machine, from the rlock checkout:

```sh
cd provisioning
bash send.sh my-pc update.ps1 -StartPs1 @start.ps1 -StartSh @start.sh -Console @console.py
```

Then type the line that it prints in an administrator PowerShell on the PC while no job is running. It installs the three files, closes the old window and opens a new one.

## Test databases

A database server that stays up between jobs must not be created from a job folder: rlock removes the folder, and the container then fails to start after a restart. Copy its compose file to a folder of its own on the PC, such as `~/.config/rlock/my-stack`, and run it from there. Name the containers under `RLOCK_CLEANUP_KEEP`.

```sh
docker compose -p example -f compose.yaml up -d --wait postgres
docker update --restart unless-stopped example-postgres-1
```

A run next to the first one of the same project needs a database server of its own, set in a `<project>:second` section of `worker.json`. A database of its own on the same server is not enough, because roles, the connection limit and `pg_stat_activity` belong to the whole server.

## Moving the distribution to another drive

`import.ps1` creates the distribution in `D:\rlock\ubuntu`, or under the folder given with `-Root`. Databases are much faster on an SSD. To move it with a WSL version that has no `--import-in-place`:

1. Stop the `rlock-runner` task and run `wsl --shutdown`.
2. Make the new folder, give it the same access list, and copy `ext4.vhdx` into it: `icacls F:\rlock /inheritance:r /grant:r "${env:USERNAME}:(OI)(CI)F" "*S-1-5-18:(OI)(CI)F" "*S-1-5-32-544:(OI)(CI)F"`.
3. Under `HKCU:\Software\Microsoft\Windows\CurrentVersion\Lxss`, find the key whose `DistributionName` is `rlock` and set its `BasePath` to the new folder.
4. Start the task and check a real job before deleting the old copy.

## Processor limit

`worker.json` sets variables for each project's jobs. Settings under `*` apply to every project. `RLOCK_CPUS` lists the processor threads a job may use, in `taskset` form. `0-7` uses all 8 threads.

`RLOCK_HOT_CPUS` lists the threads a running job drops to when the processor reaches 90 °C. It goes back to `RLOCK_CPUS` below 80 °C. `start.ps1` reads the temperature from Windows every 10 seconds and passes it to `rlock temperature` in the distribution, because Linux cannot see it. Without a reading from the last minute, a job keeps the threads it has. Some PCs report no temperature, or one that never changes. The logon window says so when there is none.

Databases in Docker are not limited.

## Free space on the Windows drive

Linux sees the size of its own disk, not how full the Windows drive below it is. When that drive fills up, Linux can no longer write and every job fails. `start.ps1` passes the free space of the drive that holds the distribution to `rlock temperature` every 10 seconds. Below 5 GB the PC takes no new jobs: runs that may use either machine run on the one that sends them, and `-target pc` stops with exit code 125. Without a reading from the last minute, the PC takes jobs as usual.

Deleting files inside Linux does not shrink `ext4.vhdx`. New files reuse the space, but Windows only gets it back when the file is compacted while Linux is stopped.

## Logs

`start.sh` checks the logs every hour with `logrotate`. The Docker and SSH logs in `/var/log` start a new file every day, or at 20 MB, and 7 old ones are kept as `.gz`. Logs of containers start a new file at 50 MB, with 2 old ones kept. rlock deletes its own run history after 30 days.

## Memory limit

`RLOCK_JOBS` is how many jobs may run at once. With `3`, up to two more jobs start next to the first one, each when as much of the processor is idle as the job usually needs, half of it at most, and there is enough memory for all of them. Jobs of the same project only do so under the conditions in the [resource guide](../docs/resources.md).

`RLOCK_MEMORY_GB` in `worker.json` is the most memory one job may use, counting all its processes. rlock stops a job that goes over it, and the job fails with exit code `137`. `12` suits a PC with 19 GB for WSL. Containers a job starts are not counted. Without this setting there is no limit.

## Command-line tools

Jobs use the tools in `~/.local/share/rlock/bin` on the PC. Install the versions your own machine uses, for example `GOBIN=~/.local/share/rlock/bin go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@v2.16.0`, together with any other tool your projects call.

## Dependency caches and browser reports

What belongs to your own projects goes into `provisioning/local/`, which Git ignores. All of it is optional:

| File | Meaning |
|---|---|
| `local/worker.json` | Settings per project, merged into the worker's. Start from [examples/worker.json](examples/worker.json) |
| `local/*.compose.yaml` | Compose files put in `~/.config/rlock/`, for a project's `COMPOSE` setting to name. [examples/go-cache.compose.yaml](examples/go-cache.compose.yaml) shares the Go caches |
| `local/volumes` | External Docker volumes to create, one name per line |

From the rlock checkout on the machine that sends jobs, install or update the worker tools using the runner's SSH alias. This requires the Ubuntu setup above and a running Docker daemon.

```sh
ssh my-pc 'mkdir -p ~/.local/share/rlock/provisioning'
scp -r provisioning/{install-caches.sh,npm,npx,git,test-npm-cache.sh,test-reports.sh,local} my-pc:.local/share/rlock/provisioning/
ssh my-pc 'cd ~/.local/share/rlock/provisioning && bash test-npm-cache.sh && bash test-reports.sh && bash install-caches.sh'
```

For a project with `RLOCK_NPM_PROJECT` set, the worker puts a wrapper ahead of npm on PATH (add `~/.local/share/rlock/bin` to that project's `PATH`). It handles fresh `npm ci --no-audit` installs with optional `--no-fund` and `--prefer-offline`. The key includes the lockfile, root and workspace manifests, Node and npm versions, platform and install environment. Each hit extracts a private copy of `node_modules` with its relative workspace links. The wrapper logs hits and misses to stderr.

Dry runs, existing installs, custom configurations, unsupported workspace layouts, local file dependencies and install hooks run through npm directly. Only successful installs populate the cache. A broken archive triggers a new install. The worker keeps the four most recent archives per project in `~/.cache/rlock/npm-v1/<project>`. To invalidate one project's cache, remove its archives while the runner is idle. To reset the Docker caches, remove the external volumes while idle and rerun the installer before starting the next job.

### Playwright

`PLAYWRIGHT_WORKERS` sets how many Playwright workers a project's jobs use. An explicit `--workers` flag still takes precedence.

Update both rlock binaries for Git metadata. The submitting machine reads the current worktree's branch and abbreviated HEAD before copying the snapshot. The worker sets `RLOCK_BRANCH`, `RLOCK_COMMIT` and `RLOCK_SOURCE`. In snapshots without a repository the Git wrapper answers the reporter's `git rev-parse --abbrev-ref HEAD` and `git rev-parse --short HEAD` queries. Other commands use system Git. The commit identifies the base revision and the snapshot may include uncommitted changes.

With `RLOCK_MONOCART_PROJECT` set, `npx playwright test` restores Monocart history for the selected browser. The worker stores up to 365 nonempty runs from the past year in `~/.cache/rlock/monocart/<project>/<browser>.json`. Full and targeted runs across worktrees contribute to the same browser history. Only timestamps, durations and numeric counts persist there. A new browser starts with no previous trend data. Reports from failed tests count, and an early abort that produces no new report discards the temporary history input.
