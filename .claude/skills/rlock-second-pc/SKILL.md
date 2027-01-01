---
name: rlock-second-pc
description: Use when someone wants rlock to run heavy commands on a second computer over SSH, such as a Linux PC, a server or a Windows PC with WSL2, or when rlock says that the PC is not reachable, is out of date or could not get a job.
---

# Run heavy commands on a second computer

rlock calls the second computer "the PC", also when it is a server. It copies the project there over SSH, runs the command, and brings back the output and the changed files. rlock has to work on this machine first: see the skill `rlock-setup`.

## Ask first

- Does the PC run Linux or Windows, and who else uses it?
- Which projects may be copied to it, and which files in them must stay here?

Tell the user that every job can do what its account on the PC can do, and that an account which may use Docker can do everything there. So only code that they trust belongs on it.

These steps are for the user, in their own terminal. Give them the command and wait:

- typing a password, a passphrase or a key. None of these belongs in the chat
- comparing the fingerprint of the PC on the first connection
- everything in an administrator PowerShell

## 1. Reach it over SSH

The PC needs an alias in `~/.ssh/config`, here `my-pc`, with a key of its own. Done when this prints `ok`:

```sh
ssh -o BatchMode=yes -o StrictHostKeyChecking=yes my-pc echo ok
```

## 2. Prepare it

- **Linux:** follow [Prepare a Linux PC](../../../docs/pc.md#prepare-a-linux-pc).
- **Windows:** follow steps 1 to 5 of [Windows worker](../../../provisioning/README.md). They make a separate Ubuntu in WSL2. The script `provisioning/ubuntu.sh` is only for that Ubuntu: it lets nobody but the account `rlock` sign in over SSH, and would lock the others out of a normal Linux computer.

Done when `ssh my-pc .local/bin/rlock status` prints the queue of the PC, such as `no resources in use yet`. Leave out `.local/bin/` if rlock is in `/usr/local/bin`.

## 3. Choose the projects

Write `~/.config/rlock/remote.json` as in [Enable a checkout](../../../docs/pc.md#enable-a-checkout), and show it to the user before you save it.

- `user_binary` is `true` if rlock is in `~/.local/bin` on the PC.
- `exclude` names the files that must stay here. Files that Git ignores and known secret files, such as `.env`, stay here anyway.

## 4. Check it with real commands

In a listed project:

```sh
rlock status -pc
rlock run -target pc -- hostname
rlock run -target pc -- ls -A
```

Then run its test command with `rlock run -target pc -- …`. Done when `hostname` is that of the PC, `ls` shows no file that must stay here, and the tests pass there.

Tests that pass here and fail there need something that the PC lacks. Install the tool on the PC. Or keep the command here, with a pattern under `local` in `remote.json`: for a service on `localhost`, or a program for this system only.

## 5. Tell the user what changes

- Commands of these projects now go to the PC first. They run here when it is off or busy, and `-target here` keeps one here.
- Both computers need the same version of rlock, so update both: `go install github.com/pubhond/rlock@latest` here, and then put the program on the PC again as in [Prepare a Linux PC](../../../docs/pc.md#prepare-a-linux-pc) or [Worker updates](../../../provisioning/README.md#worker-updates).

## When it does not work

`rlock status -pc` and `rlock run` pass on what SSH says.

| Message | What to do |
|---|---|
| `Host key verification failed` | The user connects once by hand and compares the fingerprint |
| `Permission denied` | The public key is not in `~/.ssh/authorized_keys` of that account, or its passphrase is not in the SSH agent |
| `timed out`, `No route to host` | The PC is off, asleep, or has a new address. Commands run here meanwhile |
| `rlock: No such file`, `rlock: command not found` | rlock is in the other place: see `user_binary` |
| `is out of date` | Put the same version on both computers, as in step 5 |
| `flock` or `rsync` not found | Install it on the PC |
