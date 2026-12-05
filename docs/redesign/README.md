# UI design

agent-mux keeps Claude sessions, terminals and browser tabs in one window,
in one tree. The page stays a simple tool: tabs, the live terminal or page,
and nothing that says the same thing twice. This is the concept behind the
mockups in [`mockups/`](mockups/) and on the design canvas
(https://claude.ai/artifact/6b129ec8-cb4b-4863-8820-b70f02942f5a).
Every screen is also in [`screenshots/`](screenshots/).

![agent-mux, dark](screenshots/main-dark.png)

![agent-mux, light](screenshots/main-light.png)

## Principles

- **One signal per fact.** A tab's state is its glyph's colour. No pill,
  badge or label repeats it.
- **Details live where they are asked for.** Branch, directory, address,
  session id, args are in the header line or in Tab settings, not on every
  row.
- **Settings for the window, Tab settings for a tab.** No right-click-only
  features: everything in a context menu also has a visible place or a key.
- **Every "New" has a key**, and the + menu and right-click offer the same
  list.
- Two themes, dark and light (Auto follows the system); one accent; Inter
  for the UI, JetBrains Mono for the terminal, paths and addresses.

## Tab kinds

Three kinds of tab live in the same tree:

| Kind | What runs | States |
|---|---|---|
| **Claude** | the `claude` CLI in a terminal | working, ready, ready and not seen, needs you, exited |
| **Terminal** | your default shell (or a command from Tab settings) | running, idle, changed while away, exited |
| **Browser** | a web page, opened from that tab's environment | loading, loaded, changed while away (a dev server reloaded it), closed |

A browser tab opens the address **from its environment**: in an SSH or
Docker environment `localhost` is that machine's localhost, so a dev server
there is reachable without port forwarding.

**Claude in a terminal.** When you type `claude` in a terminal tab, the
tab shows Claude's glyph and states for as long as claude runs there, and
goes back to the terminal glyph when it exits. The header adds *· claude in
a terminal*. Which Claude-tab actions work in that case (startup message,
arguments, resume) is decided in the implementation; whatever can't work
is greyed out in the menus. Mockup `ClaudeInTerminal.dc.html`.

**Claude not installed.** The kinds don't depend on each other: an
environment without claude still runs terminal and browser tabs. The first
*New Claude* there asks to install it (*Claude isn't installed on
build-box*: the official installer command, *Check again*, *Install*).
Mockup `MissingAgent.dc.html`.

## Tab glyphs

![Tab glyphs](screenshots/glyphs.png)

One 14 px glyph per kind; its **colour is the state**:

- **Claude**: a plain filled circle (10 px). Our own shape: Anthropic's
  Claude logo is a trademark and needs their written permission, and
  recolouring it for states isn't allowed even then. "Claude" is used as a
  plain word in labels, which is allowed.
- **Terminal**: Material Symbols *terminal*, rounded, filled.
- **Browser**: Material Symbols *public* (a globe), rounded, filled.

Material Symbols are Google's, under the Apache-2.0 licence: ship its
notice with the app's licences. The paths, converted to the 14-unit grid,
are in `Main.dc.html` (`SHAPES`).

| State | Colour (dark / light) |
|---|---|
| Working / loading / running | blue `#7AA2F7` / `#2F5FD0` |
| Ready (Claude) | green `#4FD18B` / `#1F9D5C` |
| Idle, loaded (terminal, browser) | grey `#8A92A2` / `#626A7A` |
| **Not seen yet** (finished or changed while you looked elsewhere) | green, with a soft green halo of the same shape |
| Needs you (Claude only: permission, question) | amber `#F5B14C` / `#B86F0A`, with a soft amber halo |
| Exited / closed | the same shape **filled** in dim grey `#454C5A` / `#C9CED8`, grey name |

One rule: **a halo means "look at me"**. Amber when claude waits for you,
green when something finished or changed and you haven't seen it. Opening
the tab clears it. A glyph is never drawn as an empty outline. Names are
not bolded for status; only the selected tab is. A collapsed group shows
the colour (and halo) of its most urgent tab.

The window title still counts what waits: `(2) agent-mux`.

## Icon

![Icon](screenshots/icon.png)

Stacked terminals: three windows, the front one with a `>_` prompt and an
accent outline. Files in [`assets/icon/svg/`](../../assets/icon/svg/):

- `icon.svg`: the app icon (`.app`, `.exe`, release page), dark tile. Used
  in both themes, so the app looks the same everywhere.
- `icon-light.svg`: light tile, for places that need one (light docs,
  README badges).
- `icon-small.svg`: 16–24 px (favicon, sidebar mark, window title): two
  layers and heavier strokes so it stays readable.

The favicon gets a dot when something waits: amber when a tab needs you,
green when one finished unseen (the same rule as the tab glyphs). Mockup
`Icon.dc.html`.

## Themes

The same names in both; mockup `Main.dc.html` takes `theme`
(`dark` / `light`), `Light.dc.html` shows light.

| Token | Dark | Light | Used for |
|---|---|---|---|
| `bg` | `#0F1115` | `#FFFFFF` | page, header |
| `panel` | `#14171C` | `#F6F7F9` | sidebar |
| `line` | `#252A33` | `#E3E6EB` | borders |
| `field` | `#1B1F26` | `#ECEEF2` | inputs, Jump field, address bar |
| `sel` | `#232834` | `#E2E7F0` | selected tab |
| `term` | `#0B0D10` | `#FBFBFC` | terminal background |
| `text` | `#E6E8EC` | `#1D2129` | main text |
| `text2` | `#C4C9D3` | `#3D4452` | secondary text |
| `muted` | `#8A92A2` | `#626A7A` | labels, paths, idle glyphs |
| `accent` | `#7AA2F7` | `#2F5FD0` | links, primary button, focus, resize edge |
| `accentSoft` | `#1B2233` | `#E8EEFB` | update notice |
| `working` | `#7AA2F7` | `#2F5FD0` | glyph |
| `ready` | `#4FD18B` | `#1F9D5C` | glyph |
| `needs` | `#F5B14C` | `#B86F0A` | glyph, env problem |
| `exitedFill` | `#454C5A` | `#C9CED8` | exited glyph |

The light status colours are darker so the glyphs stay readable on white.
The terminal theme is separate (Settings › General › Appearance) and
defaults to matching the page.

## Main window

Mockups: `Main.dc.html` (compact rows, the default), `Detailed.dc.html`,
`Light.dc.html`, `BrowserTab.dc.html`, `ClaudeInTerminal.dc.html`,
`SidebarResize.dc.html`.

Tabs live in the left sidebar only. There is no tabs-on-top layout: a
terminal rarely needs the full width, the height matters more, and the tree
(environments, nested groups, two-line rows) doesn't fit a horizontal
strip.

**Sidebar**

- Top row: logo mark, `agent-mux` (with `2/3` when several windows are
  open), **+** (the New menu), settings.
- **Width.** 260 px to start. Drag its right edge to resize (200–480 px);
  the edge lights up in the accent colour and shows the width while you
  drag; double-click resets it. The width is remembered. Content never
  widens it: long names truncate, and inline fields (rename, new group) fit
  inside. It never collapses to icons, because without names you can't tell
  the sessions apart. The edge is an ARIA `separator` and takes ←/→.
- **Jump to tab ⌘K**: the only search; opens the switcher.
- **Environment header**: a collapse chevron, the name (details and
  latency on hover), the kind in muted text (`this Mac`, `ssh`, `docker`).
  **Calm when fine**: nothing else while it is connected. Only when
  something is wrong an amber dot appears on the right, and a line under
  the header says what and what to do: *No claude · Install · Look again*,
  or the error · *Reconnect*. Folded, the header shows the state word
  instead (`no claude`, `disconnected`). Connecting: a grey dot that
  pulses.
- **The tree** (see *Tab tree*): environments at the top, then groups and
  tabs, groups nesting to any depth.
- **Tab row**: the glyph and the name (plus ↻ when it has a startup
  message). Settings › *Tab rows* switches between **Compact** (one line,
  the default) and **Detailed** (a second line in small mono: the
  directory, or the address for a browser tab).
- **Connect environment**: a plain muted row after the last environment.
- At the bottom, only when a release is out: *0.9.3 is out · Update and
  restart*.

**Above the content**: one compact line, 36 px:

- Claude and terminal tabs: the name, then
  `env / group / subgroup · directory · branch` in mono, and **…** (Tab
  settings).
- Browser tabs: the name, `env / group`, then **back** (⌘[), **forward**
  (⌘]), **reload** (⌘R; *stop* while loading), the **address** (editable,
  mono; Enter goes), **open in your default browser**, and **…**. While a
  page loads, a 2 px blue bar runs under the line.

No status pill: the glyph already says it.

**Content** fills the whole area under that line, edge to edge: a
terminal on the `term` background, or the page.

## Tab tree

Mockups: `Main.dc.html`, `PlusMenu.dc.html`, `ContextMenu.dc.html`,
`NewGroup.dc.html`, `RenameTab.dc.html`, `TabMenuBrowser.dc.html`,
`TabMenuTerminal.dc.html`.

**Model.** Three kinds of node:

| Node | Lives in | Holds |
|---|---|---|
| Environment | the root | groups and tabs |
| Group | an environment or a group | groups and tabs |
| Tab (Claude, terminal or browser) | an environment or a group | nothing (a leaf) |

Groups and tabs mix in one user-defined order. Stored flat, one record per
node: `{id, kind, parent, order, name, …}` (a tab also has `tabKind`:
`claude` / `term` / `browser`, and a browser tab its `url`), with `order` a
sortable key (fractional index, e.g. `"a0"`, `"a0V"`), so a move or
reorder rewrites one record. Moving a group moves everything in it.
Today's `group` string on a tab becomes a group node once, on upgrade.

**Rows.** One shape per kind, the same at every depth:

- Environment: chevron · name · kind (an amber dot and a state only when
  something is wrong)
- Group: chevron · name (collapsed: also the most urgent colour inside and
  the tab count)
- Tab: glyph · name / directory or address

Each level indents 16 px, with a thin guide line under each group's
chevron.

**Adding.** No + on rows. New nodes come from:

- **The sidebar's +**: *New Claude* ⌥N, *New terminal* ⌥T, *New browser
  tab* ⌥B, then *New group* ⇧⌥N. Each creates right where you are: in the
  same environment and group as the current tab, just below it. The keys
  work without opening the menu.
- **Right-click** (or the Menu key / ⇧F10) on any row:
  - environment: the four *New* items · *Reconnect, Environment
    settings…* (and *Install claude…* when it has none) · *Remove
    environment* (not for this machine)
  - group: the four *New* items · *Rename (F2), Collapse / Expand* ·
    *Delete group (⌫)*
  - Claude tab: *Tab settings… (⌘I), Rename (F2), Duplicate, Move to…* ·
    *Restart* (*Resume* once it has exited), *Close tab (⌘W)*
  - terminal tab: the same, with *Restart shell*
  - browser tab: the same first four · *Reload (⌘R), Copy address (⇧⌘C),
    Open in default browser* · *Close tab (⌘W)*

  *New …* there creates inside the row you clicked (for a tab: next to it,
  in its group).
- **New Claude / terminal / browser tab** opens the New tab dialog aimed
  at that place. Enter starts it; the tab appears selected.
- **New group** has no dialog: the row appears at the end of that
  container with *New group* selected in an inline field; Enter keeps it,
  Esc removes it.

**Renaming.** Any tab, group or environment is renamed in place: F2,
double-click, or *Rename*. For a Claude tab the name is sent as `/rename`
and comes back from the session; terminal and browser names are kept by
agent-mux.

**Collapsing.** The chevron (or ←/→) collapses a container. A collapsed
group keeps one summary: the most urgent state inside (needs you > not
seen > working > ready > exited) and how many tabs it holds.

**Moving.** Drag any tab or group onto a group or environment (into it, at
the end) or between rows (a line shows the drop point; its left edge shows
the depth). A group can't go into its own descendants. Without a mouse:
*Move to…* and ⌘⇧↑/↓.

**Other actions**: delete group (its contents move up to the parent; no
tab is closed by deleting a group), close tab (⌘W).

**Closing a tab.** Mockups `CloseTab.dc.html`, `CloseTabChecked.dc.html`.
Whether ⌘W asks first follows Settings › General › *Ask before closing a
tab*: **Always** (the default), **Only while working**, or **Never**. The
question is a small 400 px dialog: *Close rpc-gateway?*, one line on what
closing does (*Claude is still working here. Closing stops it; the
conversation is kept, so you can resume it later.*), a **Don't ask again**
checkbox, then *Cancel* and a red **Close tab**. Ticking the box shows *You
can turn it back on in Settings › General.* and, on Close, sets the setting
to Never.

**Keyboard and accessibility.** The sidebar is an ARIA `tree`; rows are
`treeitem`s with `aria-level` and, for containers, `aria-expanded`. ↑/↓
move, → expands or steps in, ← collapses or steps out, Enter opens,
Home/End jump, typing a name jumps to it. Past four levels the indent stops
growing and only the guides show the depth.

## Dialogs

New tab, Tab settings, Environment settings, Connect environment and
Settings are one family: a 440 px modal with the same header (title, muted
subtitle), the same fields, and a footer with context or a quiet red action
on the left, *Cancel* and the one primary button on the right (Settings
applies each change at once, so it has only ×).

### New tab

Mockups: `NewTab.dc.html` (Claude), `NewBrowser.dc.html`. A switch at the
top, **Claude · Terminal · Browser**, preselected from what you chose; the
title follows it (*New Claude*, *New terminal*, *New browser tab*). The
group isn't asked: it comes from where you clicked (subtitle *in local /
api / payments*).

