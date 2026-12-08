# claude-mux

One window for your Claude Code sessions, terminals and browser tabs, in
one tree. Tabs on the left, the live terminal or page on the right, and a
glyph on every tab that tells you what runs there and whether it is
working, done, or waiting for you.

The tabs can run on this machine, on SSH hosts, in Docker containers and in
WSL, all in the same window. A tab stays until you close it: quit the app,
reboot, update, and every tab comes back with its conversation.

<picture>
  <source media="(prefers-color-scheme: light)" srcset="docs/redesign/screenshots/main-light.png">
  <img alt="claude-mux: environments, groups and tabs on the left, each with its status dot; the selected tab's terminal on the right, waiting on a permission prompt" src="docs/redesign/screenshots/main-dark.png">
</picture>

## How it works, in short

claude-mux is two programs.

- The **hub** is the app you start. It shows the window and remembers your
  environments and settings.
- A **backend** runs your tabs: one `claude` or shell per tab, each in its
  own terminal, and it reaches the pages of browser tabs. There is one backend per environment, and the hub starts it
  there: as its own child on this machine, or through `ssh`, `docker exec`
  or `wsl.exe` elsewhere. It talks to it over that one connection, with no
  ports opened anywhere.

```mermaid
flowchart LR
    page["The window<br/>(the page)"] --> hub["hub<br/>claude-mux"]
    hub -- "stdin/stdout" --> local["backend<br/>this machine"]
    hub -- "ssh host" --> ssh["backend<br/>SSH host"]
    hub -- "docker exec" --> docker["backend<br/>container"]
    hub -- "wsl.exe" --> wsl["backend<br/>WSL distro"]
    local --> c1["claude"] & c2["claude"]
    ssh --> c3["claude"]
```

You never install anything in an environment yourself. On connecting, the
hub checks what the machine is (`uname`), and copies the matching backend
there if it is missing.

