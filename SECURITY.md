# Security

## Report a problem

Please do not describe a security problem in a public issue. Open the **Security and quality** tab of this repository on GitHub and click **Report a vulnerability**. Only the maintainers can read what you send there.

Take out private data, such as keys, names of projects and folder paths, as you would in an issue. We look at reports when we can. Fixes go into the newest version only.

## What rlock does not protect against

- rlock runs commands as the user who started them. It does not separate them from each other.
- A folder that [`paths`](docs/paths.md) marks as read-only for jobs is read-only only inside a container, which mounts it that way. Today that is the dataset library in `/datasets`. A job that runs as a plain process is your user and can write every folder that you can. For such a job the setting is a convention.
- The hook's question before a paid start reads the command that an agent types. A script, an alias or another program can start a machine without it.
- Jobs on a second computer share one account and its caches. Only send code that you trust. An account that may use Docker has the rights of root.
- Jobs on an EC2 worker also share one account with Docker rights. Every new worker installs its tools fresh, in folders that the account cannot write. Most are checked against a checksum in this repository. Playwright, Chrome, Edge, Ubuntu packages and the packages that Copier needs are not.
- A later worker of `rlock ec2 up` reuses the browsers, packages and Docker data of the last one, until it starts without a snapshot, such as after you delete it. A job can change them, and through the Docker data leave something that runs as root on a later worker. A worker that you keep, and a RunPod volume, keep what jobs left on them.
- WSL does not keep a job on a Windows PC away from Windows. [The setup](provisioning/README.md) switches Windows drives and programs off inside Linux, but a job that is root there can probably switch them on again, with the rights of the logon task, which runs as administrator.
- On a [RunPod pod](docs/runpod.md) jobs run as root. A job can read the key that RunPod puts into the pod, and change the worker and what is kept on the volume.
- Source and build files that a job changed come back into your checkout. rlock prints their names. Look at them before you run them if you do not trust the job or the machine that ran it.
- The dashboard [asks for a login](docs/dashboard.md#sign-in). Other accounts on the machine, and other containers that reach its port, cannot read it or change anything without the key. These can still get in:
  - A program that runs as you. It can read the key in `dashboard.key`, as it can read your other files.
  - Whoever reads the traffic. The dashboard speaks plain HTTP, so the cookie and the key are only safe on `127.0.0.1` or behind a proxy of yours that adds TLS. Never open it to a network that you do not trust.
  - Whoever you give the link to. It is a key, not an invitation for one person.
- A browser sends a cookie to every server on the same host name, whatever the port. Another server on `127.0.0.1` that you open in the same browser is therefore sent the dashboard's cookie. The cookie alone loads the page without its data, and the page code of the extensions that are on, which also tells which ones are on. Every request for data or for a change needs a second value, which the browser keeps for the dashboard's own address and port. Such a server can replace the cookie, which signs you out.
- Whoever answers on the dashboard's port while the dashboard is not running gets both values from a browser that opens its address, and can ask for the link. Another account on the machine can do that. If the port may have been in other hands, run `rlock dashboard link -new`. The dashboard also listens on `[::1]` so that nobody else answers for `localhost` while it runs.
- With `"dashboard_login": false` there is no login: every program and account that reaches the port can read the dashboard and make the requests of an [extension](docs/extensions.md) that is on. With the catalog that means asking for a download, approving one and replacing a stored token.
- A third-party [extension](docs/extensions.md) is a program that runs as you, with your files, your keys and the network. rlock checks that nobody else can change its manifest and the files that the manifest names, and never what it does. On the dashboard its page runs in a frame that cannot reach the dashboard or other extensions; that does not keep data from the extension itself. A job can write into your config folder like any other program of yours, and so install one.
- The history, the logs and the page of `rlock draw` contain your commands. They are in files that only your user can read.
- rlock leaves out known secret files when it sends a project to another machine. It cannot find a secret inside another file, so add such files to `exclude` in [`remote.json`](docs/configuration.md#remotejson).
- A job can change what your rsync talks to on the other machine, so rlock refuses an rsync on your machine that has known flaws against that. It needs rsync 3.5.0 or later, 3.2.8 or later on Ubuntu, or macOS's openrsync.