- **Claude**: *Name* (empty, the folder name as placeholder), *Directory*
  (the last one used **in that environment**; completes paths through that
  environment; the folder button only for this machine), then two folded
  rows: *Startup message* (a switch; on, a text box) and *Arguments*
  (summary `skip permissions · chrome` while closed; open: a text field
  and the `--dangerously-skip-permissions` and `--chrome` checkboxes; a
  checkbox disappears if its flag is typed). Everything below Name repeats
  the last Claude tab; the footer says so. *Start*.
- **Terminal**: *Name* and *Directory*; footnote *Opens your default
  shell*. *Start*.
- **Browser**: *Name* (placeholder from the address) and *Address*
  (placeholder `http://localhost:3000`), with *Opened from this
  environment, so localhost is its localhost.* *Open*.

### Tab settings

Mockups: `TabSettings.dc.html` (Claude), `TabSettingsTerminal.dc.html`,
`TabSettingsBrowser.dc.html`. From **…** in the header, *Tab settings…*,
or ⌘I. Subtitle `env / group · kind` (Claude adds the session id). *Close
tab* on the left, in red.

- **Claude**: Name, Directory, Startup message, Arguments. Changing
  directory or arguments shows *Saving restarts claude in this tab. The
  conversation continues where it was.* and the button becomes *Save and
  restart*. The startup message just saves.
