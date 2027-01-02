# Extensions: add a feature without changing rlock

An extension adds a command, tools for `rlock mcp`, settings, help, background work, and a page or a panel on the dashboard. One that is off costs nothing: it is not loaded, not in the help and not on the dashboard.

There are two kinds, with one contract:

- **Bundled** extensions come inside rlock. The [catalog](catalog.md) is one.
- **Third-party** extensions are a folder with a program that you put beside your `config.json`.

```
rlock extensions
```

lists both, says which are on, and why one was left out.

## Switch one on

Only in the global `config.json`, under its name:

```json
{"extensions": {"catalog": true, "hello": {"on": true, "greeting": "Good morning"}}}
```

`true` switches it on. The long form also carries the extension's own settings. Nothing in a project folder can add, switch on or configure an extension: `extensions` in `.rlock.json` is ignored.

rlock never downloads or updates an extension. You put the folder there, and you replace it.

## Install a third-party one

Copy its folder to `extensions/<name>` beside the global `config.json` (usually `~/.config/rlock/extensions/<name>`), read what it does, and switch it on by name. [examples/extensions/hello](../examples/extensions/hello) is a small one to start from:

```
cp -r examples/extensions/hello ~/.config/rlock/extensions/
```

**A third-party extension is a program that runs as you**, with your files, your keys and the network. rlock does not sandbox it. Install one as you would install a shell script.

rlock refuses an extension when someone else could change its manifest or a file that the manifest names: they and every folder from `extensions` down to them must be yours (or root's) and not writable by group or others, and none of them may be a link. rlock does not look at other files in the folder, so keep those closed to others yourself. This guards against a careless install, not against the extension.

## Write one

### The manifest

`extension.json` says everything rlock needs to know without starting the program:

```json
{
  "name": "hello",
  "api": 1,
  "version": "0.1.0",
  "about": "Greets, as an example of an extension",
  "run": "hello.sh",
  "commands": [{"name": "hello", "group": "Examples", "short": "greet someone",
                "usage": ["hello [-json] [name]"],
                "examples": [{"command": "hello rlock", "does": "greet rlock"}]}],
  "tools": [{"name": "hello_say", "description": "Greets a name. Returns the greeting.",
             "input": {"type": "object", "properties": {"name": {"type": "string"}}},
             "idempotent": true}],
  "settings": [{"name": "greeting", "about": "the word before the name"}],
  "background": {"args": ["5"]},
  "dashboard": {"views": [{"id": "hello", "label": "Hello"}],
                "panels": [{"id": "last", "on": "now", "title": "Last greeting"}],
                "script": "ui.js", "style": "ui.css"}
}
```

- `name` is the folder's name: small letters, digits and dashes.
- `api` is the number of the contract, `1` now. rlock refuses a higher one and says that it needs a newer rlock.
- `run` is the program, inside the folder.
- A command or a tool may not have the name of one that rlock or another extension has. Such an extension is left out, and `rlock extensions` says why.
- A tool says whether it is `read_only`, `destructive`, `idempotent` or `open_world`, so that an agent's program can ask before it calls one. `destructive` and `open_world` count as yes until the manifest says `false`.
- Texts have no control characters, and no name is there twice.
- A field that rlock does not know is an error, so a typing mistake does not pass in silence.

`rlock help`, `rlock hello -h` and the list of tools come from the manifest. The program is not started for them.

### The four calls

rlock starts the program once for each call and stops it at the limit. The first word says which call it is.

| Call | Started as | In | Out | Limit |
|---|---|---|---|---|
| A command | `<run> command hello [args]` | the terminal | the terminal; its exit code is rlock's | none |
| A tool | `<run> tool hello_say` | the arguments as JSON on standard input | JSON on standard output | 5 minutes, 1 MB |
| A request of its page | `<run> http` | `{"method", "path", "query", "body"}` on standard input | `{"status", "body"}` or `{"status", "error"}` | 10 seconds, 1 MB |
| Background work | `<run> background [args]` | | | runs while the dashboard does |

- A tool or request that fails exits with another code than 0. What it wrote to standard error (the first 2 KB) is the message.
- Background work is started by `rlock dashboard` and stopped with it. When its settings, the manifest or the program change, it is stopped and started anew within half a minute. When it ends by itself it is started again, each time later, and not more than 5 times an hour.
- When a call ends, rlock stops what the program left running in its process group. Do not leave work behind a call; use background work for that.
- At most 4 requests of one extension's page run at once. More get the answer 429.
- A command runs in the folder where `rlock` was called. The other calls run in the state folder.
- No call holds the lock. A program that wants a turn runs `"$RLOCK_BIN" run -- ...` like anyone else.

The program gets `RLOCK_EXT_API`, `RLOCK_EXT_NAME`, `RLOCK_EXT_DIR`, `RLOCK_EXT_STATE`, `RLOCK_EXT_SETTINGS` and `RLOCK_BIN`, see [configuration](configuration.md#rlock-sets-these-for-the-program-of-an-extension). To ask rlock for something it runs `"$RLOCK_BIN"` with `-json`: the commands of rlock are the interface, and there is no other.

### The page

The `script` of a third-party extension runs in a frame that rlock makes. The frame holds an element `rlock.root` to fill, your `style`, and the colours of the dashboard as CSS variables (`--ink`, `--sheet`, `--muted`, `--rule` and the others).

```js
const line = document.createElement("p");
rlock.root.append(line);
const show = async () => (line.textContent = (await rlock.get("last")).last);
rlock.onRefresh(show);
show();
```

| | |
|---|---|
| `rlock.get(path)` | a GET request to the `http` call of this extension; gives the `body` |
| `rlock.post(path, body)` | the same with POST and a JSON body |
| `rlock.onRefresh(f)` | calls `f` every few seconds while the dashboard is in view |
| `rlock.kind`, `rlock.id` | `"view"` or `"panel"`, and which one |

What the frame can and cannot do:

- It cannot fetch anything, load a script, a style or a picture by address, send a form or open a window. Everything is in the one script and the one style; pictures are `data:` addresses.
- It cannot see the dashboard around it or another extension, and it cannot make requests of rlock itself. `rlock.get` and `rlock.post` reach the `http` call of its own extension only.
- The script is put into the frame's document. rlock writes `</` in it as `<\/`, which means the same inside a string; do not use it anywhere else.
- The settings are not in the frame, because they may hold a key. Let the `http` call give the page what it needs of them.
- **A GET must not change anything.** Use POST for that. rlock refuses requests that a browser sends from another website, and a GET that only reads is harmless even if one got through.
- The requests of your page need the [login of the dashboard](dashboard.md#sign-in), like all others; rlock checks that before it starts your program. A program that runs as the same user can still get in, and so can everyone when the login is switched off. So the `http` call must not hand out a secret, and must check what it is sent. A path is words of letters, digits, `_` and `-` with `/` between them; rlock refuses anything else.

The frame protects the dashboard and other extensions from the page of an extension. It does not keep anything from the extension's author: the program behind it has the network.

## What a broken one can do

A manifest that is wrong, or a program that is missing, leaves that one extension out, with one line on standard error. A call that hangs is stopped at its limit together with its process group, and is one failed call. None of them holds the lock, so a waiting or running job is not affected, and the dashboard goes on.

The reasons for all of this are in the [design](design/extensions.md).

---

[🏠 rlock](../README.md) · [🧩 Optional parts](optional-parts.md) · [⚙️ Configuration](configuration.md) · [⌨️ Commands](commands.md)
