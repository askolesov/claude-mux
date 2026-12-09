---
name: tabs
description: Use when the user asks to open, close, rename, move, restart, switch to or list tabs in claude-mux (the window this session runs in), to make, rename or remove groups or flatten them, to show a note after a tab's name (where it stands), to read this tab's own info, to set or switch off a tab's startup message or change its settings (arguments, directory, command, address), to start another Claude, terminal or browser tab, to run something in a new terminal tab, to open a page in a browser tab, or to send a prompt to another tab and read what it printed. Only tabs of this environment.
---

# claude-mux tabs

This session runs in a claude-mux tab. `"$CLAUDE_MUX_BIN" tab …` manages the tabs of
this environment (this machine, or the SSH host or container this tab runs
in). Run it with the Bash tool, quoting the variable.

```
%USAGE%```

- `tab list` first, to see the tree and the ids; `*` is this tab.
  `tab info` is this tab alone (its name, note, group, session, settings).
- `tab note self "TEXT"` shows TEXT after this tab's name, `name (TEXT)`;
  `tab note self ""` clears it. The name itself is untouched.
  A page shown in a browser tab can set its own tab's note itself: there
  `window.claudeMux` is defined (and only there), and
  `window.claudeMux.note("3 open")` sets it (`""` clears it); check
  `window.claudeMux?.can?.note` first. `window.claudeMux.version` is the
  app's version.
- A new tab goes next to this one, in its group, unless --group or --top
  says otherwise; a terminal or Claude tab starts in this session's
  directory unless --cwd says otherwise.
- To give another Claude tab work: `tab send TAB "the prompt"`, then
  `tab screen TAB` (or its status in `tab list`: working, ready, needs-you)
  to follow it. Don't busy-wait: check again after a while.
- To reorganise: `tab move` places a tab or a whole group (no process
  restarts); `tab group delete` removes a group and lifts what it held one
  level up — the way to flatten nested groups.
- `tab set TAB --message "/some-skill"` makes a Claude tab send that prompt
  when its claude starts again and continues its conversation (after
  `tab restart`, an update or a reboot; a tab with no conversation yet starts
  without it); `--no-message` switches it off, `--message-on` back on.
- `tab restart self` ends this session's current turn; it comes back with
  its startup message, if it has one. Browser tabs can't be restarted.
- `tab activate TAB` switches the user's window to TAB and brings it to
  the front — only when the user asked to be taken there; it pulls them
  away from what they are looking at.
- Close a tab only when the user asked for it, or it is one you opened for
  a finished job; never close this tab (self) unless asked.