**How the dots know.** claude-mux starts each claude with a small set of
[hooks](https://docs.claude.com/en/docs/claude-code/hooks). Claude Code runs
them on every event: a prompt sent, a tool used, a permission asked, a turn
finished. Each hook tells the backend, the backend tells the page, and the
glyph changes. A terminal needs no hooks: whatever runs in its foreground
is running.

```mermaid
flowchart LR
    claude -- "hook: Stop" --> backend -- "tab is ready" --> hub --> page["dot turns green"]
```

**How tabs come back.** A backend lives only as long as its connection.
When the hub quits, or an SSH connection drops, the backend hangs up its
claudes, the way closing a terminal window does. It keeps the list of tabs.
On the next start it opens each tab again with `claude --resume`, so the
conversation continues; a terminal gets a new
shell, in the folder the old one was in. What was running inside the old process
(background tasks, watchers, dev servers) is gone. A startup message,
sent as the first prompt each time a claude starts again, can say so or
restart a watcher: one for every Claude tab (Settings › General › Tabs), and each tab's own
(New tab and Tab settings), which comes after it. Switched on empty, it
starts with a message saying claude was restarted, which you can change.

The details are in [docs/how-it-works.md](docs/how-it-works.md).

## Install

Download the hub for your machine from the
[latest release](https://github.com/askolesov/claude-mux/releases/latest).

| System | File | Notes |
|---|---|---|
| Mac (Apple silicon and Intel) | `claude-mux-mac.zip` | Unzip `claude-mux.app` into Applications. It isn't signed: the first time, right-click → Open, or System Settings › Privacy & Security › Open Anyway. |
| Windows | `claude-mux-windows-amd64.exe`, `-arm64.exe` | Unsigned too: SmartScreen wants More info → Run anyway. The amd64 one needs WebView2, which Windows 11 has; the arm64 one has no window of its own and opens the page in your browser. Claude Code on Windows needs Git for Windows. |
| Linux | `claude-mux-linux-amd64`, `-arm64` | Needs WebKitGTK 4.1 (`libwebkit2gtk-4.1-0`). |

You need [Claude Code](https://docs.claude.com/en/docs/claude-code) in
each environment you use. If it isn't there, claude-mux offers to run the
official installer for you.

claude-mux updates itself. It checks GitHub once a day (Settings ›
Updates); **Update and restart** replaces the app and brings every tab
back.

## Using it

- **New tab**: the **+** at the top of the sidebar offers New Claude (⌥N),
  New terminal (⌥T), New browser tab (⌥B) and New group (⇧⌥N), next to
  the selected tab; the keys work without the menu, and ⌘T makes the kind
  you made last. Right-click an environment or a group for one inside it.
  - **Claude** asks for a name and a directory (Tab completes it, from
    that environment). The startup message and the `claude` arguments
    repeat your last Claude tab; `--dangerously-skip-permissions` and
    `--chrome` are checkboxes. Starting claude where it isn't installed
    offers its official installer.
  - **Terminal**: a name and a directory; it opens your login shell, or a
    command you set in Tab settings (`make watch`).
  - **Browser tab**: a name and an address, opened **from the tab's
    environment**: in an SSH or Docker environment `localhost` is that
    machine's, so a dev server there needs no port forwarding. Back
    (⌘[), forward (⌘]), reload (⌘R; with Shift, a hard reload that skips
    the browser's cache), the address and Open in your default browser
    are on the line above the page.
- **claude typed in a terminal tab** makes the tab Claude's while it runs:
  its glyph and states, working while claude prints and ready when it is
  quiet. The terminal runs your `$SHELL` untouched; it only carries the
  tab's hooks file as `$CLAUDE_MUX_HOOKS`, so `claude --settings
  "$CLAUDE_MUX_HOOKS"` (or an alias of yours) gives the tab claude's real
  states, its name and its notifications. On native Windows a terminal
  can't tell what runs in it: it doesn't show working, a claude typed
  there shows only with its hooks (`$env:CLAUDE_MUX_HOOKS` in
  PowerShell), and a new shell doesn't follow the old one's folder.
- **The glyph**: its shape is what runs (Claude a circle, a terminal and a
  browser tab their icons), its colour how it is:
  - blue: working (a terminal: a command is running; a page: loading)
  - green: ready for your next prompt
  - grey: a terminal at its prompt, a page loaded
  - a halo: look at me. Green: finished, or changed, while you weren't
    looking, until you open it; amber: needs you (a permission prompt or a
    question)
  - dim grey: exited, and Enter in its terminal starts it again

  A folded group shows its most urgent tab's state as a dot. The window
  title and the Dock icon count the Claude tabs that wait; terminals and
  pages never notify.
- **Tabs from inside a tab**: `"$CLAUDE_MUX_BIN" tab list | info | new |
  close | rename | note | move | set | restart | send | screen | group …`
  manages the tabs of that tab's environment, from a script or by hand.
  Every Claude tab loads a small plugin (`--plugin-dir`, for that session
  only) whose skill teaches claude the same commands, so you can ask it to
  "open a terminal tab and run the tests there" or to hand a prompt to
  another Claude tab and read its answer. Only tabs of the same environment;
  `tab --help` lists them all.
- **Notes**: `tab note self "TEXT"` shows TEXT after a tab's name,
  `name (TEXT)`, without renaming it. claude-mux gives a note no meaning;
  one way to use it is the [tab-state](https://github.com/askolesov/public-skills/tree/main/tab-state)
  skill, with which a task tab keeps its note at where it stands (⏳ working,
  👀 waiting on someone, 🙋 needs you, 🔴 stuck, ✅ done).
- **Tab settings** (… above the terminal, ⌘I, or right-click a tab): for
  Claude its directory, startup message and arguments, for a terminal its
  directory and shell, for a browser tab its address. Saving a new
  directory, arguments or shell restarts the tab (claude continues its
  conversation); a new startup message waits for the tab's next start.
- **Renaming** a tab: F2, a double-click, Rename, or its name in Tab
  settings. A Claude tab's new name goes to claude as `/rename` once it is
  ready for a prompt (anything half-typed in its prompt is cleared), and
  so does a terminal's while a claude typed there sends its hooks; claude's
  own name for the session comes back to the tab.
- **Right-click** any row for what it can do. A tab: Tab settings, Rename,
  Duplicate, Move to…, then Restart (Restart shell; for a browser tab
  Reload, Hard reload, Copy address, Open in default browser), Close. A
  group: the New items, Rename, Collapse, Delete. An environment: the New items,
  Reconnect, Environment settings, Remove. The Menu key or ⇧F10 opens it
  from the keyboard.
- **Groups** hold tabs and other groups, as deep as you like. Make one
  with ⇧⌥N, from the + menu, a right-click or Jump; it starts
  named "New group" for you to type over, and Esc takes it back. Fold
  groups and environments by their chevrons. Rename them with F2 or a
  double-click. Deleting a group moves what it held up a level; no tab is
  closed.
- **Moving**: drag a tab or a group onto a group to put it inside, or
  between rows. The line shows where it lands, and its left edge the
  level: drag left or right to change it. Move to… puts a tab in any
  group.
- **Files**: drop a file on the terminal, or paste one or a screenshot,
  and its path is typed in for claude to attach. On a local tab in the Mac
  app that is the file's own path; elsewhere the file is copied to the
  tab's environment first, so this works on SSH hosts and in containers
  too.
- **Tab rows** (Settings › General): Compact, the default, shows only
  each tab's name; Detailed adds its directory, or a page's address,
  under it. Drag the sidebar's right edge to make it wider (200–480 px);
  double-click it to reset.
- **Updates** (Settings › Updates): checks daily or weekly, or when you
  ask. Two channels: *Stable*, and *Release candidate*, which also offers
  RCs (and moves on to a stable that comes out after them). Pick any
  release of the channel: newer updates, older goes back, with your tabs
  as they are; going back pauses automatic updates. The two versions
  before the current one are kept, so going back to them needs no
  download. The first window after an update shows what's new in it,
  once; What's new in Settings › Updates shows it again.
- **Environments**: **Connect environment**, under the last one, adds one.
  You can add:
  - an SSH host (it must accept your key without a password prompt)
  - a running Docker container
  - a WSL distro

  Drag their headers in the sidebar to reorder them.
- **Keys** (Ctrl for ⌘ on Windows and Linux; in a browser, rather than
  the app's window, the browser keeps ⌘T, ⌘W, ⌘N, ⌘1–9 and ⌃Tab):

  | Key | Does |
  |---|---|
  | ⌥N / ⌥T / ⌥B | New Claude / terminal / browser tab, next to this one |
  | ⇧⌥N | new group next to this one |
  | ⌘T | a new tab of the kind you made last |
  | ⌘K | jump to a tab, or an action |
  | ⌘I | Tab settings |
  | ⌘W | close the tab (asks first: always, only while it works, or never, per Settings; *Don't ask again* sets Never); in a browser tab's page it does nothing, so click the sidebar first |
  | ⌘1–8, ⌘9 | go to tab 1–8, the last tab |
  | ⌃Tab / ⌃⇧Tab | next / previous tab |
  | ⌘⇧↑ / ⌘⇧↓ | move a row up / down in its group |
  | ⌘R, ⇧⌘R, ⌘[ / ⌘], ⇧⌘C | a browser tab: reload, hard reload, back / forward, copy the address |
  | ↑↓←→, Enter, F2, ⌫ | in the sidebar: move, fold, open, rename or delete a group |
  | Menu key, ⇧F10 | in the sidebar: the row's menu |
  | ⌘N | a new window: another tab on another screen |
  | ⌘, | Settings |
  | ⌘Q | quit (Mac) |
  | ⇧↵ | newline in the prompt |
  | Ctrl+C with a selection, Ctrl+Shift+C | Windows, Linux: copy (⌘C on a Mac) |
  | Ctrl+V, Ctrl+Shift+V | Windows, Linux: paste (⌘V on a Mac) |

- **Windows**: ⌘N (or New window in Jump) opens another window, each with
  its own tab; they all show the same tabs live. With more than one open,
  each shows which it is beside the name: 1/2, 2/2. The app quits with the last.
- **No window**: `claude-mux -headless -open` serves the page in your
  browser instead, until you stop it. The page's address carries a key
  that is new on every start, and the page can't reach claude-mux
  without it: a bookmark of `http://127.0.0.1:7777` won't do. Running
  `claude-mux -headless -open` again opens the running one's page.

Everything claude-mux keeps is in `~/.claude-mux/`, in each environment:
`hub.json` on your machine, `backend.json` (the tabs) wherever tabs run.

## Building from source

Go 1.27.4 or newer. The hub's window needs cgo and the system web view.

```sh
scripts/restart.sh        # build the hub and every backend, restart a dev hub on :7777
scripts/check.sh          # every check CI runs: gofmt, vet, golangci-lint, ESLint, tests, -race, govulncheck
scripts/macapp.sh v0.0.0 out   # build claude-mux.app
```

The checks need [golangci-lint](https://golangci-lint.run) 2.x and Node,
for ESLint (`npm install` once).

A development build installs the backends you built (`-backend-dir`)
instead of downloading them, and doesn't update itself. Releases are made by
pushing a `v*` tag; CI runs every check, builds everything and publishes it.