- **Terminal**: Name, Directory, **Shell** (empty: your default shell; or
  a command such as `bash -l` or `make watch`). Changing directory or
  shell: *Saving restarts the shell in this tab. What runs there now is
  stopped.* · *Save and restart*.
- **Browser**: Name and **Address** (*Opened from local, so localhost is
  this Mac.*). Changing it: *Save and open*.

### Settings

Mockups: `Settings.dc.html` (General), `SettingsCloseNever.dc.html`,
`SettingsUpdates.dc.html`,
`SettingsChannelRc.dc.html`, `SettingsGoBack.dc.html`,
`SettingsUpToDate.dc.html`, `SettingsStableAfterRc.dc.html`. The gear, or
⌘,. Two tabs under the title, **General** and **Updates** (a small blue dot
on Updates while there is something to update to). A fixed footer: state
folder and *Open log*.

**General**:

- **Appearance**: Theme (Auto / Light / Dark), Terminal colours, Terminal
  scroll bar (off by default), Terminal font size, Tab rows (Detailed /
  Compact).
- **Tabs**: *Ask before closing a tab*, a picker: Always / Only while
  working / Never, with a hint under it (*For every tab*, *Only when the
  tab is busy*). Set to Never by *Don't ask again*, the row is lightly
  highlighted and says *Off since you chose "Don't ask again"*, so it is
  easy to find and undo (mockup `SettingsCloseNever.dc.html`). Then
  Startup message for every Claude tab (a switch; on, a text box, sent
  before each tab's own).
- **Notifications**: When a tab needs me, When a tab finishes, Only while I
  am in another window.

**Updates**, the same section style as General:

- **Version**
  - *Installed*: the version (mono, with an amber **RC** tag on a release
    candidate) · *checked 14:20* · *Check now*.
  - *Channel*: **Stable** (*Stable releases only*) or **Release candidate**
    (*All releases, RCs included*). The RC channel lists every release,
    stable ones too, newest first: when a stable comes out after the last
    RC it is the newest there as well, so nobody is left behind on an RC.
  - *Version*: that channel's releases; the newest is preselected and marked
    *latest*, yours *installed*. Switching the channel reloads the list.
  - One line on what will happen, and one button named for it:
    - **Update to 0.9.3** (blue): *Restarts the app; your tabs keep
      running.* · *What's new*
    - **Install 0.9.4-rc.2** (blue): *A release candidate, may have rough
      edges. Restarts the app.* · *What's new*
    - **Go back to 0.9.1** (amber outline): *Restarts on 0.9.1. Tabs and
      sessions stay; automatic updates pause.*
    - nothing to do: no button, *You're on the latest stable version.*
- **Automatic updates**: *Check for updates automatically*; *How often*
  (Daily / Weekly, greyed out while off).

No card, no extra confirmations: the button's name says what it does. The
dot on the Updates tab shows only while the channel has something newer
than what's installed. Going back downloads the older build if it isn't
kept locally.

Environments are managed in the tree, and new tabs repeat the last one, so
neither has settings here.

### What's new

Mockup: `WhatsNew.dc.html`. Shown **once**, the first time the window
opens after an update (not on a fresh install, not after going back). A
480 px dialog over the window, in the same family:

- the app icon, **What's new in 0.9.3**, and *Updated from 0.9.2 today,
  14:32 · your tabs kept running*;
- up to three highlights, each a small icon, a bold line and one sentence;
- one line for the rest: *And 11 fixes, among them: …*;
- footer: *Something broke? Go back to 0.9.2* on the left (opens Settings ›
  Updates with the previous version picked), *All changes* (the full
  release notes), and **Got it**. Esc and × close it too.

The same dialog opens from *What's new* in Settings › Updates. Release
notes ship inside the build, so it works offline.

### Connect environment

Mockup: `ConnectEnv.dc.html`. Kind as a segmented control (*SSH host*,
*Docker container*, and *WSL distro* on Windows), then the target with its
hint (for SSH: *host, user@host or an alias from ~/.ssh/config. It must
take your key without a password prompt.*), and Name (defaults to the
target). *Cancel*, *Connect*.

### Environment settings

Mockup: `EnvSettings.dc.html`. Name (this machine keeps its own), then
facts: Status (with latency), Platform, Claude (version and path, or *not
installed · Install*), Tabs. *Remove* on the left in red (not for this
machine), *Cancel*, *Save*.

## Jump (⌘K)

Mockup: `Jump.dc.html`. Fuzzy search over tabs of every kind, waiting tabs
first, with the same glyphs and the state in words (*Needs you*, *Done,
unseen*, *Working*, *Loading*, *Loaded*, *Exited*); then actions: *New
Claude* ⌥N, *New terminal* ⌥T, *New browser tab* ⌥B, *New group* ⇧⌥N, *New
window* ⌘N, *Tab settings* ⌘I, *Settings* ⌘,. ↑↓ move, ↵ open, ⌘⌫ closes
the tab, esc closes the list.

## Shortcuts

| Key | Does |
|---|---|
| ⌥N / ⌥T / ⌥B | New Claude / terminal / browser tab, next to the current tab |
| ⇧⌥N | New group |
| ⌘K | Jump |
| ⌘I | Tab settings |
| ⌘, | Settings |
| ⌘W | Close tab |
| F2 | Rename |
| ⌘R | Reload (browser tab) |
| ⌘[ / ⌘] | Back / forward (browser tab) |
| ⇧⌘C | Copy address (browser tab) |
| ⌘⇧↑ / ⌘⇧↓ | Move within the parent |

## Not now

- **Split view**: later.
- **Tabs on top**: dropped on purpose (see *Main window*).
- **Codex tabs**: dropped in favour of plain terminal and browser tabs.
- Details side panel, filter chips, per-row branch lines, ⌥ number hints and
  a bottom status bar were tried and dropped as noise.
- Open questions, left as they are for now: the app icon is close to the
  terminal glyph; state is told mostly by colour, so a pulse while working
  and the state word in a tooltip may help colour-blind users.

## The mockup files

`mockups/*.dc.html` are artboards of the design canvas, and
`mockups/canvas.json` is its layout. They need the canvas runtime
(`support.js`), so open them on the canvas
(https://claude.ai/artifact/6b129ec8-cb4b-4863-8820-b70f02942f5a) rather
than in a browser. `Main` is the window; most others import it with props
(`theme`, `rows`, `contextMenu`, `newGroupIn`, `plusMenu`, `renameTab`,
`resizing`, `activeTab`) or draw a dialog over it. `TabSettings` and
`NewTab` take `kind`; `Settings` takes `page`, `closeAsk`, `channel`, `installed`,
`version` and `stableOut`.

In the canvas's order:

| Row | File | Shows | Screenshot |
|---|---|---|---|
| Main window | `Main.dc.html` | the window, dark, compact rows | [main-dark](screenshots/main-dark.png) |
| | `Detailed.dc.html` | detailed rows | [detailed](screenshots/detailed.png) |
| | `Light.dc.html` | light theme | [main-light](screenshots/main-light.png) |
| | `SidebarResize.dc.html` | resizing the sidebar | [sidebar-resize](screenshots/sidebar-resize.png) |
| | `BrowserTab.dc.html` | a browser tab, loading | [browser-tab](screenshots/browser-tab.png) |
| | `ClaudeInTerminal.dc.html` | claude started in a terminal tab | [claude-in-terminal](screenshots/claude-in-terminal.png) |
| | `Jump.dc.html` | Jump (⌘K) | [jump](screenshots/jump.png) |
| Creating | `PlusMenu.dc.html` | the + menu | [plus-menu](screenshots/plus-menu.png) |
| | `ContextMenu.dc.html` | right-click on a group | [context-menu](screenshots/context-menu.png) |
| | `NewTab.dc.html` | New Claude | [new-tab](screenshots/new-tab.png) |
| | `NewBrowser.dc.html` | New browser tab | [new-browser](screenshots/new-browser.png) |
| | `NewGroup.dc.html` | a new group named in place | [new-group](screenshots/new-group.png) |
| Managing a tab | `RenameTab.dc.html` | renaming in place | [rename-tab](screenshots/rename-tab.png) |
| | `TabMenuBrowser.dc.html` | right-click on a browser tab | [tab-menu-browser](screenshots/tab-menu-browser.png) |
| | `TabMenuTerminal.dc.html` | right-click on a terminal tab | [tab-menu-terminal](screenshots/tab-menu-terminal.png) |
| | `TabSettings.dc.html` | Tab settings, Claude, with the restart notice | [tab-settings](screenshots/tab-settings.png) |
| | `TabSettingsTerminal.dc.html` | Tab settings, terminal | [tab-settings-terminal](screenshots/tab-settings-terminal.png) |
| | `TabSettingsBrowser.dc.html` | Tab settings, browser | [tab-settings-browser](screenshots/tab-settings-browser.png) |
| | `CloseTab.dc.html` | closing a tab: the confirmation | [close-tab](screenshots/close-tab.png) |
| | `CloseTabChecked.dc.html` | "Don't ask again" ticked | [close-tab-checked](screenshots/close-tab-checked.png) |
| Settings and updates | `Settings.dc.html` | Settings › General | [settings](screenshots/settings.png) |
| | `SettingsCloseNever.dc.html` | General, closing set to Never | [settings-close-never](screenshots/settings-close-never.png) |
| | `SettingsUpdates.dc.html` | Updates: an update is out | [settings-updates](screenshots/settings-updates.png) |
| | `SettingsChannelRc.dc.html` | Updates: Release candidate channel | [settings-channel-rc](screenshots/settings-channel-rc.png) |
| | `SettingsGoBack.dc.html` | Updates: going back to an older version | [settings-go-back](screenshots/settings-go-back.png) |
| | `SettingsUpToDate.dc.html` | Updates: up to date | [settings-up-to-date](screenshots/settings-up-to-date.png) |
| | `SettingsStableAfterRc.dc.html` | Updates: on an RC, a newer stable is out | [settings-stable-after-rc](screenshots/settings-stable-after-rc.png) |
| | `WhatsNew.dc.html` | what's new, after an update | [whats-new](screenshots/whats-new.png) |
| Environments | `ConnectEnv.dc.html` | Connect environment | [connect-env](screenshots/connect-env.png) |
| | `EnvSettings.dc.html` | Environment settings | [env-settings](screenshots/env-settings.png) |
| | `MissingAgent.dc.html` | Claude not installed | [missing-agent](screenshots/missing-agent.png) |
| Icon and glyphs | `Icon.dc.html` | the icon, small sizes, favicon dots | [icon](screenshots/icon.png) |
| | `Glyphs.dc.html` | the three tab glyphs in every state | [glyphs](screenshots/glyphs.png) |
