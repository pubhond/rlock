# Design: the login of the dashboard

The dashboard began as a page that only reads. With extensions it can change things: the catalog starts downloads, approves them and stores a token. It listens on `127.0.0.1`, which every account on the machine reaches, and in a container often on an address that other containers reach. So it needs a login.

What it has to do:

- Other accounts and other containers cannot read the dashboard or change anything.
- The user signs in with one click and stays signed in.
- It holds where nobody sees the terminal: a service, a container, a proxy.
- Nothing is reachable without it, except what signing in needs.

What it cannot do, and does not claim: keep out a program that runs as the same user. Such a program reads the user's files, and the key is one of them.

## What was chosen

**One key for one dashboard.** 32 random bytes in `dashboard.key` beside the global `config.json`, mode `0600`. It is beside the config and not in the state folder, because the state folder is the one that may be shared, such as between containers that use one queue. A key file that others can read is refused, as SSH does with a private key.

**A link signs in.** `rlock dashboard link` prints `http://127.0.0.1:7373/login#key=...`. The key is after the `#`: a browser sends that part to no server, so it is in no log of a proxy and in no `Referer`. The page of the login takes it out of the address bar, replaces the entry in the history, and sends it once in the body of a `POST`. `rlock dashboard` prints the link itself only to a terminal. Otherwise it prints the command, so that the key is in no log, unless the terminal itself is recorded, as with `docker run -t`.

**The browser gets two values, both made from the key with HMAC, and never the key.**

- A cookie: `HttpOnly`, `SameSite=Strict`, 400 days. No script can read it.
- A page key, which the page of the login puts into the browser's storage for this address. The dashboard's page sends it in the header `X-Rlock-Page`.

Every request for data or for a change needs both. The page itself, the script of a bundled extension and the frame document of a third-party one need the cookie only: a browser loads them by address and cannot add a header, and they hold nothing of the user.

Two values, because cookies have a gap: a browser keeps the cookies of all ports of one host name together. Another server on `127.0.0.1`, which another account can run, is sent the dashboard's cookie when the user opens it. Storage is kept for each port apart. So what such a server is sent is not enough to read or change anything. This holds while the dashboard has its port: it listens on `127.0.0.1` and on `[::1]`, so that nobody else answers for `localhost`. And no other page may show the dashboard in a frame (`frame-ancestors 'self'`), or a server on another port could lay something over it and borrow the user's clicks. The cookie's name has the port in it (`rlock_7373`), so that two dashboards on one machine do not take each other's.

**Replacing the key signs everybody out.** `rlock dashboard link -new`. The dashboard reads the key file at each request, so this needs no restart, and there are no sessions to keep.

**On by default, with one switch.** `"dashboard_login": false` in the global config, for a dashboard behind a login of one's own. A dashboard that is open unless someone sets it up would stay open for most.

**It stands before everything.** The order is: host name, then the check against other websites, then the login, then the routes. The older checks stay, and a route that is added later is behind the login without anyone thinking of it. A test asks every route without the login.

**A clear page and not a bare refusal.** A browser that opens the dashboard without the login is sent to the page of the login, which names the command. A refusal of the login carries a header, so that the page goes to the login for that and not because an extension answered 401. A page that was open from before the update has no such code: it shows the sentence with the command as an error until it is loaded again.

## Rejected

| Idea | Why not |
|---|---|
| The key in the address as `?key=` | it would be in the history, in the logs of a proxy, and in the `Referer` |
| The key itself as the cookie | a browser that is sent to another server on the host would hand out what makes new links |
| A cookie alone | see above: cookies do not know ports |
| The page key alone, no cookie | a browser cannot send a header when it loads the page or a frame, and a script in the page could read all of the login |
| The prefix `__Host-` for the cookie | it needs HTTPS, and the dashboard speaks HTTP on `127.0.0.1` |
| A socket file in place of a port | browsers cannot open one |
| Accounts and passwords | one user runs a dashboard; a second one is a second key away, which can come when somebody needs it |
| Sessions on the server, with a way to sign one browser out | state to keep over restarts, for one user. A new key signs out everywhere |
| Asking the system who is on the other end of the connection | it works on Linux for the same machine only, and not through a container's network or a proxy |

## What remains

- A program that runs as the user gets in.
- Plain HTTP: on a network the cookie and the key can be read. Behind `dashboard_hosts` the proxy has to add TLS.
- The link is a key for everyone who has it. There is one key, so one person cannot be signed out alone.
- Another server on the same host name can replace the cookie, which signs the user out. With a cookie that it was sent it can load the page without data and the page code of the extensions that are on.
- Whoever holds the port while the dashboard is not running is sent the cookie, can read the page key with a script, and can ask the user for the link. `rlock dashboard link -new` ends what they got. A key that is bound to nothing but a file cannot prevent this.
- A refusal does not say where the key file is or what is wrong with it. `rlock dashboard link` says that to the user.
- Tried by hand in headless Chromium 161, not in the tests: signing in, the cookie when a sandboxed frame is loaded, staying signed in after the browser restarts, a new key, and a page on another port that tries to frame or read the dashboard. Not tried: other browsers, and what a desktop browser keeps in its history.
