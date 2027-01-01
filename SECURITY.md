# Security

## Report a problem

Please do not describe a security problem in a public issue. Open the **Security and quality** tab of this repository on GitHub and click **Report a vulnerability**. Only the maintainers can read what you send there.

Take out private data, such as keys, names of projects and folder paths, as you would in an issue. We look at reports when we can. Fixes go into the newest version only.

## What rlock does not protect against

- rlock runs commands as the user who started them. It does not separate them from each other.
- Jobs on a second computer share one account and its caches. Only send code that you trust. An account that may use Docker has the rights of root.
- WSL does not keep a job on a Windows PC away from Windows. [The setup](provisioning/README.md) switches Windows drives and programs off inside Linux, but a job that is root there can probably switch them on again, with the rights of the logon task, which runs as administrator.
- On a [RunPod pod](docs/runpod.md) jobs run as root. A job can read the key that RunPod puts into the pod, and change the worker and what is kept on the volume.
- Source and build files that a job changed come back into your checkout. rlock prints their names. Look at them before you run them if you do not trust the job or the machine that ran it.
- The dashboard has no login. It listens on `127.0.0.1` and answers only to local names, unless you change that. Never open it to a network that you do not trust.
- The history, the logs and the page of `rlock draw` contain your commands. They are in files that only your user can read.
- rlock leaves out known secret files when it sends a project to another machine. It cannot find a secret inside another file, so add such files to `exclude` in [`remote.json`](docs/configuration.md#remotejson).
