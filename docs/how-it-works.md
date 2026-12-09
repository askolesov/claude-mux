# How claude-mux works

This is the detailed version of the README's short tour, for people who
want to change the code or understand a failure. It follows a request from
the window down to a claude process, then covers each part in turn.

## Contents

1. [The pieces](#the-pieces)
2. [One connection per environment](#one-connection-per-environment)
3. [Connecting an environment](#connecting-an-environment)
4. [Tabs: the backend](#tabs-the-backend)
5. [Status from hooks](#status-from-hooks)
6. [Terminal tabs, and claude typed in one](#terminal-tabs-and-claude-typed-in-one)
7. [Tabs from inside a tab](#tabs-from-inside-a-tab)
8. [Browser tabs](#browser-tabs)
9. [Stopping, restarting, resuming](#stopping-restarting-resuming)
10. [The page](#the-page)
11. [The window](#the-window)
12. [Updates](#updates)
13. [Files and locks](#files-and-locks)
14. [Security](#security)
15. [Building and releasing](#building-and-releasing)
16. [Limits](#limits)

## The pieces

Two programs from one Go module, always of the same version.

| Program | Source | Job | Runs on |
|---|---|---|---|
| `claude-mux`, the hub | `cmd/hub`, `internal/hub` | the window and the page; the list of environments; starts and supervises one backend per environment and routes the page's requests to it; installs backends; updates itself | Mac, Windows, Linux |
| `claude-mux-backend` | `cmd/backend`, `internal/backend` | the tabs of the environment it runs in: a pty and a claude per tab, hooks, names, groups, `backend.json` | Mac, Windows, Linux; amd64 and arm64 |

The backend is pure Go (`CGO_ENABLED=0`), so one Linux file runs in any
distro or container. The hub needs cgo for its window. Built without cgo,
it opens the page in the browser instead.

Both serve HTTP with the standard library's `http.ServeMux` (method and
wildcard patterns), not a web framework: the backend is downloaded for
every platform and copied into every environment on every release, and
gin made it 22 MB instead of 8.

```
cmd/hub/              main, the window (webview), Mac menus, notifications, Dock badge
cmd/backend/          main, `claude-mux-backend hook` and `claude-mux-backend tab`
internal/hub/         environments, connectors, backend install, routing, updater, hub.json
internal/hub/web/     the page: index.html, style.css, app.js, page-agent.js, vendor/ (xterm.js, fonts)
internal/backend/     tabs (Manager, Session), ptys, hooks, startup messages, the API
internal/stream/      state streams (server-sent events, a WebSocket) and JSON-line progress
internal/migrate/     the state files: versioned upgrade steps
internal/fsutil/      writing a file whole or not at all: state files, backends, updates
internal/lockfile/    one process per state directory (flock / LockFileEx)
internal/sysproc/     starting helper processes: no console window on Windows, detached relaunch
assets/icon/          the icon: SVG sources, rendered PNGs, AppIcon.icns, Windows resources
scripts/              restart.sh (dev hub), check.sh (what CI checks), macapp.sh (the .app), icons.sh
```

Every process involved, when one SSH environment is added:

```mermaid
flowchart TB
    subgraph mac["This machine"]
        win["window (system web view)"] -- "HTTP, WebSocket<br/>127.0.0.1:7777" --> hub["claude-mux (hub)"]
        hub -- "stdin/stdout" --> lb["claude-mux-backend"]
        lb -- pty --> lc1["claude"]
        lb -- pty --> lc2["claude"]
        hub -- "stdin/stdout" --> sshc["ssh -T host exec …"]
    end
    subgraph host["SSH host"]
        sshc -. "the ssh connection" .-> rb["claude-mux-backend"]
        rb -- pty --> rc["claude"]
    end
    lc1 -. "hook → 127.0.0.1:port" .-> lb
    rc -. "hook → 127.0.0.1:port" .-> rb
```

## One connection per environment

The hub starts each backend as a child process and talks to it over the
child's stdin and stdout, and nothing else. Locally that's the backend
itself. Elsewhere the child is the command that reaches the environment,
which runs the backend on the other side:

| Kind | The hub runs |
|---|---|
| `local` | `~/.claude-mux/bin/<version>/claude-mux-backend -state … -cwd … -global …` |
| `ssh` | `ssh -T -o BatchMode=yes -o ServerAliveInterval=15 -o ServerAliveCountMax=3 -- <host> 'exec $HOME/.claude-mux/bin/<version>/claude-mux-backend -global …'` |
| `docker` | `docker exec -i <container> sh -c 'exec …'` |
| `wsl` | `wsl.exe -d <distro> --exec sh -c 'exec …'` |

So a remote backend opens no port and needs no firewall rule. The only
requirement is the access you already have: your ssh key, your docker,
your WSL.

[yamux](https://github.com/hashicorp/yamux) splits that one pipe into
streams. The hub is the yamux client and the backend serves plain HTTP on
the yamux session as its listener. Each HTTP request, server-sent event
stream and terminal WebSocket is a stream of its own. A ping on the
session every 15 s gives the latency shown in the page.

The hub routes `/env/<id>/<path>` to that environment's backend with a
reverse proxy whose dialer opens a yamux stream (`Env.ServeHTTP`). The
backend never learns where it is mounted: it serves `/api/...` from its
root.

```mermaid
sequenceDiagram
    participant P as page
    participant H as hub
    participant B as backend (over ssh)
    participant C as claude (pty)
    P->>H: GET /env/devbox/api/sessions/ab12/term (WebSocket)
    H->>B: new yamux stream, GET /api/sessions/ab12/term
    B-->>P: scrollback so far (binary frame)
    loop while the tab is open
        C-->>B: output
        B-->>P: binary frame
        P->>B: {"t":"in","d":"…"} or {"t":"resize","c":120,"r":40}
        B->>C: write to the pty
    end
```

The hub's own API is `/hub/...`:

| Route | Does |
|---|---|
| `GET /hub/ws` | WebSocket: version, platform, the kinds of environment this machine can add, the state directory, environments with each backend's state, update state, settings, whether the page is in the app's window (`desktop`), on every change |
| `GET /hub/info` | the version, and whether it has a window (`desktop`): a second start asks it whether a hub runs here |
| `POST /hub/desktop/notify`, `/open`, `/paths`, `/badge`, `/window`, `/raise` | what the app's window does for its page (see The window); 404 in the browser |
| `GET /hub/targets/:kind` | what can be added: hosts from `~/.ssh/config`, running containers, WSL distros |
| `POST /hub/environments`, `PUT /hub/environments/:id`, `DELETE /hub/environments/:id` | add, rename (not local), remove |
| `PUT /hub/environments/order` | reorder (local included): `{"ids": […]}` |
| `POST /hub/environments/:id/reconnect` | start that backend again |
| `PUT /hub/settings` | the hub settings the body names, the others kept (the page's own, `page`, are replaced whole) |
| `POST /hub/update/check` | look for updates now |
| `POST /hub/update/install` | `{version}`: restart on a release of the channel, newer or older, or a kept version, streaming its progress as JSON lines |
| `POST /hub/update/seen` | What's new was shown, so no other window shows it |
| `POST /hub/browse` | `{env, url, fresh}` (`env` the environment's id): the address a browser tab's frame shows, on the page proxy for that origin; `fresh` (a hard reload) puts a new proxy in place of the origin's, which misses the browser's cache |
| `POST /hub/pick-folder` | the system's folder picker on this machine, for the local New tab |
| `POST /hub/open-log` | opens `hub.log` |

And a backend's, under `/env/<id>`:

| Route | Does |
|---|---|
| `GET /api/state`, `GET /api/events` | the tabs, claude's path and version, the default directory; SSE on every change, which the hub follows |
| `POST /api/sessions` | new tab |
| `PUT /api/sessions/:id` | Tab settings: directory, args, startup message; a terminal's shell; a browser tab's address |
| `PUT /api/sessions/:id/name` | rename a tab (a Claude tab's through `/rename`, see Names) |
| `PUT /api/sessions/:id/note` | `{note}`: the text after a tab's name, as `tab note` sets it; the window sends what a browser tab's page asked for (`window.claudeMux.note`) |
| `PUT /api/global-message` | the global startup message, from the hub on every change |
| `POST /api/groups`, `PUT /api/groups/:id`, `DELETE /api/groups/:id` | new group, rename, delete (its contents move up) |
| `PUT /api/nodes/:id/place` | move a tab or a group: `{parent, before \| after}` |
| `POST /api/sessions/:id/start`, `/restart`, `/seen`; `DELETE /api/sessions/:id` | lifecycle |
| `GET /api/sessions/:id/term` | the terminal, a WebSocket |
| `POST /api/sessions/:id/files` | a file dropped or pasted into the tab, as JSON with base64 data; answers its path |
| `GET /api/dirs?prefix=` | the directories a typed path could go on to, for New tab |
| `POST /api/claude/check`, `/install` | look for claude again; run the official installer, streaming its output |
| `GET /api/dial?addr=host:port` | 101, then the stream carries a TCP connection to that address as the environment sees it (browser tabs) |

The hook port, on the backend's loopback (see Status from hooks), serves
`POST /hook/:token/:id`, a hook's event, and the tab commands under
`/cli/:token/` (see Tabs from inside a tab).

## Connecting an environment

`Env.Supervise` (`internal/hub/env.go`) keeps one backend running per
environment, from the hub's start until it quits or the environment is
removed.

```mermaid
stateDiagram-v2
    [*] --> connecting
    connecting --> connected: the backend answers a ping
    connecting --> failed: install or start failed
    connected --> failed: the backend exited
    connected --> connecting: Reconnect
    failed --> connecting: after 1 s, 2 s, 4 s … up to 30 s
```

While connecting, `step` says what is happening ("checking the platform",
"downloading the backend 12 / 22 MB", "copying the backend …", "starting
the backend"). The page shows it under the environment's name. A failure
shows the backend's last line on stderr, which is usually the reason (an
ssh error, a lock held by another hub). The pause resets once a backend
has run for a minute.

`Connectors.Prepare` (`connectors.go`) runs before each start of a remote
backend:

1. `uname -sm` in the environment gives its platform: `linux-amd64`,
   `linux-arm64`, `darwin-arm64` or `darwin-amd64`. Anything else, such as
   native Windows over SSH, has no backend build and fails here.
2. `Backends.Build` (`backends.go`) finds the build for that platform:
   - **A release hub** downloads `claude-mux-backend-<platform>` from the
     GitHub release of its own version. It checks it against that
     release's `checksums.txt` and keeps it in
     `~/.claude-mux/cache/<version>/`. A hub only ever runs backends of its
     own version, so the two always speak the same API.
   - **A development hub** (`-backend-dir`) takes the build from that
     directory and names its version `dev-<sha256 prefix>`, so a changed
     build installs again and an unchanged one never does.
3. `test -x ~/.claude-mux/bin/<version>/claude-mux-backend`. If it isn't
   there, the hub pipes the file through the same connection, `cat > ….tmp
   && chmod +x && mv`, then removes every other version under `bin/`. The
   environment needs no internet for this.
4. The start command: `exec <bin> -global <base64url>`: the global
   startup message, `{enabled, message}` as JSON.

The local backend is installed the same way, into this machine's
`~/.claude-mux/bin/<version>/`. It is always a fresh file renamed into
place, never one rewritten: macOS kills a binary whose code signature went
stale.

Once the backend answers its first ping, the environment is connected, and
the hub follows that backend's event stream (`Env.follow`) and sends its
state on to the page.

## Tabs: the backend

`internal/backend/manager.go` holds the tabs and the groups they sit in.

**The tree** (`tree.go`). An environment holds groups and tabs; a group
holds the same, to any depth; groups and tabs mix in one order. Each node
is stored flat, with its `parent` (a group's id, or none for the
environment) and an `order` key. The key is a fractional index: a base-62
fraction compared as a plain string, the same in Go and in the page. A move
gives one node a key between its new neighbours' and touches nothing else.
A group can't be moved into itself or anything inside it, and deleting one
moves its contents up into its place.

```mermaid
flowchart LR
    env["local"] --> api["group: api"] & notes["tab: notes"]
    api --> fix["tab: api-fix"] & pay["group: payments"]
    pay --> ledger["tab: ledger"]
```

A group is `{id, name, parent, order}`. A tab is a `Session`
(`session.go`), with what is saved in `backend.json`:

| Field | |
|---|---|
| `id` | 8 hex characters, the tab's key |
| `kind` | `claude`, `terminal` or `browser` |
| `name` | follows claude's own name for the session |
| `parent`, `order` | where it sits in the tree |
| `cwd`, `args` | where the tab starts, and claude's extra arguments |
| `agentSessionId` | the conversation the tab continues, from its hooks |
| `startupMessage` | its own startup message, `{enabled, message}`: off keeps the text |
| `shell` | a terminal's command, empty for the login shell |
| `url` | a browser tab's address |

Every field is written, empty ones too.

And what lives only in memory: the status and since when, unseen, the git
branch of `cwd`, the pty process, and the last 1 MB of output. The output
is replayed to a terminal that connects, so switching tabs or reloading the
page loses nothing on screen.

Starting a tab runs:

```
claude [--resume <agentSessionId>] --settings ~/.claude-mux/backend-hooks.json --name <name> --plugin-dir ~/.claude-mux/plugin <args…> [-- "<startup prompt>"]
```

in a pty (creack/pty; ConPTY through go-pty on Windows), 120×40 until the
page says its size. `--resume` is added only when claude has a transcript
for that session (`~/.claude/projects/*/<id>.jsonl`, or under
`$CLAUDE_CONFIG_DIR` when that is set). A tab where nothing
was said yet starts fresh. The child's environment gets `CLAUDE_MUX_ID`,
`CLAUDE_MUX_HOOK`, `CLAUDE_MUX_HOOKS`, `CLAUDE_MUX_BIN`, `CLAUDE_MUX_PLUGIN`
(see Tabs from inside a tab), `TERM=xterm-256color`, `COLORTERM=truecolor`
and `FORCE_HYPERLINK=1`. It loses the variables a running Claude Code sets
for its own children (`CLAUDECODE`, `CLAUDE_CODE_SESSION_ID`, …), so a
backend started from inside a claude session doesn't make its claudes take
themselves for subagents; and a backend started from a claude-mux tab drops
that tab's `CLAUDE_MUX_*`, so each tab gets only its own.

Four loops keep the tabs current:

- **Names**, every 5 s: `claude agents --json` lists the running claudes
  with their pids and names. A tab whose process has a new name takes it,
  so `/rename` in a tab renames it in the sidebar. The name goes back to
  claude as `--name` on the next start.
- **Branches**, every 10 s: `git -C <cwd> branch --show-current`.
- **Startup**, every second: a tab still starting that has printed
  nothing for 2 s is waiting on a prompt claude shows before any hook runs
  (trusting the folder, logging in), so it is marked as needing you.
- **Terminals**, every second: what each terminal tab's foreground runs,
  and its folder ([Terminal tabs](#terminal-tabs-and-claude-typed-in-one)).

claude itself is found on the PATH, then in `~/.local/bin` and
`~/.claude/local`, where the official installer puts it and which a
non-interactive ssh usually leaves off the PATH. If there is none, the
environment says so. **Install** runs `curl -fsSL
https://claude.ai/install.sh | bash` (on Windows `irm
https://claude.ai/install.ps1 | iex`) and streams its output to the page.
Then the tabs that couldn't start do.

## Status from hooks

Every claude a backend starts gets `--settings backend-hooks.json`, written
on each backend start. It runs `claude-mux-backend hook` on seven events.
The hook command reads the event's JSON from stdin and posts it to
`CLAUDE_MUX_HOOK`: the backend's hook port on `127.0.0.1`, a random port,
with a random token in the path that is new on every start, and the tab's
id. If the backend is gone, the hook does nothing and never fails claude's
event.

```mermaid
stateDiagram-v2
    [*] --> starting: the backend starts claude
    starting --> needs_you: no output for 2 s and no hook yet
    starting --> ready: SessionStart
    ready --> working: UserPromptSubmit
    working --> working: PreToolUse / PostToolUse
    working --> needs_you: Notification (permission_prompt, elicitation_dialog)
    needs_you --> working: PreToolUse / UserPromptSubmit
    working --> ready: Stop
    ready --> exited: SessionEnd, or the process exits
    working --> exited: the process exits
    exited --> starting: Enter, Resume, Restart
    needs_you: needs you
```

Reaching ready, needs you or exited marks the tab unseen until the page
shows it. The hook payload's `session_id` is kept as the tab's
`agentSessionId`: that is how a tab knows which conversation to resume,
including after `/clear` starts a new one.

The page shows each status as the glyph's colour: blue working, green
ready, dim grey exited or stopped. A halo means "look at me": amber needs
you, green finished unseen. `stopped` is a tab the backend
loaded from `backend.json` but couldn't start yet, usually because claude
isn't installed.

## Terminal tabs, and claude typed in one

A tab has a kind: `claude`, `terminal` or `browser`. A terminal tab runs
your login shell (PowerShell on Windows), or the command in its Tab
settings' Shell, run by it. It has no hooks: every second
`checkTerminals` (`terminal.go`) reads the pty's foreground process group.
The shell itself is idle; anything else is working; a command that
finished while the tab wasn't shown makes it unseen (not in the shell's
first 3 s, when the profile's commands run). At the prompt it also reads
the shell's folder, so a new shell starts there. On native Windows a pseudo
console doesn't tell its foreground, so none of this works there: a
terminal tab stays idle whatever runs in it, a claude typed in it shows
only through its hooks, and a new shell starts in the tab's directory.

When the foreground is a claude (the native binary or the npm package's
`cli.js`), the tab shows Claude's glyph and states until the shell is back
(`inshell.go`). claude-mux didn't start it and changes nothing about how
the shell or claude start: no wrapper on the PATH, no startup files. Best
effort:

- Every terminal's environment has the tab's `CLAUDE_MUX_ID`,
  `CLAUDE_MUX_HOOK` and the hooks file as `CLAUDE_MUX_HOOKS`. A claude
  started with `--settings "$CLAUDE_MUX_HOOKS"` (in PowerShell
  `$env:CLAUDE_MUX_HOOKS`; by hand, or an alias of the user's) sends the
  tab its hooks: Claude's statuses, its session id,
  `/rename`, and its name back from `claude agents`.
- Without hooks the tab is working while claude prints and ready after
  2 s of quiet.

## Tabs from inside a tab

`claude-mux-backend tab …` (`tabcmd.go`) manages the tabs of the
environment it runs in: `list`, `new` (Claude, terminal or browser; next to
the tab it runs in unless `--group` or `--top`), `close`, `rename`, `send`
(types text, then Enter on its own), `screen` (the last lines the tab
printed, escapes taken out), `move` (a tab or a group: into a group, to the
top level, before or after another node — what dragging does), `set` (what
Tab settings saves, as a patch: the startup message on, off or new, Claude's
arguments, the directory, a terminal's command, a browser tab's address;
a setting the kind doesn't take is refused), `restart`, `activate` (shows
the tab in the window and brings it forward; see The window), and `group
new|rename|delete` (deleting a group moves what it held up; no tab closes).
`info` prints one tab (the calling tab by default): what the backend keeps
about it and its group path; `--json` gives all of it as an object.
`note` sets free text shown after the tab's name, `name (note)`, in the
sidebar, above the terminal and in Jump; it is kept apart from the name
(saved, at most 200 characters, one line, no control characters), so
nothing is typed into the session and a rename keeps it. Going back to a
version before notes drops them. What a note means is up to whoever writes it
— an agent reporting where it stands, for example.
A tab is named by its id, by its name when only one tab has it, or `self`;
a group by its id or unique name; flags may come before or after it. The
settings that are the hub's (the global startup message, Settings) stay in
the page: a tab command reaches only its own environment.

- It reaches its own backend through the hook port: every tab's
  environment has `CLAUDE_MUX_HOOK` (loopback, the token that is new on
  every start, the tab's id) and `CLAUDE_MUX_BIN`, the backend's path. The
  port serves the commands under `/cli/<token>/` (`cli.go`). So it works
  the same on this machine, an SSH host or in a container, and only for
  that environment's tabs: there is no way from one environment into
  another.
- Every Claude tab starts with `--plugin-dir <state>/plugin`, a plugin
  named `mux` written on each backend start (`plugin.go`), loaded for that
  session only. Its one skill, `tabs`, describes the commands; a skill
  loads only when a request needs it. A claude typed in a terminal tab gets
  the path as `CLAUDE_MUX_PLUGIN`, for `claude --plugin-dir
  "$CLAUDE_MUX_PLUGIN"`.

## Browser tabs

A browser tab is a node with an address and no process. The page shows it
in a frame, and the address is opened **from the tab's environment**, so
`localhost` in an SSH or Docker environment is that machine's
(`internal/hub/browse.go`):

```mermaid
sequenceDiagram
    participant F as frame (127.0.0.1:54321)
    participant P as page proxy (hub)
    participant B as backend (over ssh)
    participant S as dev server (localhost:3000 there)
    F->>P: GET /app
    P->>B: new yamux stream, GET /api/dial?addr=localhost:3000
    B->>S: TCP connect
    B-->>P: 101, then the connection's bytes
    P->>S: GET /app (Host: localhost:3000)
    S-->>F: the page, with the agent added
```

- The hub serves every page origin (scheme, host, port) an environment's
  tabs open on a loopback port of its own, so the page keeps an origin of
  its own: absolute paths, cookies and WebSockets (a dev server's hot
  reload) work as on the real address. https addresses are fetched over
  TLS, checked as usual. A proxy that no tab is at any more stops after 10
  minutes without a request.
- A hard reload (Shift with Reload, ⇧⌘R, or Hard reload in the tab's
  menu) opens the address on a new proxy for its origin. A new port is a
  new origin, so the page and everything it loads miss the browser's
  cache, which keeps answers by their whole address; the site's cookies
  carry on (below), the origin's storage (`localStorage`, service workers)
  starts empty, as after a restart of the hub. Other tabs at the origin
  stay on the old proxy until they open the address again; it stops after
  10 minutes without a request.
- The backend resolves the site's name for the proxy's first connection
  and says which IP it reached; every later connection of that proxy goes
  to that IP, so a site can't point its name at an address inside the
  environment once its page has loaded (DNS rebinding). A new proxy
  resolves again. A name never leads to a link-local address
  (`169.254.0.0/16`, `fe80::/10`, where a cloud keeps its metadata
  service); typed as an IP, it opens.
- The proxy sends the real `Host` (dev servers check it), refuses any
  other `Host` than its own address (DNS rebinding), drops
  `X-Frame-Options` and `Content-Security-Policy` (the tab is a frame,
  and the policy would block the agent), and brings redirects to the real
  origin back to itself.
- Cookies don't keep to a port, so the browser sends every proxy all of
  127.0.0.1's. Each proxy gives the cookies its site sets a prefix of its
  own, made from the environment's id and the real origin, and drops their
  `Domain`, `Secure` and `SameSite=None`; it sends the site only the
  cookies with its prefix, without it, and the agent does the same for
  `document.cookie`. So a login stays with its site, and outlives the
  proxy's port, a restart of the hub and a rename of the environment.
  Cookies a site set before claude-mux prefixed them need one more
  sign-in.
- Since every proxy is one site to the browser, a request from another
  origin that changes something (not a GET or HEAD, or a WebSocket) is
  refused with 403. That includes `Origin: null`, and a sign-in that posts
  a form from one proxied site to another.
- HTML gets `page-agent.js` first in its head. The frame is another
  origin, which the window can't look into: the agent posts the page's
  address, title and loading state to the window, does back, forward,
  reload and stop for it, and hands on claude-mux's keys (⌘K, ⌘R, ⌥N…)
  pressed while the page has the focus. Which keys is the window's list
  (`PAGE_KEYS`), which it sends the agent in answer to its first message;
  the page keeps every other key. The window takes messages only from its
  own frames, acts only on the keys on that list, and only from the
  selected tab's frame while it has the focus. ⌘W pressed in a page does
  nothing: click the sidebar first.
- A page in a tab's frame finds `window.claudeMux`, which the agent
  defines before the page's own scripts run, fixed (not writable, not
  configurable), and only in a framed page: the same page opened in the
  browser has none. `claudeMux.version` is the app's version without the
  `v` (`"0.8.0-rc.14"`; the hub writes it into the agent as it does the
  cookie prefix), `claudeMux.can` says what the page may ask for, and
  `claudeMux.note(text)` sets the tab's note (`""` clears it), the same
  note `tab note` sets. The agent sends at most one note a second, the
  latest, and none it sent already; the window takes a note only from a
  tab's own frame on that tab's proxy origin, for that tab, makes it one
  line of at most 200 characters, sends at most one a second and none the
  tab has already, and shows it escaped like any note. A page can't set
  another tab's note, and a site the frame followed a link to outside the
  proxy can't set any. A page framed inside the tab's page has
  `claudeMux` too, but its notes go to that page, not the window.
- Every browser tab's page runs, shown or not: the window loads each in a
  hidden frame when it starts and as soon as a tab appears in its state
  (a bot's `tab new browser` that doesn't switch to it included), in every
  environment, so a page keeps its note current without a click. A hidden
  frame takes neither the focus nor the selection; selecting the tab only
  shows it, or loads it again if its environment wasn't ready the first
  time. Each window runs its own copy of the page, so two windows may
  both send the same note; the second changes nothing (the backend saves
  and announces only a note that differs).
- The address line shows the real address, and only an address on the
  proxy's own origin counts: a page can't put another origin in the
  address line (or in Copy address and Open in default browser). Typing
  one and pressing Enter makes it the tab's address. A page that loads
  again by itself while another tab is shown (a dev server reloaded it)
  gets the green halo.
- Open in default browser opens the real address for this machine, and
  for another environment an entry address on the proxy (below), which
  works while claude-mux runs.
- Every request to a proxy needs its key: a cookie named after its port
  (`cmux-key-<port>`), HttpOnly and `SameSite=Strict`, with a secret of
  the proxy's own. The page gets the tab's address from the hub
  (`POST /hub/browse`, with the hub's key) as an entry address,
  `/__claude-mux/enter?key=…&to=…`, with a one-time key that holds for 2
  minutes; the proxy trades it for the cookie and redirects to the page.
  No proxied site gets the key, as a proxy sends a site only its own
  cookies, and no backend does, as the hub sends a backend no cookies.
  A container or another program reaching the port gets 403, and so
  can't reach the environment's localhost through it.
- A page in a frame may follow a link or a redirect to any address
  (`frame-src http: https:`); the agent and the address line only follow
  the proxy's own origin. A frame that loads a page without a word from
  the agent (another origin, or not HTML) stops the tab's spinner and
  dims the address line on the last address there, which Back and Reload
  open again.

## Stopping, restarting, resuming

The backend lives as long as its pipe to the hub. When the pipe closes,
because the hub quits, updates or reconnects it, or the ssh connection
drops:

1. the backend hangs up every claude: SIGHUP, what closing a terminal
   window sends (on Windows, closing the pseudo console)
2. it kills the ones still there after 3 s
3. it waits until all have exited and only then lets go of its lock. A
   new claude resuming a conversation whose old process still runs would
   fork the transcript. Nothing starts meanwhile: not a tab restarting,
   not a new tab. A tab has exited when its process has, even if
   something it left running (`server & disown`, `setsid`) still holds
   its terminal; a process that outlives even the kill is left behind 6 s
   after its hangup (3 s after the kill), so that the backend still exits.
4. it exits. The tabs stay in `backend.json`.

The next backend starts every tab again, with `--resume`. Restart in Tab
settings does the same for one tab: it hangs up its claude and starts it
again once it has exited.

**Startup messages.** A resumed claude continues the conversation, but
whatever ran in its old process (background shells, watchers, dev servers)
is gone, and it doesn't know. A startup message tells it, or restarts the
watcher, as the first prompt after `--`. There are two, and a tab gets
both, the global one first, a blank line between (`startupPrompt`):

- The global one, for every tab, is in Settings › General › Tabs, off
  unless set.
  The hub keeps it in `hub.json` and gives it to a backend at launch
  (`-global`) and on every change (`PUT /api/global-message`).
- A tab's own is set in New tab and Tab settings. New tab repeats the last
  tab's.
- Each is up to 4000 characters: they travel in command lines.
- Neither is sent on a tab's first start, only when a conversation is
  resumed.
- Before v0.7 the hub kept one default for every tab. A tab that followed
  it got it as its own on upgrade, so the global message starts empty.

**Names.** A tab gets its name in New tab (the folder's, if left empty),
and claude gets it with `--name`. After that the name is claude's: the
backend follows it from `claude agents --json`, so `/rename` typed in the
tab renames it. A rename from the page (`PUT /api/sessions/:id/name`)
shows at once and is typed into the tab as `/rename <name>` once claude is
ready for a prompt (`rename.go`). A terminal's and a browser tab's names
are claude-mux's own. Groups and environments rename in the sidebar. A
name is one line, an environment's at most 60 characters (`alex@devbox`
is one). An environment's name is only its label, and needn't be
unique: everything is keyed by its id, so renaming it leaves its tabs,
terminals, folded groups and browser logins as they are.

## The page

`internal/hub/web/` is plain HTML, CSS and JavaScript, embedded in the hub
with nothing to build. xterm.js, its fit and web-links addons, Inter and
JetBrains Mono are in `vendor/`, so the page needs no internet.

- It holds one WebSocket, `/hub/ws`, whatever the environments. The hub
  follows each backend's `/api/events` once (`Env.follow`) and sends its
  state on inside the environment's entry. Every message is the whole
  state, not a diff, and the tab list is rebuilt from it each time. A
  browser holds at most six plain HTTP connections to one server and
  WebSockets don't count against them; with an event stream per
  environment, a third window with two environments got none and stayed
  blank.
- A terminal is created the first time its tab is opened and kept, hidden,
  after that. Each has its own WebSocket, which reconnects with a growing
  pause.
- A tab has one pty, and every window showing it has its own size. The
  window being looked at wins: on getting the focus, coming into view or
  selecting a tab, a window sends its size (`claimSize`), even when its
  terminal didn't change.
- Copying: claude copies a selection with the machine's own clipboard tool
  and with OSC 52, an escape that asks the terminal to. The page handles
  OSC 52 (writes only, never a read), so copying in a tab on an SSH host
  or in a container reaches this machine's clipboard too.
- A file dropped or pasted onto a terminal gets its path typed in, as a
  terminal does for a dropped file, and claude attaches it from the path.
  A page never learns where a file is, so:
  - a local tab in the Mac app gets the file where it is: the page asks
    the hub (`/hub/desktop/paths`), which reads the paths from the drag pasteboard,
    or for a file copied in Finder from the clipboard.
  - anything else (a tab on another machine, a screenshot that is only on
    the clipboard, a browser, Windows, Linux) is sent to the tab's backend
    (`POST /api/sessions/:id/files`) and kept in `files/<tab id>/` until
    the tab is closed; the path typed in is that copy's.
- Settings that are the page's own (themes, font size, the terminal's
  scroll bar, tab rows, notifications, the last tab's options for New tab)
  are kept by the hub in `hub.json` as `settings.page`, so the app's
  window and a browser share them. They have a `version` and upgrade steps
  of their own (`PAGE_STEPS` in `app.js`). A copy in `localStorage` paints
  the first frame. The last directory and address New tab offers are kept
  there too, by environment id (`lastCwd`, `lastUrl`). Folded groups and
  the sidebar width stay per browser.
- The sidebar is an ARIA tree. Rows are `treeitem`s with `aria-level`, and
  containers have `aria-expanded`. The keys are ↑↓←→, Enter, Home/End, F2
  to rename a row (a tab, a group, an environment but local), ⌫ to delete
  a group, the Menu key or ⇧F10 for the row's menu, and type-ahead. Drag-and-drop works out the
  target depth from the pointer's x.
- New tab, Tab settings, Settings and Environment settings are one family
  of 440 px modals. New tab's directory completes from the environment's
  backend (`/api/dirs`); its folder button, local only, asks the hub for
  the system picker (`osascript`, a PowerShell FolderBrowserDialog, or
  zenity / kdialog).
- When `/hub/ws` reports a different hub version (after an update),
  the page reloads.
- The page has a Content Security Policy (`index.html`): its own scripts
  only, connections only to the hub; frames may be any http or https
  address, since a browser tab's frame follows links (a frame is another
  origin, which reaches nothing of the page's).
- No page may frame the hub's: every answer of the hub carries
  `frame-ancestors 'none'` and `X-Frame-Options: DENY`, and a framed page
  reads no key. A site in a browser tab could otherwise lay the hub's page,
  which shares the window's key, invisibly over a decoy and turn a click
  and some typing into keystrokes in a terminal.
- **The hub's key.** Every request but the page's own files needs the
  key of this start of the hub: the `X-Claude-Mux-Key` header, or
  `?key=` on a WebSocket. The window or the browser opens the page as
  `/#key=…`; the page keeps the key in `sessionStorage` (reloads keep it),
  takes it out of the address bar, and puts it in a new browser window's
  address. A page without it, or with one from an earlier start, says to
  open claude-mux again.
- The app's window is a bare web view, which answers `confirm()` and
  `alert()` without showing anything. The page uses its own dialogs
  everywhere.

## The window

`cmd/hub/window.go` shows the page with
[webview_go](https://github.com/webview/webview_go): WKWebView on a Mac,
WebView2 on Windows, WebKitGTK on Linux. Nothing is bound into the web
view: webview_go takes binding calls from any frame, a browser tab's page
among them, and runs their answer as script in the window's page. The page
asks for what only the window can do over the hub's API instead
(`/hub/desktop/…`, with the key), and the hub runs it in the window's
program (`hub.Desktop`).

- **More windows**: New window (⌘N) asks the hub (`/hub/desktop/window`) for
  another web view on the same page, in the same app; they are made one
  at a time. Every window is a page of its own, with its own selected tab
  (`sessionStorage`); they all show the same backends live. They find each
  other on a `BroadcastChannel` and are numbered in the order they were
  opened, 1 to N with no gaps, shown as "2/3" while more than one is open;
  the first to see a status change sends its notification. In a browser,
  New window opens a browser window.
- Closing a window unloads its page: on a Mac, where closing only hides a
  window until the app quits, the hub empties its web view first
  (`close_darwin.go`), so a closed window stops counting, streaming and
  notifying. Closing the last window quits the hub; Quit (⌘Q) stops them
  all. The backends shut down the same way either way.
- **Notifications**: the app's web view has no Notification API, so the
  page hands them to the hub (`/hub/desktop/notify`), which posts them with
  [beeep](https://github.com/gen2brain/beeep): AppleScript on a Mac, a
  toast on Windows, D-Bus (libnotify) on Linux. In a browser the page
  uses the browser's own, after asking.
- **Mac**: `menu_darwin.go` adds the menus a Mac app needs (without an Edit
  menu a web view takes no ⌘C or ⌘V), and `badge` sets the Dock count
  (`/hub/desktop/badge`).
- **`tab activate`** stamps the backend's state with the tab to show
  (`activate: {tab, at}`, a new `at` each time). The window that had the
  focus last selects that tab when the stamp changes, as a click would,
  and asks the hub to bring the app forward (`/hub/desktop/raise`: on a
  Mac, out of the Dock and in front even if the system keeps the focus
  elsewhere; nothing yet on Windows and Linux). A page that loads takes
  the stamp it finds as already done.
- **Links** clicked in a terminal go to the hub (`/hub/desktop/open`),
  which opens http and https links with a host in the default
  browser, and nothing else: the web view opens no windows of its own. In
  a browser the page opens the same links itself. Tabs start claude with
  `FORCE_HYPERLINK=1`, so it marks its links as terminal hyperlinks (OSC
  8): a link claude breaks over two lines is still one link.
- **Started from Finder or Explorer** (no `TERM`), the hub logs to
  `~/.claude-mux/hub.log`. It takes the login shell's environment (`$SHELL
  -ilc env`), so local tabs see the PATH a terminal would, and it defaults
  new tabs to the home directory. An update's relaunch looks started by
  the OS either way, so the hub it replaces tells it
  (`CLAUDE_MUX_STARTED_BY_OS`), and passes its directory for new tabs.
- **A second start** with the same state directory finds `hub.lock` held,
  reads the running hub's address and key from it, and opens a window onto
  that hub; with `-headless -open`, the page in the browser. With only
  `-headless` it says it's already running and exits. The window's page
  then asks the running hub for what the window does (notifications, the
  Dock, New window), which a headless hub can't do: on one, the second
  start opens the page in the browser instead, and says so.
- **A hub that can't start** (its port taken by something that isn't this
  state directory's hub, a state file it refuses) says why and exits;
  started from Finder or Explorer, in a dialog (`alert.go`).

## Updates

`internal/hub/update.go`, `channels.go`. A release hub asks the GitHub API
for the list of releases:

- when it starts, then every hour, if checks are on (Settings › Updates)
  and the last one was more than a day (Daily) or a week (Weekly) ago
- on Check now

**Channels.** *Stable* takes stable releases only; *Release candidate*
takes every release, RCs (`v1.2.3-rc.N`, published as GitHub pre-releases
by `release.yml`) and stable ones, newest first, a stable after its own
RCs. Each channel stays at the newest release on it: on the RC channel a
stable that comes out after the last RC is the newest there too. Hubs from
before channels read `releases/latest`, which skips pre-releases, so they
never see an RC.

The newest release on the channel, when newer than the running one, shows
in the sidebar and in Settings › Updates, with one notification per
version. Settings › Updates lists the channel's releases; picking one
names the button: *Update to* (newer, stable), *Install* (newer, an RC) or
*Go back to* (older), with no further question. Only a release on the
chosen channel, or a kept version, installs. Development builds never
check.

**Installing a release** (an update, an RC, or going back):

1. downloads this platform's file of the release and checks it against
   `checksums.txt`
2. puts it in place of the running hub:
   - **Mac**: `claude-mux-mac.zip` is unzipped with `ditto`, and the whole
     `.app` bundle is swapped (staged as `.app.new`, the old one moved to
     `.app.old` and removed). An app still running from macOS's read-only
     download copy (`AppTranslocation`) can't update: it says to move it to
     Applications first.
   - **Windows**: a running exe can't be overwritten but can be renamed, so
     it moves aside to `.old`, which the next start removes.
   - **Linux**: a rename over the binary.
3. stops: every backend hangs up its tabs, the server closes, the lock is
   released
4. starts the new hub detached, with the same arguments (`open -n` for the
   app). It resumes every tab, and each environment gets the new version's
   backend when it connects.

**What's new**: an update notes in `hub.json` which version it came from
(`update.updated`). The first window on the new version shows that
version's highlights from `internal/hub/whatsnew.json`, which ships inside
the build (newest first; a release adds its entry under its tag), and
tells the hub it was seen, so no other window shows it again. A fresh
install and going back show nothing; Settings › Updates opens it again.

**Going back** (Settings › Updates):

- Before installing anything, the hub copies the running version to
  `<state>/versions/<version>/` (the `.app`, or the binary) with
  `kept.json` (its version and when it was installed). The two most
  recently installed stay; older ones are removed.
- Going back to a kept version puts that copy in place the same way an
  update does (`replaceDir`, `replaceFile`), with no download; any other
  older release is downloaded like an update. It turns automatic checks
  off, so the version left isn't installed again behind your back.
- A state file is refused by a version older than the one that wrote it
  (`migrate.ErrNewer`). After going back, the copy kept when the newer
  version upgraded it, `<file>.v<N>.bak`, becomes the state file at once,
  and the newer one is kept as `<file>.newer`. Without that copy the old
  error stands.

## Files and locks

Both state files carry a `version`. Every change to a file's shape is a
numbered step in that file's migrations (`internal/backend/migrations.go`,
`internal/hub/migrations.go`), run by `internal/migrate`:

- Steps upgrade the raw JSON one version at a time, from the version
  v0.7.0 wrote (`backend.json` and `hub.json` 2, the page's settings 1),
  so a file from v0.7.0 on reads in the current release. An older one is
  refused with a message naming the file: start a v0.7.x once first, which
  upgrades it, or delete it. An old `hub.json` stops the hub (in a dialog
  when it was opened from Finder or Explorer); an old `backend.json` stops
  its backend, and the environment shows the message.
- Before writing an upgraded file, the old one is kept as
  `<file>.v<version>.bak`.
- Every write is a new file renamed over the old one, so a crash mid-write
  leaves the old file whole.
- A file from a newer release is refused, never overwritten.
- Steps are never changed once released, and each has a test with a file
  of the version before it. The steps up to v0.7.0 were dropped, which is
  why the chains start at 2.

Version 1 is everything up to v0.6:
- **backend.json:** `state.json` renamed; a tab's `startupMessage` became
  its resume message; group names became group nodes.
- **hub.json:** v0.3's flat fields moved under `settings` and `update`;
  `environments.json` merged in.

Version 2 is v0.7, where each tab has its own startup message:
- **hub.json:** `settings.resume`, the default for every tab, moved to the
  top level as `resumeDefault`, for backends that hadn't upgraded yet.
- **backend.json:** a tab that followed the default (`resume: ""`) got the
  default's text as its own (`custom`), or none (`off`) if it was off.

Versions 3 and 4 are v0.8:
- **backend.json 3:** tabs have a `kind`; every tab before ran claude, and
  its `claudeSessionId` became `agentSessionId`.
- **backend.json 4:** a tab's `resume` and `resumeMessage` became
  `startupMessage` `{enabled, message}`, as the global one is kept.
- **hub.json 3:** environments are keyed by an `id` (local's is `local`),
  and their name is only a label; the page's `lastCwd` and `lastUrl` moved
  from the names to the ids. What a v0.7 page kept by name in the browser
  (the last directories, folds, the selected tab) the page moves to the
  ids itself, once per browser, when it first sees the environments.

Everything is in `~/.claude-mux/` (`-state` moves it). On this machine:

| File | Written by | Holds |
|---|---|---|
| `hub.json` | hub | `version`, `settings` (update check, `channel`, the global startup message, `page`), `environments` (`id`, `name`, `kind`, `target`) in sidebar order with `local` among them, `update` (last check, when each version was `installed`, the update What's new is `updated` from) |
| `hub.lock` | hub | its pid, address and key (only you can read it), locked while it runs |
| `hub.log` | hub | its output and its backends', crashes included, when started from Finder or Explorer; the previous start's is `hub.log.1` |
| `cache/<version>/` | hub | downloaded backend builds |
| `update/` | hub | an update being downloaded |
| `versions/<version>/` | hub | the versions kept to go back to, each with `kept.json` |

In every environment, this machine included:

| File | Written by | Holds |
|---|---|---|
| `backend.json` | backend | the tabs and groups (`version`, `sessions`, `groups`) |
| `backend-hooks.json` | backend | the hooks settings passed to every claude |
| `plugin/` | backend | the `mux` plugin, with its `tabs` skill, passed to every Claude tab |
| `backend.lock` | backend | its pid, locked while it runs |
| `files/<tab id>/` | backend | files dropped or pasted into a tab, until it is closed |
| `bin/<version>/claude-mux-backend` | hub | the installed backend; other versions are removed |

The locks (`internal/lockfile`) are the operating system's (flock,
LockFileEx), so they go with the process however it ends.

- **One hub per state directory.** A second hub would start every
  environment's backends again and race on `hub.json`.
- **One backend per environment.** Two backends would both resume every
  tab, forking each conversation. If a hub with other state reaches the
  same machine or container, its backend fails with "in use by another
  claude-mux (pid …)". It keeps retrying and connects once the first lets
  go.

## Security

Anything that reaches a backend can start processes as you, so:

- the hub listens on loopback only and refuses another address
- `localOnly` (`http.go`) rejects these requests (tested in `hub_test.go`):
  - a `Host` other than `127.0.0.1` or `localhost` (DNS rebinding)
  - an `Origin` other than the page's own
  - a write whose body isn't JSON (a cross-site form post)
- `keyed` (`http.go`) rejects every request but the page's own files
  without the hub's key, a random secret (130 bits) of each start (tested
  in `http_test.go`). Loopback isn't enough: any program here can connect,
  other users' and a Docker Desktop container's (`host.docker.internal`,
  with `Host: 127.0.0.1`) among them. Only the windows the hub opens get
  the key, in the page's address, and `hub.lock` (0600) keeps it for a
  second start and scripts. The address never goes in a command line,
  which other users can read (`/proc/<pid>/cmdline` on Linux): the
  browser is opened on a file in the state directory, readable by you
  only, that goes on to the address, and is removed after 15 seconds. The hub takes it out of the request before
  forwarding to a backend and logs it nowhere. It doesn't forward the
  browser's cookies or an `Authorization` either: the browser sends the
  hub every cookie of 127.0.0.1, the page proxies' keys and the proxied
  sites' logins among them, and a backend in a container or on another
  host could replay them. Nor does it pass a backend's redirect to the
  page (it answers 502), or its `Set-Cookie`, `Location`,
  `Content-Location` or `Refresh`: the page's requests would follow a
  redirect on the hub's origin with its key, into another environment,
  and the browser would keep a cookie for 127.0.0.1. The page's own
  requests to the hub don't follow redirects either.
- the WebSockets (terminals and `/hub/ws`) keep gorilla's default origin
  check
- the page has a Content Security Policy, and no page may frame it (see The page)
- the window binds nothing into its web view (see The window)
- a browser tab's page proxy listens on loopback and answers only its own
  address as `Host`, and only with its key cookie; it refuses writes and
  WebSockets from other origins, and sends a site only its own cookies
  (see Browser tabs); it reaches what the environment can reach, as
  `ssh -L` would
- backends listen on no port for the API. The hook port is loopback, and
  needs a token that is new on every start, so another user of a shared
  host can't post statuses or use the tab commands. A process inside a
  tab inherits the token, so it can manage that environment's tabs (and
  only those), as a claude there can. claude's own permission prompts
  apply to the `tab` command itself, not to what it does: `tab send`
  types into any tab of the environment, so allowing `"$CLAUDE_MUX_BIN"
  tab *` in claude's permissions allows any command in any tab there,
  one running with `--dangerously-skip-permissions` included.
- remote environments are reached only with your own ssh, docker or WSL,
  with `BatchMode=yes`, so a host that wants a password fails instead of
  waiting for one
- downloaded backends and updates are checked against the release's
  SHA-256 checksums

The release apps are not code-signed. The Mac app is signed ad hoc, which
Apple silicon requires to run at all.

## Building and releasing

`scripts/restart.sh` is the development loop:

1. builds the hub, plus backends for darwin and linux on amd64 and arm64,
   into `~/.claude-mux/dev`
2. stops the hub on :7777
3. starts a headless one with `-backend-dir`
4. waits until the tabs are back, with the key from `hub.lock`

It shares `~/.claude-mux` with the installed app, so quit the app first.
`~/.claude-mux/claude-mux -headless -open` then opens its page in the
browser, with the key. Scripts and QA tools reach a hub the same way: the
key is the third field of `<state>/hub.lock`, sent as `X-Claude-Mux-Key`,
`?key=` on a WebSocket, or `/#key=…` on the page's address in a headless
browser.
Run it from a regular terminal, not from a tab: the restart hangs that tab
up too.

CI (`.github/workflows/ci.yml`) runs on every push to main and every PR,
with read-only permissions, and `scripts/check.sh` runs the same checks
locally:

| Job | Checks |
|---|---|
| go (ubuntu) | gofmt; vet for linux, windows and darwin; the tests, and the internals again with `-race`; govulncheck (without cgo, as vet) |
| lint (ubuntu) | golangci-lint (`.golangci.yml`) for linux and windows; ESLint on the page (`eslint.config.js`) |
| mac | the hub with its window (cgo): vet, build, tests with `-race` |
| windows | the hub with its window (cgo, WebView2): vet, build, tests, golangci-lint |

Dependabot (`.github/dependabot.yml`) proposes updates to the Go modules,
the actions and ESLint weekly, one PR each. ESLint is the only Node in the
repo (`package.json`); nothing of it is built or shipped, and `go.mod`
ignores `node_modules`.

A `v*` tag runs `release.yml`. It runs CI first (`ci.yml` is reusable,
`workflow_call`) and publishes only when CI passes; only the release job
may write to the repository.

| Job | Builds |
|---|---|
| ci | every check above |
| backends (ubuntu) | every backend, cross-compiled without cgo; the Windows arm64 hub, without a window |
| mac | a universal (arm64 + amd64) `claude-mux.app`, `scripts/macapp.sh`, zipped |
| windows | the amd64 hub with its window (`-H=windowsgui`), icon from `cmd/hub/rsrc_windows_*.syso` |
| linux (amd64, arm64) | the hub with its window, against WebKitGTK 4.1 |
| release | `checksums.txt` and the GitHub release, once every job above passed |

`scripts/icons.sh` regenerates every icon file from `assets/icon/svg/`.

## Limits

- Tabs live in their backend, and the backend lives as long as its
  connection. A dropped ssh connection hangs those tabs up; they resume on
  reconnect, but what ran inside them is gone.
- No backend for native Windows over SSH. On Windows, use the local
  environment or WSL.
- Each environment has its own claude, login and `~/.claude`. A
  conversation can't move between environments.
- Only claudes claude-mux started, or typed in its terminal tabs, are
  shown. claude in other terminals is left alone. A claude typed in a
  terminal tab can't be resumed by claude-mux, and without its hooks its
  states are a guess from its output.
- A browser tab's page is a frame on a loopback port: a site that needs
  its own origin for sign-in (OAuth redirects to the real address, or a
  sign-in that posts a form from one proxied site to another) may have to
  be opened in the default browser.
- Every proxied site shares 127.0.0.1's cookies in the browser. The
  prefixes keep a site's requests and its `document.cookie` to its own,
  but a malicious page's script can still read another proxied site's
  cookies that aren't HttpOnly, through the browser's own cookie
  accessors or `cookieStore`.
- Cookies ignore ports, so the browser also sends a proxy's key cookie,
  and the proxied sites' HttpOnly logins, to any other server on
  127.0.0.1 that a page requests: a container's published port, for one.
  Whoever runs it can then use that proxy, and reach that environment's
  localhost through it. A host of its own per proxy would end this, but
  a web view blocks such third-party cookies, and the sites' logins would
  break.
- On native Windows a terminal tab can't tell what runs in it (see
  Terminal tabs).
- Claude Code picks its own colours (`/theme`). With a light terminal
  theme, its light theme reads better.
