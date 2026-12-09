const $ = (id) => document.getElementById(id);
const store = {
  get(k) { try { return localStorage.getItem(k); } catch { return null; } },
  set(k, v) { try { localStorage.setItem(k, v); } catch { /* storage blocked: nothing is kept */ } },
};
const isMac = /Mac/.test(navigator.platform);
const MOD = isMac ? "⌘" : "Ctrl+";

// The hub sends everything over one WebSocket (streamHub): the environments,
// each with its backend's state, which holds its tabs. Environments are
// known by their id; a name is only their label. A tab's key is
// "<environment id>/<tab id>".
let envs = [];                   // [{id, name, kind, target, state, platform, latency, step, error, backend: {claude, sessions, groups, defaultCwd}}]
let update = null;               // what the hub knows about updates
let hubSettings = null;          // {checkUpdates, everyDays, channel, startupMessage, page}
let hubVersion = "", hubPlatform = "", hubStateDir = "";
let hubKinds = [];               // the kinds of environment this machine can add
let hubDesktop = false;          // the page is in claude-mux's own window: the hub notifies, opens links and windows, badges the Dock (/hub/desktop)
let tabs = [];                   // every environment's tabs in sidebar order: {...session, env, key}
let selected = null;             // the selected tab's key
// The selection is per window: this window's own, or else the last one made
// in any window (a new window starts on it).
const selection = {
  get() { try { return sessionStorage.getItem("mux.selected"); } catch { return null; } },
  set(k) { try { sessionStorage.setItem("mux.selected", k); } catch { /* storage blocked */ } store.set("mux.selected", k); },
};
let pendingSelect = selection.get() || store.get("mux.selected"); // until its tab shows up
const terms = new Map();         // tab key -> {key, term, fit, ws, el, closed, retry}
const views = new Map();         // browser tab key -> its page (ensureView)
const lastStatus = new Map();    // tab key -> status, for notifications

// What a tab runs, as New tab and the menus name it.
const TAB_KINDS = ["claude", "terminal", "browser"];
const TAB_KIND_TEXT = { claude: "Claude", terminal: "Terminal", browser: "Browser" };
const newLabel = (kind) => ({ claude: "New Claude", terminal: "New terminal", browser: "New browser tab" })[kind];
// Every New has a key, which works without opening a menu.
const ALT = isMac ? "⌥" : "Alt+";
const SHIFT_ALT = isMac ? "⇧⌥" : "Shift+Alt+";
const SHIFT_MOD = isMac ? "⇧⌘" : "Ctrl+Shift+";
const NEW_KEYS = { claude: ALT + "N", terminal: ALT + "T", browser: ALT + "B" };
const GROUP_KEY = SHIFT_ALT + "N";
// claudeLike: the tab runs claude, its own or one typed in a terminal.
const claudeLike = (t) => t.kind === "claude" || !!t.runsClaude;
// Claude's frequent flags, offered as checkboxes under the arguments.
const FLAGS = ["--dangerously-skip-permissions", "--chrome"];
// flagsOf is the frequent flags a kind's tab offers: only Claude's has any.
const flagsOf = (kind) => (kind === "claude" ? FLAGS : []);
const FLAG_SHORT = { "--dangerously-skip-permissions": "skip permissions", "--chrome": "chrome" };
const KIND_TEXT = { local: "This machine", ssh: "SSH host", docker: "Docker container", wsl: "WSL distro" };

// ---------- page settings ----------
// Kept by the hub in hub.json (settings.page), so the app's window and a
// browser see the same; a copy in this browser paints the first frame.
const PAGE_DEFAULTS = {
  // Whether closing a tab asks first: always, working (only while the tab
  // is busy) or never; closeNeverByAsk says Never came from Don't ask again.
  closeAsk: "always", closeNeverByAsk: false,
  theme: "auto", termTheme: "auto", termSize: 13, termScrollbar: false, tabRows: "one",
  notifyNeeds: true, notifyReady: true, notifyAway: true,
  // What New tab starts from: the options of the last Claude tab started.
  lastTabs: {
    claude: { startup: false, message: "", args: "", flags: [...FLAGS] },
  },
  lastKind: "claude",
  // The directory of the last tab started, by environment id.
  lastCwd: {},
  // The address of the last browser tab opened, by environment id.
  lastUrl: {},
};
// PAGE_STEPS upgrade the page's settings, one version each, like the
// hub's and the backends' files, from PAGE_FIRST, the version v0.7.0 wrote:
// PAGE_STEPS[i] upgrades version PAGE_FIRST + i. Settings from before it
// are dropped for the defaults. Never remove or change a step once
// released: add the next one.
const PAGE_FIRST = 1;
const PAGE_STEPS = [
  // 1 → 2 (v0.7.12): compact tab rows by default. A page on Detailed was
  // asked once whether to switch; it stays on Detailed now.
  () => {},
  // 2 → 3 (v0.7.16): the last directory moves from this browser's storage,
  // which an OS reinstall or another browser doesn't have, to the hub.
  (p) => {
    p.lastCwd = { ...p.lastCwd };
    try {
      for (let i = localStorage.length - 1; i >= 0; i--) {
        const k = localStorage.key(i);
        if (!k?.startsWith("mux.lastCwd.")) continue;
        p.lastCwd[k.slice("mux.lastCwd.".length)] ??= localStorage.getItem(k);
      }
    } catch { /* storage blocked: nothing to move */ }
  },
  // 3 → 4 (v0.8): tabs have kinds; New tab repeats the last tab of its
  // kind.
  (p) => {
    if (p.lastTab) p.lastTabs = { ...PAGE_DEFAULTS.lastTabs, claude: p.lastTab };
    delete p.lastTab;
  },
  // 4 → 5 (v0.8): Ask before closing a tab is Always / Only while working /
  // Never; off used to mean asking only while the tab worked.
  (p) => {
    if (p.confirmClose === false) p.closeAsk = "working";
    delete p.confirmClose;
  },
  // 5 → 6 (v0.8): the question about compact rows is gone.
  (p) => { delete p.askCompact; },
];
const PAGE_VERSION = PAGE_FIRST + PAGE_STEPS.length;
function upgradePage(saved) {
  // None yet, or from before v0.7.0: the defaults.
  const p = (saved?.version || 0) < PAGE_FIRST ? {} : { ...saved };
  for (let v = p.version || PAGE_VERSION; v < PAGE_VERSION; v++) PAGE_STEPS[v - PAGE_FIRST](p);
  p.version = Math.max(p.version || 0, PAGE_VERSION);
  return { ...PAGE_DEFAULTS, ...p };
}
let page = upgradePage((() => { try { return JSON.parse(store.get("mux.page") || "{}"); } catch { return {}; } })());
let saving = null; // the settings changed here that the hub hasn't confirmed yet
let saveTimer = 0;
let hubSaved = null; // the settings as the hub last sent them

function setPage(patch) {
  page = { ...page, ...patch };
  store.set("mux.page", JSON.stringify(page));
  applyPage();
  saveSettings({});
}

// saveSettings sends the hub the settings changed here, a moment after the
// last change: only those, so what another window or the hub itself changed
// meanwhile stays (PUT /hub/settings changes the fields it names). The
// page's own settings go whole. Until the hub has answered, its state
// doesn't overwrite them here. One the hub refuses is dropped, and the
// window shows the hub's settings again: kept, it would go out with every
// later change and fail that too.
function saveSettings(patch) {
  hubSettings = { ...(hubSettings || {}), ...patch, page };
  saving = { ...saving, ...patch };
  clearTimeout(saveTimer);
  saveTimer = setTimeout(async () => {
    const sent = saving;
    if (!hubSettings.everyDays) { saving = null; return; } // the hub's settings haven't come yet
    const ok = await request("PUT", "/hub/settings", { ...sent, page }).then(() => true, (err) => {
      say(err.message); // not awaited: the window keeps following the hub while it shows
      return false;
    });
    if (saving === sent) saving = null; // else a change made meanwhile goes next
    else if (!ok) {
      for (const k of Object.keys(sent)) if (saving[k] === sent[k]) delete saving[k];
      if (!Object.keys(saving).length) saving = null;
    }
    if (!ok && !saving) {
      applyHubSettings();
      if ($("setDlg").open) renderSettings();
    }
  }, 300);
}

// applyHubSettings shows the settings as the hub last sent them, the page's
// own upgraded to this version (and saved back, if that changed them).
function applyHubSettings() {
  hubSettings = hubSaved;
  const saved = hubSaved?.page || {};
  page = upgradePage(saved);
  store.set("mux.page", JSON.stringify(page));
  if (!hubSaved?.page || saved.version !== page.version) saveSettings({});
  applyPage();
}

function applyPage() {
  if (page.theme === "auto") document.documentElement.dataset.theme = systemDark.matches ? "dark" : "light";
  else document.documentElement.dataset.theme = page.theme;
  document.body.classList.toggle("compact", page.tabRows === "one");
  document.body.classList.toggle("term-scrollbar", page.termScrollbar);
  const th = termTheme();
  for (const t of terms.values()) {
    t.term.options.theme = th;
    t.term.options.fontSize = page.termSize;
    t.el.style.background = th.background;
  }
  fitSelected();
  render();
}

// ---------- windows ----------
// Several windows can show this hub (New window). They find each other on a
// BroadcastChannel (hello on start, here every 2 s, bye on closing) and are
// numbered in the order they were opened, 1 to N with no gaps, so a later
// one moves down when an earlier one closes. A reload keeps its place. While
// more than one is open each shows "2/3" beside the name and "Window 2 of
// 3" in its title.
const winId = Math.random().toString(36).slice(2);
const winBorn = (() => {
  try {
    const kept = Number(sessionStorage.getItem("mux.windowBorn"));
    if (kept) return kept;
    sessionStorage.setItem("mux.windowBorn", String(Date.now()));
    return Number(sessionStorage.getItem("mux.windowBorn"));
  } catch { return Date.now(); }
})();
const peers = new Map(); // window id -> {born, seen}
const winChan = typeof BroadcastChannel !== "undefined" ? new BroadcastChannel("mux.windows") : null;
const announce = (type) => winChan?.postMessage({ type, id: winId, born: winBorn });
function winPlace() {
  let n = 1;
  for (const [id, p] of peers) if (p.born < winBorn || (p.born === winBorn && id < winId)) n++;
  return [n, peers.size + 1];
}
const winLabel = () => { const [n, of] = winPlace(); return of > 1 ? `Window ${n} of ${of}` : ""; };
function showWindowNo() {
  for (const [id, p] of peers) if (Date.now() - p.seen > 6000) peers.delete(id);
  const [n, of] = winPlace();
  $("winNo").textContent = of > 1 ? `${n}/${of}` : "";
  $("winNo").title = winLabel();
  $("winNo").hidden = of < 2;
  render();
}
if (winChan) {
  winChan.onmessage = ({ data }) => {
    if (data.type === "bye") peers.delete(data.id);
    else peers.set(data.id, { born: data.born, seen: Date.now() });
    if (data.type === "hello") announce("here");
    showWindowNo();
  };
  announce("hello");
  setInterval(() => { announce("here"); showWindowNo(); }, 2000);
  window.addEventListener("pagehide", () => announce("bye"));
}

// ---------- api ----------
// The hub's key: every request to the hub but the page's own files needs it
// (keyed in http.go). The window, or the browser, opens the page with it in
// the address (#key=…); the page takes it out of the address bar and keeps
// it for this window, reloads included.
const hubKey = (() => {
  // Framed (the hub refuses that, but the key is worth a second lock), the
  // page reads no key: the window's would let the frame drive the hub.
  if (window.top !== window) return "";
  const m = /^#key=([A-Za-z0-9]+)$/.exec(location.hash);
  if (m) {
    try { sessionStorage.setItem("mux.key", m[1]); } catch { /* storage blocked: this load only */ }
    history.replaceState(null, "", location.pathname + location.search);
    return m[1];
  }
  try { return sessionStorage.getItem("mux.key") || ""; } catch { return ""; }
})();
// hubWS is a WebSocket to the hub, with the key in its query: a WebSocket
// can't have headers of its own.
const hubWS = (path) => new WebSocket(`ws://${location.host}${path}?key=${encodeURIComponent(hubKey)}`);
// noKey says the page can't reach the hub: opened without its key (a
// bookmark), or with one from an earlier start of claude-mux.
let noKeyShown = false;
function noKey() {
  if (noKeyShown) return;
  noKeyShown = true;
  say("This page has no key to claude-mux, or one from an earlier start. Open claude-mux again (its app, or claude-mux -headless -open): it opens the page with its key.");
}
// request calls the hub with its key. Neither it nor streamLines follows a
// redirect: on this origin one would carry the method, the body and the key
// to another environment's API (the hub turns a backend's into 502 too).
async function request(method, url, body) {
  const headers = { "X-Claude-Mux-Key": hubKey };
  if (body) headers["Content-Type"] = "application/json";
  const res = await fetch(url, { method, headers, body: body ? JSON.stringify(body) : undefined, redirect: "error" });
  let data = null;
  try { data = res.status === 204 ? null : await res.json(); } catch { /* not JSON: the status says it */ }
  if (!res.ok) {
    const err = new Error(data?.error || res.statusText);
    err.data = data;
    err.status = res.status;
    throw err;
  }
  return data;
}
// api calls an environment's backend, through the hub.
const api = (env, method, path, body) => request(method, `/env/${encodeURIComponent(env)}${path}`, body);

// streamLines POSTs to url and hands each JSON line of the answer to onMsg
// as it comes.
async function streamLines(url, onMsg, body) {
  const headers = { "X-Claude-Mux-Key": hubKey };
  if (body) headers["Content-Type"] = "application/json";
  const res = await fetch(url, { method: "POST", headers, body: body ? JSON.stringify(body) : undefined, redirect: "error" });
  if (!res.ok) throw new Error((await res.json().catch(() => null))?.error || res.statusText);
  const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
  let buf = "";
  for (;;) {
    const { value, done } = await reader.read();
    if (done) return;
    buf += value;
    let i;
    while ((i = buf.indexOf("\n")) >= 0) {
      onMsg(JSON.parse(buf.slice(0, i)));
      buf = buf.slice(i + 1);
    }
  }
}

// ---------- helpers ----------
function ago(ts) {
  const s = Math.max(0, (Date.now() - new Date(ts).getTime()) / 1000);
  if (s < 60) return `${Math.floor(s)}s`;
  if (s < 3600) return `${Math.floor(s / 60)}m`;
  if (s < 86400) return `${Math.floor(s / 3600)}h`;
  return `${Math.floor(s / 86400)}d`;
}
// dayAndTime says when a time was: "today, 14:20", "yesterday, 9:05", or the date.
// shortWhen is a time of today ("14:20"), or a day ("3 Dec").
function shortWhen(ts) {
  const d = new Date(ts);
  return new Date().toDateString() === d.toDateString()
    ? d.toLocaleTimeString([], { hour: "2-digit", minute: "2-digit", hour12: false })
    : d.toLocaleDateString([], { day: "numeric", month: "short" });
}
function dayAndTime(ts) {
  const d = new Date(ts);
  const time = d.toLocaleTimeString([], { hour: "numeric", minute: "2-digit" });
  const days = Math.round((new Date().setHours(0, 0, 0, 0) - new Date(ts).setHours(0, 0, 0, 0)) / 86400000);
  if (days === 0) return `today, ${time}`;
  if (days === 1) return `yesterday, ${time}`;
  return `${d.toLocaleDateString([], { month: "short", day: "numeric" })}, ${time}`;
}
const esc = (s) => String(s ?? "").replace(/[&<>"]/g, (c) => ({ "&": "&amp;", "<": "&lt;", ">": "&gt;", '"': "&quot;" }[c]));
const home = (p) => String(p || "").replace(/^\/(Users|home)\/[^/]+/, "~");
const base = (p) => String(p || "").replace(/[/\\]+$/, "").split(/[/\\]/).pop();
// waiting: the tab waits for you. A terminal never does: its finished
// commands show in the tree only.
const waiting = (t) => claudeLike(t) && (t.status === "needs-you" || (t.status === "ready" && t.unseen));
// seenNot: finished, or changed, while you looked elsewhere (a green halo);
// a browser tab whose page reloaded by itself (a dev server) counts too.
const seenNot = (t) => (t.unseen && (t.status === "ready" || t.status === "idle")) || (t.kind === "browser" && !!views.get(t.key)?.fresh);
const tab = (key) => tabs.find((t) => t.key === key);
const env = (envId) => envs.find((e) => e.id === envId);
// envName is an environment's name, for the text that shows it.
const envName = (envId) => env(envId)?.name || envId;
const dead = (t) => t.status === "exited" || t.status === "stopped";
// backendOf is an environment's backend state, once its backend has sent one.
const backendOf = (envId) => env(envId)?.backend;
const sessionsOf = (envId) => backendOf(envId)?.sessions || [];
const groupsIn = (envId) => backendOf(envId)?.groups || [];
const groupOf = (envId, id) => groupsIn(envId).find((g) => g.id === id);
const hasClaude = (envId) => !!backendOf(envId)?.claude?.path;
// canStart: the environment can start a tab of kind; only a Claude tab
// needs claude.
const canStart = (envId, kind = "claude") => env(envId)?.state === "connected" && (kind !== "claude" || hasClaude(envId));
// health: ok (connected), problem (failed) or connecting. A missing claude
// isn't the environment's problem: it is asked about when a Claude tab starts.
function health(e) {
  if (e.state === "connected") return "ok";
  return e.state === "failed" ? "problem" : "connecting";
}
// envMeta is an environment's details, for its name's hover.
function envMeta(e) {
  const parts = [e.kind === "local" ? KIND_TEXT.local : `${KIND_TEXT[e.kind] || e.kind} ${e.target}`];
  if (e.platform) parts.push(e.platform.replace("-", "/"));
  if (e.state === "connected" && e.kind !== "local") parts.push(`${e.latency || "<1"} ms`);
  else parts.push(e.state === "failed" ? "disconnected" : e.state);
  return parts.join(" · ");
}
// kindLabel is the kind in muted text after an environment's name.
function kindLabel(e) {
  if (e.kind !== "local") return e.kind;
  return { darwin: "this Mac", windows: "this PC" }[hubPlatform.split("-")[0]] || "this machine";
}
// envWord is the state beside the dot, only when something is wrong; a
// folded environment shows it, an open one says it in its note.
function envWord(e) {
  return e.state === "failed" ? "disconnected" : "";
}
const CHEVRON = `<svg class="chev" width="12" height="12" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2.5" stroke-linecap="round" aria-hidden="true"><path d="m6 9 6 6 6-6"/></svg>`;
const PLUG = `<svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path d="M9 2v5M15 2v5M6 7h12v4a6 6 0 0 1-12 0zM12 17v5"/></svg>`;
// A tab with a startup message shows ↻.
// The text a startup message starts with when it is switched on empty.
const DEFAULT_STARTUP = "You were restarted, and whatever ran in the background (shells, watchers, servers) is gone. Continue the work, if any.";
const hasStartup = (t) => t.startupMessage?.enabled && t.startupMessage.message;

// ---------- the tree ----------
// An environment holds groups and tabs, a group the same, to any depth, in
// one order (each node's parent and order key, from its backend). Folding
// is per browser: "env:<environment id>" and "g:<environment id>/<group id>".
const collapsed = new Set((() => { try { return JSON.parse(store.get("mux.collapsed") || "[]"); } catch { return []; } })());
function setCollapsed(key, shut) {
  shut ? collapsed.add(key) : collapsed.delete(key);
  store.set("mux.collapsed", JSON.stringify([...collapsed]));
}
const byOrder = (a, b) => (a.order < b.order ? -1 : a.order > b.order ? 1 : 0);
// kids are a container's children in order: {group} or {tab}.
const kids = (envId, parent) => [
  ...groupsIn(envId).filter((g) => (g.parent || "") === parent).map((g) => ({ group: g, order: g.order })),
  ...tabs.filter((t) => t.env === envId && (t.parent || "") === parent).map((t) => ({ tab: t, order: t.order })),
].sort(byOrder);
// tabsUnder lists a container's tabs, all the way down, in tree order.
const tabsUnder = (envId, parent) => kids(envId, parent).flatMap((k) => (k.tab ? [k.tab] : tabsUnder(envId, k.group.id)));
// pathOf is the groups from the environment down to parent.
function pathOf(envId, parent) {
  const path = [];
  for (let g = groupOf(envId, parent); g; g = groupOf(envId, g.parent || "")) path.unshift(g);
  return path;
}
const placeOf = (envId, parent) => [envName(envId), ...pathOf(envId, parent).map((g) => g.name)].join(" / ");
const crumbOf = (t) => placeOf(t.env, t.parent || "");
// urgent is what a folded group shows: the most urgent tab's dot inside,
// ring and all.
function urgent(list) {
  for (const [st, has] of [["needs-you", (t) => t.status === "needs-you"], ["ready unseen", seenNot],
    ["working", (t) => t.status === "working" || t.status === "starting"], ["ready", (t) => t.status === "ready"], ["exited", dead]]) {
    if (list.some(has)) return st;
  }
  return "";
}
// The tabs in the order they show, every environment's, folded or not.
const visual = () => envs.flatMap((e) => tabsUnder(e.id, ""));

// ---------- icon ----------
// The small mark (assets/icon/svg/icon-small.svg), with a dot when
// something waits: amber for a tab that needs you, green for one that
// finished unseen.
function markSvg(size, dot) {
  const badge = dot ? `<circle cx="52" cy="12" r="11" fill="${dot}" stroke="#0F1115" stroke-width="3"/>` : "";
  return `<svg xmlns="http://www.w3.org/2000/svg" width="${size}" height="${size}" viewBox="0 0 64 64">` +
    `<rect width="64" height="64" rx="14" fill="#161A21"/><rect x="20" y="10" width="34" height="27" rx="5" fill="#2E3542"/>` +
    `<rect x="10" y="22" width="36" height="30" rx="5" fill="#0B0D10" stroke="#7AA2F7" stroke-width="4"/>` +
    `<path d="M17 31l6 5-6 5" fill="none" stroke="#E6E8EC" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"/>${badge}</svg>`;
}
$("mark1").innerHTML = markSvg(20);
function favicon(dot) {
  const href = "data:image/svg+xml," + encodeURIComponent(markSvg(64, dot));
  if ($("favicon").href !== href) $("favicon").href = href;
}

// ---------- glyphs ----------
// A tab's glyph: its shape is what it runs, its colour how it is, and a halo
// of the same shape means "look at me" (docs/redesign, Glyphs.dc.html).
// Claude is a plain circle of our own (Anthropic's logo is a trademark);
// terminal and browser are Material Symbols (Apache-2.0), on a 14-unit grid.
const SHAPES = {
  claude: "M2.1 7a4.9 4.9 0 1 0 9.8 0a4.9 4.9 0 1 0-9.8 0z",
  terminal: "M2.04 11.67 q-0.35 0 -0.61 -0.26 t-0.26 -0.61 v-7.58 q0 -0.35 0.26 -0.61 t0.61 -0.26 h9.92 q0.35 0 0.61 0.26 t0.26 0.61 v7.58 q0 0.35 -0.26 0.61 t-0.61 0.26 H2.04Zm0 -0.88 h9.92 v-6.36 H2.04 v6.36Zm3.22 -3.18 l-1.21 -1.21 q-0.13 -0.13 -0.12 -0.31 t0.14 -0.31 q0.13 -0.13 0.31 -0.13 t0.31 0.13 l1.52 1.52 q0.13 0.13 0.13 0.31 t-0.13 0.31 L4.68 9.44 q-0.13 0.13 -0.31 0.13 t-0.31 -0.13 q-0.13 -0.13 -0.13 -0.31 t0.13 -0.31 l1.2 -1.21Zm2.32 2.19 q-0.19 0 -0.31 -0.12 T7.15 9.36 q0 -0.19 0.12 -0.31 T7.58 8.93 h2.33 q0.19 0 0.31 0.12 T10.35 9.36 q0 0.19 -0.12 0.31 T9.92 9.8 H7.58Z",
  browser: "M4.72 12.37 Q3.66 11.91 2.87 11.13 t-1.25 -1.85 Q1.17 8.21 1.17 7 t0.46 -2.27 Q2.09 3.66 2.87 2.87 t1.85 -1.25 Q5.79 1.17 7 1.17 t2.27 0.46 Q10.34 2.09 11.13 2.87 t1.25 1.85 Q12.83 5.79 12.83 7 t-0.46 2.27 Q11.91 10.34 11.13 11.13 t-1.85 1.25 Q8.21 12.83 7 12.83 t-2.27 -0.46ZM6.37 11.94 v-1.2 q-0.51 0 -0.86 -0.38 t-0.35 -0.89 v-0.64 L2.17 5.85 q-0.07 0.29 -0.1 0.58 t-0.03 0.58 q0 1.9 1.23 3.31 T6.37 11.94Zm4.29 -1.57 q0.64 -0.7 0.97 -1.57 T11.96 7 q0 -1.55 -0.85 -2.81 T8.85 2.35 v0.26 q0 0.51 -0.35 0.89 t-0.86 0.38 h-1.27 v1.27 q0 0.25 -0.2 0.41 T5.73 5.72 h-1.21 v1.28 h3.76 q0.25 0 0.41 0.19 t0.16 0.44 v1.85 h0.63 q0.42 0 0.74 0.25 t0.44 0.64Z",
};
// look is how a tab's state shows, the same in the sidebar and in Jump: its
// glyph's colour (a token), halo and dimming, the word for it, and its rank
// in Jump (needs you, not seen, working or loading, the rest, exited last).
// The word takes the glyph's colour, or ink where that differs. An exited or
// closed tab keeps its shape, filled in a dim grey; a glyph is never an
// outline.
function look(t) {
  if (t.status === "needs-you") return { rank: 0, word: "Needs you", color: "needs", halo: "halo" };
  if (seenNot(t)) return { rank: 1, word: "Done, unseen", color: "ready", halo: "ready-halo" };
  if (dead(t)) return { rank: 4, word: "Exited", color: "exited-fill", ink: "muted" };
  if (t.status === "working") return { rank: 2, word: claudeLike(t) ? "Working" : "Running", color: "working" };
  if (t.status === "starting") return { rank: 2, word: "Starting", color: "working", dim: true };
  if (t.kind === "browser") return views.get(t.key)?.loading ? { rank: 2, word: "Loading", color: "working" } : { rank: 3, word: "Loaded", color: "muted" };
  if (t.status === "idle" || !claudeLike(t)) return { rank: 3, word: "Idle", color: "muted" };
  return { rank: 3, word: "Ready", color: "ready" };
}
// glyphKind is the shape a tab shows: a terminal running claude shows
// Claude's.
const glyphKind = (t) => (t.kind === "terminal" && t.runsClaude ? "claude" : t.kind);
// glyph draws a kind's glyph, for a tab t, or plain (a menu's) without one.
function glyph(kind, t = null) {
  const l = t ? look(t) : { color: "text2" };
  const d = SHAPES[t ? glyphKind(t) : kind] || SHAPES.claude;
  const c = `var(--${l.color})`;
  const halo = l.halo ? `<path d="${d}" fill="var(--${l.halo})" stroke="var(--${l.halo})" stroke-width="7" stroke-linejoin="round"/>` : "";
  return `<svg class="glyph${l.dim ? " dim" : ""}" width="14" height="14" viewBox="0 0 14 14" aria-hidden="true">${halo}` +
    `<path fill-rule="evenodd" d="${d}" fill="${c}"/></svg>`;
}

// ---------- rendering ----------
let drag = null;          // the tab or group being dragged: {env, id, kind}; renders wait for the drop
let dragEnv = null;       // the environment being dragged, by its id
let editing = null;       // the row being renamed: {fid, fresh}; fresh is a new group, which Esc removes
let lastBadge = null;

function render() {
  if (drag || dragEnv) return; // dragend renders
  const waitingCount = tabs.filter(waiting).length;
  const needs = tabs.some((t) => t.status === "needs-you");
  const name = winLabel() ? `claude-mux · ${winLabel()}` : "claude-mux";
  document.title = waitingCount ? `(${waitingCount}) ${name}` : name;
  favicon(needs ? "#F5B14C" : waitingCount ? "#4FD18B" : null);
  const badge = waitingCount ? String(waitingCount) : "";
  if (hubDesktop && badge !== lastBadge) { lastBadge = badge; request("POST", "/hub/desktop/badge", { label: badge }).catch(() => {}); }
  renderList();
  renderHead();
  renderUpdate();
}

// The sidebar is an ARIA tree: an environment, then its groups and tabs,
// each level indented 16 px (up to four), with a guide under each group's
// chevron; Connect environment after the last environment.
const INDENT = 16;
const pad = (depth) => 6 + Math.min(depth, 4) * INDENT;
const guides = (depth) => Array.from({ length: Math.max(0, depth - 1) }, (_, k) => `<span class="guide" style="left:${pad(k + 1) + 7}px"></span>`).join("");
const renameBox = (fid, value, label) => `<input class="rename" data-rename="${esc(fid)}" value="${esc(value)}" aria-label="${label}" spellcheck="false">`;

function renderList() {
  if (editing && $("list").querySelector(".rename")) return; // until the rename is done
  const focused = document.activeElement?.closest?.(".trow")?.dataset.fid;
  let html = "";
  for (const e of envs) {
    const fid = "env:" + e.id;
    const shut = collapsed.has(fid);
    const word = shut ? envWord(e) : "";
    const h = health(e);
    const name = editing?.fid === fid ? renameBox(fid, e.name, "Environment name") : `<span class="ename" title="${esc(envMeta(e))}">${esc(e.name)}</span>`;
    html += `<div class="envblock" data-env="${esc(e.id)}" role="none">
      <div class="trow envhead" role="treeitem" aria-level="1" aria-expanded="${!shut}" tabindex="-1" data-fid="${esc(fid)}" data-kind="env" data-env="${esc(e.id)}" data-node="" data-depth="0" data-path=""
        title="Drag to reorder · right-click for actions" draggable="true">
      <button class="chevbtn" data-toggle="${esc(fid)}" tabindex="-1" aria-label="Fold ${esc(e.name)}">${CHEVRON}</button>${name}<span class="kind">${esc(kindLabel(e))}</span>
      <span class="gap"></span>${word ? `<span class="estate">${word}</span>` : ""}${h === "ok" ? "" : `<span class="hdot ${h}" title="${esc(envMeta(e))}"></span>`}</div>`;
    if (!shut) html += envNote(e) + walk(e.id, "", 1, []);
    html += `</div>`;
  }
  html += `<button class="connectrow" data-connect title="An SSH host, a Docker container or a WSL distro">${PLUG}Connect environment</button>`;
  $("list").innerHTML = `<div role="tree" aria-label="Tabs">${html}</div>`;
  if (!$("list").querySelector('.trow[tabindex="0"]')) {
    const first = $("list").querySelector(`.trow[data-fid="${CSS.escape(focused || "t:" + selected)}"]`) || $("list").querySelector(".trow");
    if (first) first.tabIndex = 0;
  }
  if (focused) $("list").querySelector(`.trow[data-fid="${CSS.escape(focused)}"]`)?.focus();
  const input = $("list").querySelector(".rename");
  if (input) { input.focus(); input.select(); }
}

// walk renders a container's children at depth; path is its groups' ids.
function walk(envId, parent, depth, path) {
  let html = "";
  for (const k of kids(envId, parent)) {
    if (k.tab) { html += tabRow(k.tab, depth, path); continue; }
    const g = k.group;
    const fid = "g:" + envId + "/" + g.id;
    const shut = collapsed.has(fid);
    const under = shut ? tabsUnder(envId, g.id) : [];
    const dot = shut ? urgent(under) : "";
    const label = editing?.fid === fid ? renameBox(fid, g.name, "Group name") : `<span class="gname">${esc(g.name)}</span>`;
    html += `<div class="trow glabel" role="treeitem" aria-level="${depth + 1}" aria-expanded="${!shut}" tabindex="-1" data-fid="${esc(fid)}" data-kind="group" data-env="${esc(envId)}" data-node="${esc(g.id)}" data-parent="${esc(parent)}" data-depth="${depth}" data-path="${esc(path.join("/"))}"
      style="padding-left:${pad(depth) - 2}px" title="Drag to move · double-click to rename · right-click for actions" draggable="true">${guides(depth)}
      <button class="chevbtn" data-toggle="${esc(fid)}" tabindex="-1" aria-label="Fold ${esc(g.name)}">${CHEVRON}</button>${label}
      ${shut ? `${dot ? `<span class="dot ${dot}"></span>` : ""}<span class="count">${under.length}</span>` : ""}</div>`;
    if (!shut) html += walk(envId, g.id, depth + 1, [...path, g.id]);
  }
  return html;
}

// envNote says what's wrong with an environment, if anything, with what
// can be done about it.
function envNote(e) {
  const n = esc(e.id);
  if (e.state === "failed") return `<div class="envnote problem">${esc(e.error)} · <button class="link" data-env-act="reconnect" data-env="${n}">Reconnect</button></div>`;
  if (e.state === "connecting") return `<div class="envnote">${esc(e.step ? e.step + "…" : "Connecting…")}</div>`;
  return "";
}

// A tab's note (`tab note`), shown after its name in brackets: "name (note)".
const noteOf = (t) => (t.note ? `<span class="note" title="${esc(t.note)}"> (${esc(t.note)})</span>` : "");

// A tab row: its dot, then its name and, in Detailed rows, its directory.
function tabRow(t, depth, path) {
  const fid = "t:" + t.key;
  const cls = ["trow", "tab", selected === t.key && "active", dead(t) && "dead"].filter(Boolean).join(" ");
  const mark = hasStartup(t) ? `<span class="mark" title="Startup message: ${esc(t.startupMessage.message)}">↻</span>` : "";
  const name = editing?.fid === fid ? renameBox(fid, t.name, "Tab name") : `<span class="name">${esc(t.name)}${noteOf(t)}</span>${mark}`;
  const where = t.kind === "browser" ? pageAddress(t).replace(/^https?:\/\//, "") : home(t.cwd);
  return `<div class="${cls}" role="treeitem" aria-level="${depth + 1}" aria-selected="${selected === t.key}" tabindex="-1" data-fid="${esc(fid)}" data-kind="tab" data-key="${esc(t.key)}" data-env="${esc(t.env)}" data-node="${esc(t.id)}" data-parent="${esc(t.parent || "")}" data-depth="${depth}" data-path="${esc(path.join("/"))}"
    style="padding-left:${pad(depth) + 4}px" title="${t.note ? esc(t.note) + " · " : ""}${esc(look(t).word)}${t.kind === "browser" ? "" : ` for ${ago(t.statusSince)}`} · ${esc(where)}" draggable="true">${guides(depth)}
    ${glyph(t.kind, t)}<span class="lines"><span class="line1">${name}</span>
    ${page.tabRows === "one" ? "" : `<span class="cwd">${esc(where)}</span>`}</span></div>`;
}

// Above the terminal: the name, where it runs, and … for Tab settings.
const MORE = `<button class="icon-btn" id="tabMore" title="Tab settings (${MOD}I)" aria-label="Tab settings"><svg width="16" height="16" viewBox="0 0 24 24" fill="currentColor"><circle cx="5" cy="12" r="1.8"/><circle cx="12" cy="12" r="1.8"/><circle cx="19" cy="12" r="1.8"/></svg></button>`;
const ICON = (d, extra = "") => `<svg width="16" height="16" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" ${extra}><path d="${d}"/></svg>`;
function renderHead() {
  const t = tab(selected);
  $("head").classList.remove("loading");
  if (!t) { $("head").innerHTML = `<span class="crumb">Pick a tab on the left.</span>`; return; }
  if (t.kind === "browser") { renderPageHead(t); return; }
  const crumb = [crumbOf(t), home(t.cwd), t.branch, t.kind === "terminal" && t.runsClaude && "claude in a terminal"].filter(Boolean).join("  ·  ");
  $("head").innerHTML = `<span class="tname">${esc(t.name)}${noteOf(t)}</span><span class="crumb" title="${esc(t.cwd)}">${esc(crumb)}</span>${MORE}`;
}
// A browser tab's line: the name, where it is, back, forward, reload (stop
// while loading), the address (Enter goes), open in the default browser, ….
function renderPageHead(t) {
  const v = views.get(t.key);
  const typing = document.activeElement?.id === "pAddr";
  if (typing && $("head").dataset.key === t.key) { $("head").classList.toggle("loading", !!v?.loading); syncNav(v); return; }
  $("head").dataset.key = t.key;
  $("head").classList.toggle("loading", !!v?.loading);
  $("head").innerHTML = `<span class="tname">${esc(t.name)}${noteOf(t)}</span><span class="crumb short">${esc(crumbOf(t))}</span>
    <button class="icon-btn pnav" id="pBack" title="Back (${MOD}[)" aria-label="Back">${ICON("m15 18-6-6 6-6")}</button>
    <button class="icon-btn pnav" id="pFwd" title="Forward (${MOD}])" aria-label="Forward">${ICON("m9 18 6-6-6-6")}</button>
    <button class="icon-btn pnav" id="pReload" title="${v?.loading ? "Stop" : `Reload (${MOD}R); with Shift, a hard reload (${SHIFT_MOD}R)`}" aria-label="${v?.loading ? "Stop" : "Reload"}">${v?.loading ? ICON("M18 6 6 18M6 6l12 12") : ICON("M21 12a9 9 0 1 1-3-6.7L21 8M21 3v5h-5")}</button>
    <input class="addr${v?.away ? " away" : ""}" id="pAddr" value="${esc(pageAddress(t))}"${v?.away ? ` title="claude-mux can't follow this page (another site, or not a web page): Back or Reload opens this address again"` : ""} spellcheck="false" autocomplete="off" aria-label="Address">
    <button class="icon-btn" id="pOut" title="Open in your default browser" aria-label="Open in your default browser">${ICON("M14 4h6v6M20 4l-9 9M18 14v5a1 1 0 0 1-1 1H5a1 1 0 0 1-1-1V7a1 1 0 0 1 1-1h5")}</button>${MORE}`;
  syncNav(v);
}
function syncNav(v) {
  if ($("pBack")) $("pBack").disabled = !v?.ready && !v?.away;
  if ($("pFwd")) $("pFwd").disabled = !v?.ready;
}

function renderUpdate() {
  const box = $("updatebar");
  if (update?.updating) { box.hidden = false; box.innerHTML = `<span>Updating: ${esc(update.step || "starting")}…</span>`; return; }
  box.hidden = !update?.latest;
  if (box.hidden) return;
  box.innerHTML = `<span>${esc(update.latest)} is out</span><button class="link" data-up="apply">Update and restart</button>`;
  // Tell once per version, even across reloads.
  if (store.get("mux.toldVersion") !== update.latest) {
    store.set("mux.toldVersion", update.latest);
    notify("claude-mux", `${update.latest} is out: update and restart from the sidebar.`);
  }
}

// ---------- themes ----------
// The terminal theme is separate from the page's; Match theme follows it.
const TERM_THEMES = {
  dark: { background: "#0B0D10", foreground: "#D7DAE0", cursor: "#7AA2F7", selectionBackground: "#33467c" },
  light: {
    background: "#FBFBFC", foreground: "#1D2129", cursor: "#2F5FD0", selectionBackground: "#c8d6f5",
    black: "#1d2129", red: "#c4262e", green: "#1f8a4c", yellow: "#946300", blue: "#2f5fd0", magenta: "#8a3fc7", cyan: "#13808c", white: "#6a7282",
    brightBlack: "#5b6170", brightRed: "#d6373f", brightGreen: "#23a05a", brightYellow: "#a87200", brightBlue: "#3d6fe0", brightMagenta: "#9c4fd9", brightCyan: "#1793a0", brightWhite: "#3a404c",
  },
  tokyo: {
    background: "#1a1b26", foreground: "#c0caf5", cursor: "#c0caf5", selectionBackground: "#33467c",
    black: "#15161e", red: "#f7768e", green: "#9ece6a", yellow: "#e0af68", blue: "#7aa2f7", magenta: "#bb9af7", cyan: "#7dcfff", white: "#a9b1d6",
    brightBlack: "#414868", brightRed: "#f7768e", brightGreen: "#9ece6a", brightYellow: "#e0af68", brightBlue: "#7aa2f7", brightMagenta: "#bb9af7", brightCyan: "#7dcfff", brightWhite: "#c0caf5",
  },
  dracula: {
    background: "#282a36", foreground: "#f8f8f2", cursor: "#f8f8f2", selectionBackground: "#44475a",
    black: "#21222c", red: "#ff5555", green: "#50fa7b", yellow: "#f1fa8c", blue: "#bd93f9", magenta: "#ff79c6", cyan: "#8be9fd", white: "#f8f8f2",
    brightBlack: "#6272a4", brightRed: "#ff6e6e", brightGreen: "#69ff94", brightYellow: "#ffffa5", brightBlue: "#d6acff", brightMagenta: "#ff92df", brightCyan: "#a4ffff", brightWhite: "#ffffff",
  },
  "solarized-dark": {
    background: "#002b36", foreground: "#93a1a1", cursor: "#93a1a1", selectionBackground: "#073642",
    black: "#073642", red: "#dc322f", green: "#859900", yellow: "#b58900", blue: "#268bd2", magenta: "#d33682", cyan: "#2aa198", white: "#eee8d5",
    brightBlack: "#586e75", brightRed: "#cb4b16", brightGreen: "#859900", brightYellow: "#b58900", brightBlue: "#268bd2", brightMagenta: "#6c71c4", brightCyan: "#2aa198", brightWhite: "#fdf6e3",
  },
  "solarized-light": {
    background: "#fdf6e3", foreground: "#586e75", cursor: "#586e75", selectionBackground: "#eee8d5",
    black: "#073642", red: "#dc322f", green: "#859900", yellow: "#b58900", blue: "#268bd2", magenta: "#d33682", cyan: "#2aa198", white: "#657b83",
    brightBlack: "#586e75", brightRed: "#cb4b16", brightGreen: "#859900", brightYellow: "#b58900", brightBlue: "#268bd2", brightMagenta: "#6c71c4", brightCyan: "#2aa198", brightWhite: "#073642",
  },
};
const TERM_THEME_NAMES = [["auto", "Match theme"], ["dark", "Dark"], ["light", "Light"], ["tokyo", "Tokyo Night"], ["dracula", "Dracula"], ["solarized-dark", "Solarized Dark"], ["solarized-light", "Solarized Light"]];
const TERM_FONT = `"JetBrains Mono", "SF Mono", Menlo, Consolas, monospace`;
const systemDark = matchMedia("(prefers-color-scheme: dark)");
const pageIsDark = () => document.documentElement.dataset.theme !== "light";
function termTheme() {
  const k = page.termTheme === "auto" ? (pageIsDark() ? "dark" : "light") : page.termTheme;
  return TERM_THEMES[k] || TERM_THEMES.dark;
}
systemDark.addEventListener("change", applyPage);

// ---------- terminals ----------
function ensureTerm(key) {
  if (terms.has(key)) return terms.get(key);
  const el = document.createElement("div");
  el.className = "term";
  $("stage").appendChild(el);
  const term = new Terminal({
    linkHandler: { activate: (e, uri) => openLink(uri) }, // links claude marks (OSC 8)
    fontFamily: TERM_FONT,
    fontSize: page.termSize,
    lineHeight: 1.15,
    cursorBlink: true,
    allowProposedApi: true,
    scrollback: 20000,
    theme: termTheme(),
  });
  el.style.background = termTheme().background;
  const fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.loadAddon(new WebLinksAddon.WebLinksAddon((e, uri) => openLink(uri))); // links in plain text
  term.open(el);
  const t = { key, term, fit, el, ws: null, closed: false, retry: 0 };

  // Shift+Enter: ESC CR, which Claude Code reads as a newline in the prompt.
  // Alt+F4 isn't the terminal's: left alone, it closes the window on Windows.
  term.attachCustomKeyEventHandler((e) => {
    if (e.key === "Enter" && e.shiftKey) {
      if (e.type === "keydown") send(t, { t: "in", d: "\x1b\r" });
      return false;
    }
    if (e.key === "F4" && e.altKey) return false;
    // Ctrl+V pastes on Windows and Linux, as in their terminals, so a
    // screenshot goes through too; left to the terminal it is a bare ^V.
    if (!isMac && e.ctrlKey && !e.altKey && !e.metaKey && e.code === "KeyV") return false;
    // Copying as in Windows Terminal: Ctrl+Shift+C copies the selection, and
    // so does Ctrl+C while there is one; without one Ctrl+C interrupts.
    if (!isMac && e.ctrlKey && !e.altKey && !e.metaKey && e.code === "KeyC" && (e.shiftKey || term.hasSelection())) {
      if (e.type === "keydown") {
        e.preventDefault();
        if (term.hasSelection()) copyText(term.getSelection());
        if (!e.shiftKey) term.clearSelection();
      }
      return false;
    }
    return true;
  });
  // In a tab whose claude exited, Enter resumes it.
  term.onData((d) => {
    const cur = tab(t.key);
    if (cur && dead(cur)) {
      if (d === "\r") api(cur.env, "POST", `/api/sessions/${cur.id}/start`).catch((err) => say(err.message));
      return;
    }
    send(t, { t: "in", d });
  });
  term.onResize(({ cols, rows }) => send(t, { t: "resize", c: cols, r: rows }));
  // OSC 52: claude copies a selection by asking the terminal to, which is the
  // only way that reaches this machine's clipboard from an SSH host or a
  // container. Writes only; a request to read the clipboard ("?") is ignored.
  term.parser.registerOscHandler(52, (data) => {
    const b64 = data.slice(data.indexOf(";") + 1);
    if (!b64 || b64 === "?") return true;
    try {
      copyText(new TextDecoder().decode(Uint8Array.from(atob(b64), (c) => c.charCodeAt(0))));
    } catch { /* not base64: nothing to copy */ }
    return true;
  });
  // Files dropped or pasted here (a screenshot) go to the tab's environment,
  // and their paths are typed in, as a terminal does for a dropped file.
  el.addEventListener("dragover", (e) => {
    if (!e.dataTransfer.types.includes("Files")) return;
    e.preventDefault();
    el.classList.add("dropping");
  });
  el.addEventListener("dragleave", () => el.classList.remove("dropping"));
  el.addEventListener("drop", (e) => {
    el.classList.remove("dropping");
    if (!e.dataTransfer.files.length) return;
    e.preventDefault();
    attachFiles(t.key, [...e.dataTransfer.files], "drag");
  });
  el.addEventListener("paste", (e) => {
    const files = [...(e.clipboardData?.files || [])];
    if (!files.length) return;
    e.preventDefault();
    e.stopPropagation();
    attachFiles(t.key, files, "clipboard");
  }, true);
  connect(t);
  terms.set(key, t);
  return t;
}

// openLink opens a link clicked in a terminal in the browser; in
// claude-mux's own window the hub opens it. Only http and https links with a
// host, as the hub's openLink (cmd/hub/links.go): a terminal's output picks
// its links, and javascript: or file: ones aren't for opening.
function openLink(uri) {
  let u = null;
  try { u = new URL(uri); } catch { /* not a link at all */ }
  if (!u || (u.protocol !== "http:" && u.protocol !== "https:") || !u.host) { say(`Not a web link: ${uri}`); return; }
  if (hubDesktop) request("POST", "/hub/desktop/open", { url: uri }).catch((err) => say(err.message));
  else window.open(uri, "_blank", "noopener");
}

// attachFiles types the paths of files dropped or pasted (from "drag" or
// "clipboard") into a tab's terminal. A local tab in claude-mux's own window
// gets the files where they are, from the hub (/hub/desktop/paths); otherwise, and
// for an image that is only on the clipboard, they are copied to the tab's
// environment first.
async function attachFiles(key, files, from) {
  const t = tab(key);
  if (!t) return;
  const windows = env(t.env)?.platform?.startsWith("windows");
  const quote = (p) => (windows ? `"${p}"` : p.replace(/[^\w/.,:@%+=~-]/g, "\\$&"));
  try {
    let paths = env(t.env)?.kind === "local" && hubDesktop ? (await request("POST", "/hub/desktop/paths", { from })).paths : [];
    // The hub's list must be these very files, else copy.
    const names = files.map((f) => f.name).sort().join("\n");
    if (paths.map(base).sort().join("\n") !== names) paths = [];
    if (!paths.length) {
      for (const f of files) paths.push(await copyFile(t, f));
    }
    const term = terms.get(key);
    term?.term.paste(paths.map(quote).join(" ") + " ");
    term?.term.focus();
  } catch (err) {
    say(`The file didn't go through: ${err.message}`);
  }
}

// copyFile sends a file to the tab's backend, which keeps it until the tab
// closes, and gives its path there.
async function copyFile(t, f) {
  const data = await new Promise((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(String(r.result).split(",")[1] || "");
    r.onerror = () => reject(r.error);
    r.readAsDataURL(f);
  });
  const { path } = await api(t.env, "POST", `/api/sessions/${t.id}/files`, { name: f.name || "pasted.png", data });
  return path;
}

// copyText puts text on the clipboard: the Clipboard API where the page
// may use it, else the older copy command.
function copyText(text) {
  navigator.clipboard?.writeText(text).catch(() => {
    const ta = document.createElement("textarea");
    ta.value = text;
    document.body.appendChild(ta);
    ta.select();
    document.execCommand("copy");
    ta.remove();
  });
}

function send(t, msg) {
  if (t.ws && t.ws.readyState === WebSocket.OPEN) t.ws.send(JSON.stringify(msg));
}

function connect(t) {
  const { env: envId, id } = tab(t.key);
  const ws = hubWS(`/env/${encodeURIComponent(envId)}/api/sessions/${encodeURIComponent(id)}/term`);
  ws.binaryType = "arraybuffer";
  t.ws = ws;
  ws.onopen = () => {
    t.retry = 0;
    t.term.reset(); // the server replays its scrollback first
    send(t, { t: "resize", c: t.term.cols, r: t.term.rows });
    const cur = tab(t.key);
    if (cur && dead(cur)) exitedLine(t);
  };
  ws.onmessage = (e) => t.term.write(new Uint8Array(e.data));
  ws.onclose = () => {
    if (t.closed) return;
    t.retry = Math.min(t.retry + 1, 6);
    setTimeout(() => { if (!t.closed && tab(t.key)) connect(t); }, 500 * t.retry);
  };
}

function exitedLine(t) {
  const text = { terminal: "The shell exited. Press Enter for a new one." }[tab(t.key)?.kind] || "claude exited. Press Enter to resume.";
  setTimeout(() => t.term.write(`\r\n\x1b[33m${text}\x1b[0m\r\n`), 50);
}

function dropTerm(key) {
  const t = terms.get(key);
  if (!t) return;
  t.closed = true;
  t.ws?.close();
  t.term.dispose();
  t.el.remove();
  terms.delete(key);
}

// ---------- browser tabs ----------
// A browser tab's page is a frame on the hub's proxy for its origin
// (internal/hub/browse.go), which reaches the address from the tab's
// environment. The frame is another origin: the page script the proxy adds
// to each page tells this window where it is and does back, forward, reload
// and stop for it (page-agent.js). A frame stays loaded while another tab
// is shown, as a terminal stays connected.
// A page off the proxy's origin (a link to another site, a redirect to
// localhost) or one the proxy adds no script to (not a web page) says
// nothing: the frame's load with no word from the page since it was asked
// for marks the tab away (frameLoaded), and Back and Reload then open its
// last address again.
function ensureView(key) {
  let v = views.get(key);
  if (v) return v;
  const el = document.createElement("div");
  el.className = "view";
  const frame = document.createElement("iframe");
  frame.title = tab(key)?.name || "page";
  frame.setAttribute("allow", "clipboard-read; clipboard-write; fullscreen");
  el.appendChild(frame);
  $("stage").appendChild(el);
  v = { key, el, frame, real: "", local: "", href: "", loading: true, ready: false, fresh: false, loads: 0, heard: false, away: false };
  frame.addEventListener("load", () => frameLoaded(v));
  views.set(key, v);
  openPage(key, tab(key)?.url);
  return v;
}
// frameLoaded: the frame finished loading a page. The frame's first blank
// page and an error page drawn here (openPage) don't count.
function frameLoaded(v) {
  if (v.heard || !v.frame.hasAttribute("src") || v.frame.hasAttribute("srcdoc")) return;
  v.loading = false;
  v.ready = false;
  v.away = true;
  render();
}
function dropView(key) {
  const v = views.get(key);
  if (!v) return;
  v.el.remove();
  views.delete(key);
}
// openPage points a browser tab's frame at an address of its environment;
// fresh, for a hard reload, on a new proxy, where the page and what it loads
// miss the browser's cache (browse.go).
async function openPage(key, url, { fresh = false } = {}) {
  const t = tab(key);
  const v = views.get(key);
  if (!t || !v || !url) return;
  v.loading = true;
  v.heard = false;
  v.away = false;
  v.failed = false;
  v.href = url;
  render();
  try {
    const { url: local } = await request("POST", "/hub/browse", { env: t.env, url, fresh });
    const real = new URL(url), proxied = new URL(local);
    v.real = real.origin;
    v.local = proxied.origin;
    // An error page drawn earlier (below) would win over src.
    v.frame.removeAttribute("srcdoc");
    v.frame.src = local;
  } catch (err) {
    v.loading = false;
    v.failed = true;
    // The frame is white: the light theme's colours, as the proxy's own error page (browse.go).
    v.frame.srcdoc = `<body style="font:14px system-ui;margin:0;padding:32px;color:#1D2129;background:#FFFFFF">${esc(err.message)}</body>`;
    render();
  }
}
// pageAddress is the address a browser tab shows: where its page is now, as
// the environment sees it.
function pageAddress(t) {
  const v = views.get(t.key);
  return v?.href || t.url || "";
}
function pageCmd(key, cmd) {
  const v = views.get(key);
  if (!v) return;
  if (cmd === "hard-reload") { openPage(key, v.href || tab(key)?.url, { fresh: true }); return; }
  if ((cmd === "reload" || (cmd === "back" && v.away)) && !v.ready) { openPage(key, v.href || tab(key)?.url); return; }
  // A page that hasn't spoken yet may not be one that can (ensureView): stop
  // the spinner at least.
  if (cmd === "stop" && !v.heard) { v.loading = false; render(); return; }
  v.frame.contentWindow?.postMessage({ claudeMux: cmd }, v.local || "*");
}
// goTo opens what was typed in the address line; it becomes the tab's
// address, which it opens next time.
async function goTo(t, raw) {
  if (!raw) return;
  const url = /:\/\//.test(raw) ? raw : "http://" + raw;
  try {
    await api(t.env, "PUT", `/api/sessions/${t.id}`, { url });
    openPage(t.key, url);
  } catch (err) {
    say(err.message);
  }
}
// openExternal opens a browser tab's page in the default browser: its real
// address for this machine, else an entry address on the proxy, which lets
// that browser in too and reaches the environment while claude-mux runs.
async function openExternal(t) {
  const href = pageAddress(t);
  if (env(t.env)?.kind === "local") { openLink(href); return; }
  try {
    const { url } = await request("POST", "/hub/browse", { env: t.env, url: href });
    openLink(url);
  } catch (err) {
    say(err.message);
  }
}
// The keys a browser tab's page may press for the window, which the page
// script (page-agent.js) is sent and hands on; the page keeps every other
// key. The script runs inside the page, which can change it or post
// messages of its own, so what it sends is trusted no further than this: a
// page can't close a tab, and it presses keys only while it is the selected
// tab's and has the focus. Written as modifiers, then the key's code:
// "meta+shift+KeyC".
const PAGE_MOD = isMac ? "meta" : "ctrl";
const PAGE_KEYS = new Set([
  ...["KeyK", "KeyT", "KeyN", "Comma", "KeyI", "KeyR", "BracketLeft", "BracketRight", "Digit1", "Digit2", "Digit3",
    "Digit4", "Digit5", "Digit6", "Digit7", "Digit8", "Digit9"].map((code) => `${PAGE_MOD}+${code}`),
  ...["KeyK", "KeyC", "KeyR", "ArrowUp", "ArrowDown"].map((code) => `${PAGE_MOD}+shift+${code}`),
  "ctrl+Tab", "ctrl+shift+Tab", "alt+KeyN", "alt+KeyT", "alt+KeyB", "alt+shift+KeyN",
]);
const pageKey = (d) => [d.ctrl && "ctrl", d.meta && "meta", d.alt && "alt", d.shift && "shift", String(d.code)].filter(Boolean).join("+");
// The page script's messages: a key pressed in the page, where the page is,
// and whether it is loading.
window.addEventListener("message", (e) => {
  if (!e.data || (e.data.claudeMux !== "page" && e.data.claudeMux !== "key")) return;
  const v = [...views.values()].find((x) => x.frame.contentWindow === e.source);
  if (!v) return;
  if (e.data.claudeMux === "page") e.source.postMessage({ claudeMux: "keys", keys: [...PAGE_KEYS] }, "*");
  if (e.data.claudeMux === "key") {
    const d = e.data;
    if (v.key !== selected || document.activeElement !== v.frame || !PAGE_KEYS.has(pageKey(d))) return;
    window.dispatchEvent(new KeyboardEvent("keydown", { code: d.code, key: d.key, metaKey: !!d.meta, ctrlKey: !!d.ctrl, altKey: !!d.alt, shiftKey: !!d.shift, cancelable: true }));
    return;
  }
  // "leaving": the page goes to another, which must speak for itself.
  v.heard = e.data.state !== "leaving";
  v.away = false;
  const loading = e.data.state !== "loaded";
  if (v.loading && !loading) {
    v.loads++;
    // A page that loaded again by itself while another tab was shown (a dev
    // server reloaded it) changed while you looked elsewhere.
    if (v.loads > 1 && selected !== v.key) v.fresh = true;
  }
  v.loading = loading;
  v.ready = true;
  // The address counts only on the proxy's own origin, so a page can't put
  // another in the address line (or in Copy address and Open in browser);
  // and not from a page leaving, which may come after openPage asked for
  // the next.
  const href = String(e.data.href || "");
  if (v.heard && v.local && (href === v.local || href.startsWith(v.local + "/"))) v.href = v.real + href.slice(v.local.length);
  render();
});

// A browser tab's page sets its tab's note (window.claudeMux.note,
// page-agent.js). Taken only from a tab's own frame, while it shows a page
// of the tab's proxy, and only for that tab: a page can't touch another
// tab, nor a site the frame went to outside the proxy. The note is text as
// `tab note` takes it, one line of at most NOTE_MAX characters, and shows
// escaped like any other (noteOf). At most one a second goes to the
// backend, the latest, and none that is the tab's note already.
const NOTE_MAX = 200; // backend.MaxNote
const NOTE_EVERY = 1000;
const cleanNote = (s) => Array.from(String(s ?? "").replace(/[\p{Cc}\u2028\u2029]+/gu, " ").trim()).slice(0, NOTE_MAX).join("").trim();
window.addEventListener("message", (e) => {
  if (!e.data || e.data.claudeMux !== "note") return;
  const v = [...views.values()].find((x) => x.frame.contentWindow === e.source);
  if (!v || !v.local || e.origin !== v.local) return;
  v.noteWant = cleanNote(e.data.text);
  if (v.noteTimer) return;
  v.noteTimer = setTimeout(() => sendNote(v), Math.max(0, (v.noteAt || 0) + NOTE_EVERY - Date.now()));
});
async function sendNote(v) {
  v.noteTimer = 0;
  const t = tab(v.key);
  if (!t || t.kind !== "browser" || views.get(v.key) !== v || (t.note || "") === v.noteWant) return;
  v.noteAt = Date.now();
  try {
    await api(t.env, "PUT", `/api/sessions/${t.id}/note`, { note: v.noteWant });
  } catch { /* the tab or its environment is gone: nothing to show it on */ }
}

function fitSelected() {
  terms.get(selected)?.fit.fit();
}

// claimSize gives the selected tab's claude this window's terminal size.
// A tab has one pty, and every window showing it sends its own size; a
// terminal only reports its size when it changes, so without this the tab
// would keep the size of whichever window resized last. Called when the
// window gets the focus or comes into view, and on selecting a tab: the
// window being looked at wins.
function claimSize() {
  const t = terms.get(selected);
  if (!t) return;
  t.fit.fit();
  send(t, { t: "resize", c: t.term.cols, r: t.term.rows });
}

// ---------- selection ----------
function select(key) {
  const t = tab(key);
  if (!t) return;
  selected = key;
  selection.set(key);
  for (const g of pathOf(t.env, t.parent || "")) setCollapsed("g:" + t.env + "/" + g.id, false);
  setCollapsed("env:" + t.env, false);
  for (const [k, x] of terms) x.el.classList.toggle("shown", k === key);
  for (const [k, v] of views) v.el.classList.toggle("shown", k === key);
  $("placeholder").style.display = "none";
  if (t.kind === "browser") {
    const v = ensureView(key);
    v.el.classList.add("shown");
    v.fresh = false;
    // Loaded in the background while its environment wasn't ready: try
    // again now that it is looked at.
    if (v.failed) openPage(key, v.href || t.url);
  } else {
    const term = ensureTerm(key);
    term.el.classList.add("shown");
    requestAnimationFrame(() => { claimSize(); term.term.focus(); });
  }
  markSeen(key);
  render();
}

function markSeen(key) {
  const t = tab(key);
  if (t?.unseen && document.visibilityState === "visible") api(t.env, "POST", `/api/sessions/${t.id}/seen`).catch(() => {});
}

// ---------- tab activate ----------
// `tab activate` stamps the backend's state with the tab to show (activate:
// {tab, at}). Each new stamp is acted on once, by the window that had the
// focus last: it selects the tab, as a click would, and asks the app to
// come to the front, which marks the tab seen as the window takes the
// focus. A page that loads, or meets an environment, takes the stamp it
// finds as already done.
const activations = new Map(); // env id -> the last stamp seen
function followActivations() {
  for (const e of envs) {
    const b = backendOf(e.id);
    if (!b) continue;
    const a = b.activate, at = a?.at || 0, seen = activations.get(e.id);
    activations.set(e.id, at);
    if (seen === undefined || !a || at === seen || !lastFocused()) continue;
    const key = e.id + "/" + a.tab;
    if (!tab(key)) continue;
    select(key);
    if (hubDesktop) request("POST", "/hub/desktop/raise").catch(() => {});
    else window.focus();
  }
}
// lastFocused: this window had the focus last of the open ones; if that
// one is gone, the first window stands in.
function lastFocused() {
  const last = store.get("mux.lastWindow");
  if (last === winId) return true;
  if (last && peers.has(last)) return false;
  return winPlace()[0] === 1;
}

function step(dir) {
  const list = visual();
  if (!list.length) return;
  const i = list.findIndex((t) => t.key === selected);
  select(list[(i + dir + list.length) % list.length].key);
}

// ---------- notifications ----------
function notify(title, body, onClick) {
  // In claude-mux's own window the hub posts the notification.
  if (hubDesktop) { request("POST", "/hub/desktop/notify", { title, body }).catch(() => {}); return; }
  if (typeof Notification === "undefined" || Notification.permission !== "granted") return;
  const n = new Notification(title, { body });
  n.onclick = () => { window.focus(); onClick?.(); n.close(); };
}

function notifyTransitions() {
  for (const t of tabs) {
    const prev = lastStatus.get(t.key);
    lastStatus.set(t.key, t.status);
    if (!prev || prev === t.status) continue;
    const term = terms.get(t.key);
    if (t.status === "starting" || prev === "exited" || prev === "stopped") {
      if (term && term.ws?.readyState !== WebSocket.OPEN) { term.retry = 0; connect(term); }
    }
    if (t.status === "exited" && term) exitedLine(term);
    if (!claudeLike(t)) continue; // a terminal or a page never notifies
    const wanted = { "needs-you": page.notifyNeeds, ready: page.notifyReady }[t.status];
    if (!wanted) continue;
    // Every window sees the change; the first to get here tells.
    const event = `${t.key} ${t.status} ${t.statusSince}`;
    if (store.get("mux.notified") === event) continue;
    store.set("mux.notified", event);
    // Away: no claude-mux window has the focus.
    const away = document.visibilityState !== "visible" || (!document.hasFocus() && store.get("mux.focus") !== "1");
    if (page.notifyAway ? !away : away === false && selected === t.key) continue;
    const body = { "needs-you": "needs you", ready: "finished" }[t.status];
    notify(t.name, body, () => select(t.key));
  }
}

// ---------- the hub's state ----------
// refresh rebuilds the flat tab list after any state arrived.
function refresh() {
  tabs = envs.flatMap((e) => sessionsOf(e.id).map((s) => ({ ...s, env: e.id, key: e.id + "/" + s.id })));
  for (const key of [...terms.keys()]) if (!tab(key)) dropTerm(key);
  for (const key of [...views.keys()]) if (!tab(key)) dropView(key);
  // Every browser tab's page runs, shown or not, from the window's start
  // and from the moment a tab appears (a bot's `tab new browser`): a page
  // keeps its tab's note current (window.claudeMux.note) without a click.
  // Hidden, it takes neither the focus nor the selection.
  for (const t of tabs) if (t.kind === "browser") ensureView(t.key);
  if (selected && !tab(selected)) {
    selected = null;
    $("placeholder").style.display = "";
  }
  if (pendingSelect && tab(pendingSelect)) { select(pendingSelect); pendingSelect = null; }
  notifyTransitions();
  if (selected) markSeen(selected);
  render();
  if ($("envDlg").open) renderEnvFacts();
  if ($("palette").classList.contains("open")) renderPalette();
}

// keysToIds moves what this browser keeps by environment from the names
// v0.7 keyed them by to the ids, once the environments are known, and once
// per browser: the folds ("env:<name>", "g:<name>/<group>"), the selected
// tab ("<name>/<tab>"), and the last directories the page's step 2 → 3
// brought in from this browser's storage after the hub had moved its own.
// Local's id is its name; a name that is another's id, or that two
// environments share, stays as it is.
function keysToIds() {
  if (store.get("mux.keysById") || !envs.length) return;
  const named = (n) => envs.filter((e) => e.name === n).length === 1 && !envs.some((e) => e.id === n);
  const ids = new Map(envs.filter((e) => e.id !== e.name && named(e.name)).map((e) => [e.name, e.id]));
  const move = (k) => {
    for (const [name, id] of ids) if (k.startsWith(name + "/")) return id + k.slice(name.length);
    return k;
  };
  for (const k of [...collapsed]) {
    const to = k.startsWith("env:") ? "env:" + (ids.get(k.slice(4)) ?? k.slice(4)) : k.startsWith("g:") ? "g:" + move(k.slice(2)) : k;
    if (to !== k) { collapsed.delete(k); collapsed.add(to); }
  }
  store.set("mux.collapsed", JSON.stringify([...collapsed]));
  if (pendingSelect) pendingSelect = move(pendingSelect);
  const kept = store.get("mux.selected");
  if (kept) store.set("mux.selected", move(kept));
  try {
    const own = sessionStorage.getItem("mux.selected");
    if (own) sessionStorage.setItem("mux.selected", move(own));
  } catch { /* storage blocked */ }
  const patch = {};
  for (const f of ["lastCwd", "lastUrl"]) {
    const was = page[f] || {};
    if (!Object.keys(was).some((k) => ids.has(k))) continue;
    // What is kept by id already wins over a name's.
    const now = Object.fromEntries(Object.entries(was).filter(([k]) => !ids.has(k)));
    for (const [k, v] of Object.entries(was)) if (ids.has(k)) now[ids.get(k)] ??= v;
    patch[f] = now;
  }
  if (Object.keys(patch).length) setPage(patch);
  store.set("mux.keysById", "1");
}

// streamHub follows the hub's state over one WebSocket: the environments,
// each with its backend's own state, the update state and the settings. One
// per window, whatever the environments: a browser holds at most six plain
// HTTP connections to a server, and WebSockets don't count against them. A
// WebSocket doesn't reconnect by itself, so this does, with a growing pause.
let hubRetry = 0;
function streamHub() {
  if (!hubKey) { noKey(); return; }
  const ws = hubWS("/hub/ws");
  let opened = false;
  ws.onopen = () => { opened = true; hubRetry = 0; };
  ws.onclose = () => {
    // A WebSocket doesn't tell why it was refused: ask whether the key still holds.
    if (!opened) request("GET", "/hub/info").catch((err) => { if (err.status === 403) noKey(); });
    hubRetry = Math.min(hubRetry + 1, 6);
    setTimeout(streamHub, 500 * hubRetry);
  };
  ws.onmessage = (m) => {
    const hub = JSON.parse(m.data);
    // A new hub (an update, a restart) serves a new page.
    if (hubVersion && hub.version !== hubVersion) { location.reload(); return; }
    hubVersion = hub.version;
    hubPlatform = hub.platform;
    hubKinds = hub.kinds || [];
    hubDesktop = !!hub.desktop;
    hubStateDir = hub.stateDir || "";
    envs = hub.envs || [];
    update = hub.update;
    setTimeout(maybeWhatsNew, 0);
    hubSaved = hub.settings;
    if (!saving) applyHubSettings();
    keysToIds();
    refresh();
    followActivations();
    if ($("setDlg").open && !$("setDlg").contains(document.activeElement?.matches("input, select, textarea") ? document.activeElement : null)) renderSettings();
  };
}

// ---------- new tab and tab settings ----------
// One form for both. The arguments are one text, the single truth; the
// frequent flags are checkboxes, each hidden once the text has that flag.
// New tab asks for a name and a directory; the rest repeats the last tab.
let dlg = null; // {mode: "new"|"edit", kind, key?, env, parent, after, startup, message, checked: Set, argsOpen, orig?}

const words = (s) => s.trim().split(/\s+/).filter(Boolean);
const typed = (flag) => words($("tArgs").value).includes(flag);
// splitArgs takes the frequent flags out of a tab's args: checked, the rest.
function splitArgs(args, kind) {
  const rest = [...(args || [])];
  const checked = new Set();
  for (const f of flagsOf(kind)) {
    const i = rest.indexOf(f);
    if (i >= 0) { checked.add(f); rest.splice(i, 1); }
  }
  return { checked, rest: rest.join(" ") };
}
const dlgFlags = () => flagsOf(dlg.kind).filter((f) => dlg.checked.has(f) && !typed(f));
const dlgArgs = () => [...dlgFlags(), ...words($("tArgs").value)].join(" ");

// urlHost is an address's host, for a browser tab's name.
function urlHost(raw) {
  try { return new URL(/:\/\//.test(raw) ? raw : "http://" + raw).host; } catch { return ""; }
}
// whereLocalhost says whose localhost a browser tab's page sees.
function whereLocalhost(envId) {
  const e = env(envId);
  return e?.kind === "local" ? `Opened from ${e.name}, so localhost is ${kindLabel(e)}.` : `Opened from ${envName(envId)}, so localhost is its localhost.`;
}

function renderDlg() {
  const claude = dlg.kind === "claude", browser = dlg.kind === "browser";
  $("tKinds").hidden = dlg.mode !== "new";
  $("tabDlg").classList.toggle("new", dlg.mode === "new");
  $("tKinds").innerHTML = TAB_KINDS.map((k) => `<button type="button" role="radio" data-kind="${k}" aria-checked="${dlg.kind === k}">${glyph(k)}${TAB_KIND_TEXT[k]}</button>`).join("");
  for (const id of ["tStartupFold", "tArgsFold"]) $(id).hidden = !claude;
  $("tCwdField").hidden = browser;
  $("tUrlField").hidden = !browser;
  $("tShellField").hidden = dlg.kind !== "terminal" || dlg.mode !== "edit";
  $("tUrlHint").textContent = whereLocalhost(dlg.env);
  if (dlg.mode === "new") {
    $("tTitle").textContent = newLabel(dlg.kind);
    $("tFootNote").textContent = claude ? "Same options as your last Claude tab" : browser ? "" : "Opens your default shell";
    $("tOk").textContent = browser ? "Open" : "Start";
  }
  $("tChecks").innerHTML = flagsOf(dlg.kind).filter((f) => !typed(f))
    .map((f) => `<label><input type="checkbox" data-flag="${esc(f)}" ${dlg.checked.has(f) ? "checked" : ""}>${esc(f)}</label>`).join("");
  $("tArgsSum").hidden = dlg.argsOpen;
  $("tArgsSum").textContent = [...dlgFlags().map((f) => FLAG_SHORT[f]), ...($("tArgs").value.trim() ? [$("tArgs").value.trim()] : [])].join(" · ") || "none";
  $("tArgsBtn").setAttribute("aria-expanded", dlg.argsOpen);
  $("tArgsBody").hidden = !dlg.argsOpen;
  $("tStartupSw").setAttribute("aria-checked", dlg.startup);
  $("tStartupBtn").setAttribute("aria-expanded", dlg.startup);
  $("tStartup").hidden = !dlg.startup;
  $("tName").placeholder = browser ? urlHost($("tUrl").value) || "named after the address" : base($("tCwd").value) || "named after the folder";
  $("tPick").hidden = env(dlg.env)?.kind !== "local";
  if (dlg.mode !== "edit") return;
  // A new directory or new arguments restart claude; the startup message
  // is read at each start, so changing it waits for the next one.
  const t = tab(dlg.key);
  const o = dlg.orig;
  if (browser) {
    dlg.restart = false;
    $("tNotice").hidden = true;
    $("tOk").textContent = $("tUrl").value.trim() !== o.url ? "Save and open" : "Save";
    return;
  }
  const dirty = $("tCwd").value.trim() !== o.cwd || dlgArgs() !== o.args || $("tShell").value.trim() !== o.shell;
  dlg.restart = dirty && t && !dead(t);
  $("tNotice").hidden = !dlg.restart;
  $("tNoticeText").textContent = claude ? "Saving restarts claude in this tab. The conversation continues where it was."
    : "Saving restarts the shell in this tab. What runs there now is stopped.";
  $("tOk").textContent = dlg.restart ? "Save and restart" : "Save";
}
for (const id of ["tArgs", "tCwd", "tStartup", "tShell", "tUrl"]) $(id).addEventListener("input", renderDlg);
$("tChecks").addEventListener("change", (e) => {
  const f = e.target.dataset.flag;
  if (!f) return;
  e.target.checked ? dlg.checked.add(f) : dlg.checked.delete(f);
  renderDlg();
});
$("tStartupBtn").onclick = () => {
  dlg.startup = !dlg.startup;
  // The global message already says it; a tab's own would repeat it.
  if (dlg.startup && !$("tStartup").value.trim() && !hubSettings?.startupMessage?.enabled) $("tStartup").value = DEFAULT_STARTUP;
  renderDlg();
  if (dlg.startup) $("tStartup").focus();
};
$("tArgsBtn").onclick = () => {
  dlg.argsOpen = !dlg.argsOpen;
  renderDlg();
  if (dlg.argsOpen) $("tArgs").focus();
};

// The directory completes from the environment's backend as it is typed;
// Tab takes the longest completion they share, like a shell.
let dirs = { prefix: null, list: [] };
let dirsTimer = null;
async function loadDirs() {
  const prefix = $("tCwd").value;
  if (prefix === dirs.prefix || !dlg) return;
  const list = await api(dlg.env, "GET", `/api/dirs?prefix=${encodeURIComponent(prefix)}`).catch(() => []);
  if ($("tCwd").value !== prefix) return;
  dirs = { prefix, list: list || [] };
  $("dirs").innerHTML = dirs.list.map((d) => `<option value="${esc(d)}">`).join("");
}
$("tCwd").addEventListener("input", () => { clearTimeout(dirsTimer); dirsTimer = setTimeout(loadDirs, 120); });
$("tCwd").addEventListener("keydown", async (e) => {
  if (e.key !== "Tab" || e.shiftKey) return;
  const value = $("tCwd").value;
  if (dirs.prefix !== value) await loadDirs();
  const list = dirs.list.filter((d) => d.startsWith(value));
  if (!list.length) return;
  let common = list[0];
  for (const d of list) while (!d.startsWith(common)) common = common.slice(0, -1);
  if (common.length <= value.length) return;
  e.preventDefault();
  $("tCwd").value = common;
  renderDlg();
  loadDirs();
});
// The folder button: the system's folder picker, for this machine only.
$("tPick").onclick = async () => {
  try {
    const { path } = await request("POST", "/hub/pick-folder", { start: $("tCwd").value.trim() });
    if (path) { $("tCwd").value = path; renderDlg(); }
  } catch (err) {
    $("tErr").textContent = err.message;
  }
};

function showDlg() {
  dirs = { prefix: null, list: [] };
  $("dirs").innerHTML = "";
  $("tErr").textContent = "";
  renderDlg();
  $("tabDlg").showModal();
}

// openNew opens New tab for a kind (by default the last one made) in an
// environment and container (parent), after a tab there (after); by default
// next to the selected tab.
function openNew(at = {}, kind = page.lastKind || "claude") {
  const sel = tab(selected);
  let where = at.env ? at : sel ? { env: sel.env, parent: sel.parent || "", after: sel.id } : null;
  if (!where || !canStart(where.env, "terminal")) {
    const e = envs.find((x) => canStart(x.id, "terminal"));
    if (at.env || !e) { say(at.env ? `${envName(at.env)} can't start a tab: ${envWord(env(at.env)) || "it isn't connected yet"}.` : "No environment can start a tab yet."); return; }
    where = { env: e.id, parent: "", after: "" };
  }
  if (kind === "claude" && backendOf(where.env) && !hasClaude(where.env)) {
    openMissing(where.env, () => openNew(where, kind));
    return;
  }
  dlg = { mode: "new", kind, env: where.env, parent: where.parent || "", after: where.after || "", argsOpen: false };
  pickKind(kind);
  $("tMeta").textContent = "in " + placeOf(where.env, dlg.parent);
  $("tName").value = "";
  $("tCwd").value = page.lastCwd[where.env] || home(backendOf(where.env)?.defaultCwd || "");
  // A browser tab starts from the last address opened in that environment.
  $("tUrl").value = page.lastUrl?.[where.env] || "http://localhost:3000";
  $("tShell").value = "";
  $("tClose").hidden = true;
  $("tNotice").hidden = true;
  showDlg();
  $("tName").focus();
}

// pickKind sets New tab to a kind, with the options of its last tab.
function pickKind(kind) {
  const last = page.lastTabs?.[kind] || PAGE_DEFAULTS.lastTabs[kind] || { flags: [] };
  Object.assign(dlg, { kind, startup: !!last.startup, checked: new Set(last.flags || []) });
  $("tStartup").value = last.message || "";
  $("tArgs").value = last.args || "";
}
$("tKinds").addEventListener("click", (e) => {
  const b = e.target.closest("[data-kind]");
  if (!b || b.dataset.kind === dlg.kind) return;
  pickKind(b.dataset.kind);
  renderDlg();
});

function openTabSettings(key) {
  const t = tab(key);
  if (!t) return;
  const { checked, rest } = splitArgs(t.args, t.kind);
  const own = t.startupMessage || { enabled: false, message: "" };
  const startup = own.enabled;
  dlg = { mode: "edit", kind: t.kind, key, env: t.env, startup, checked, argsOpen: true };
  $("tTitle").textContent = "Tab settings";
  $("tName").value = t.name;
  $("tCwd").value = home(t.cwd);
  $("tStartup").value = own.message;
  $("tArgs").value = rest;
  $("tShell").value = t.shell || "";
  $("tUrl").value = t.url || "";
  dlg.orig = { cwd: home(t.cwd), startup, message: own.message.trim(), args: dlgArgs(), shell: t.shell || "", url: t.url || "" };
  $("tMeta").textContent = [crumbOf(t), TAB_KIND_TEXT[t.kind], t.agentSessionId && "session " + t.agentSessionId.slice(0, 8)].filter(Boolean).join(" · ");
  $("tClose").hidden = false;
  $("tFootNote").textContent = "";
  showDlg();
  $("tName").focus();
}

$("tabForm").addEventListener("submit", async (e) => {
  e.preventDefault();
  const message = $("tStartup").value.trim();
  if (dlg.startup && !message) { $("tErr").textContent = "Write the startup message, or turn it off."; return; }
  const browser = dlg.kind === "browser";
  if (browser && !$("tUrl").value.trim()) { $("tErr").textContent = "Type the address to open."; return; }
  const body = browser ? { url: $("tUrl").value.trim() }
    : { cwd: $("tCwd").value.trim(), args: dlgArgs(), startupMessage: { enabled: dlg.startup, message: $("tStartup").value }, shell: $("tShell").value.trim() };
  try {
    if (dlg.mode === "edit") {
      const t = tab(dlg.key);
      const o = dlg.orig;
      const newName = $("tName").value.trim();
      if (newName && newName !== t.name) await renameTab(t, newName);
      if (browser) {
        if (body.url !== o.url) {
          await api(t.env, "PUT", `/api/sessions/${t.id}`, body);
          openPage(t.key, body.url);
        }
        $("tabDlg").close();
        return;
      }
      if (body.cwd !== o.cwd || dlg.startup !== o.startup || message !== o.message || body.args !== o.args || body.shell !== o.shell) {
        if (dlg.restart && t.status === "working" && !(await sure(`Restart ${t.name}?`, "It is working: the turn in progress is cut off. Its conversation continues.", "Save and restart"))) return;
        await api(t.env, "PUT", `/api/sessions/${t.id}`, body);
        if (dlg.restart) await api(t.env, "POST", `/api/sessions/${t.id}/restart`);
      }
      $("tabDlg").close();
      return;
    }
    const envId = dlg.env;
    const s = await api(envId, "POST", "/api/sessions", { ...body, kind: dlg.kind, name: $("tName").value.trim(), parent: dlg.parent, after: dlg.after });
    const lastTabs = { ...page.lastTabs };
    if (dlg.kind === "claude") lastTabs.claude = { startup: dlg.startup, message: $("tStartup").value, args: $("tArgs").value.trim(), flags: FLAGS.filter((f) => dlg.checked.has(f)) };
    setPage({ lastTabs, lastKind: dlg.kind, ...(browser ? { lastUrl: { ...page.lastUrl, [envId]: body.url } } : { lastCwd: { ...page.lastCwd, [envId]: body.cwd } }) });
    $("tabDlg").close();
    added(envId, s);
  } catch (err) {
    $("tErr").textContent = err.message;
  }
});
$("tCancel").onclick = () => $("tabDlg").close();
$("tClose").onclick = async () => { const key = dlg.key; $("tabDlg").close(); await closeTab(key); };

// added shows a tab the backend just made, before its state comes round.
function added(envId, s) {
  const data = backendOf(envId);
  if (data && !data.sessions.some((x) => x.id === s.id)) data.sessions.push(s);
  refresh();
  select(envId + "/" + s.id);
}

// duplicate starts a new tab like t, next to it: a new conversation.
async function duplicate(t) {
  const s = await api(t.env, "POST", "/api/sessions", {
    kind: t.kind, name: t.name + " copy", parent: t.parent || "", after: t.id, cwd: t.cwd,
    args: (t.args || []).join(" "), startupMessage: t.startupMessage || { enabled: false, message: "" }, shell: t.shell || "", url: t.url || "",
  });
  added(t.env, s);
}

// ---------- environments ----------
// Per kind: the target's label, the word for it, a placeholder, the hint.
const kindHints = {
  ssh: ["Host", "host", "devbox", "host, user@host or an alias from ~/.ssh/config. It must take your key without a password prompt."],
  docker: ["Container", "container", "my-container", "A running container with sh in it. Its tabs live as long as the container."],
  wsl: ["Distro", "distro", "Ubuntu", "As wsl -l lists it."],
};
let hostKind = "";
async function fillTargets(kind) {
  hostKind = kind;
  for (const b of $("hKind").children) b.setAttribute("aria-checked", b.dataset.kind === kind);
  const [label, word, ph, hint] = kindHints[kind] || [KIND_TEXT[kind] || kind, "target", "", ""];
  $("hLabel").textContent = label;
  $("hHost").placeholder = ph;
  $("hHint").textContent = hint;
  $("hName").placeholder = `defaults to the ${word}`;
  const names = await request("GET", `/hub/targets/${encodeURIComponent(kind)}`).catch(() => []);
  if (hostKind === kind) $("targets").innerHTML = (names || []).map((n) => `<option value="${esc(n)}">`).join("");
}
$("hKind").onclick = (e) => { const b = e.target.closest("[data-kind]"); if (b) { fillTargets(b.dataset.kind); $("hHost").focus(); } };
function addEnv() {
  $("hKind").innerHTML = hubKinds.map((k) => `<button type="button" role="radio" data-kind="${k}">${KIND_TEXT[k] || k}</button>`).join("");
  // "An SSH host or a Docker container": the kinds this machine can add.
  const names = hubKinds.map((k) => ({ ssh: "an SSH host", docker: "a Docker container", wsl: "a WSL distro" }[k] || k));
  const meta = names.length > 1 ? `${names.slice(0, -1).join(", ")} or ${names.at(-1)}` : names[0] || "";
  $("hMeta").textContent = meta.charAt(0).toUpperCase() + meta.slice(1);
  $("hHost").value = "";
  $("hName").value = "";
  $("hostErr").textContent = "";
  fillTargets(hubKinds[0]);
  $("hostDlg").showModal();
  $("hHost").focus();
}
$("hostCancel").onclick = () => $("hostDlg").close();
$("hostForm").addEventListener("submit", async (e) => {
  e.preventDefault();
  try {
    await request("POST", "/hub/environments", { kind: hostKind, target: $("hHost").value, name: $("hName").value });
    $("hostDlg").close();
  } catch (err) {
    $("hostErr").textContent = err.message;
  }
});

// Environment settings: its name, what it is, how it is.
let envDlgId = "";
function openEnvSettings(envId) {
  const e = env(envId);
  if (!e) return;
  envDlgId = envId;
  $("eTitle").textContent = "Environment settings";
  $("eMeta").textContent = e.kind === "local" ? KIND_TEXT.local : `${KIND_TEXT[e.kind] || e.kind} ${e.target}`;
  $("eName").value = e.name;
  $("eName").disabled = e.kind === "local";
  $("eName").title = e.kind === "local" ? "This machine keeps its name" : "";
  $("eRemove").hidden = e.kind === "local";
  $("eErr").textContent = "";
  renderEnvFacts();
  $("envDlg").showModal();
}
function renderEnvFacts() {
  const e = env(envDlgId);
  if (!e) { $("envDlg").close(); return; }
  const n = tabs.filter((t) => t.env === e.id).length;
  const status = e.state === "connected" ? (e.kind === "local" ? "connected" : `connected · ${e.latency || "<1"} ms`)
    : e.state === "failed" ? `disconnected: ${e.error}` : e.step ? e.step + "…" : "connecting…";
  const c = backendOf(e.id)?.claude;
  const claude = !backendOf(e.id) ? ""
    : c?.path ? `<span class="mono">${esc((c.version || "").replace(/\s*\(.*\)$/, ""))} ${esc(home(c.path))}</span>` : "not installed";
  const facts = [["Status", esc(status)], ["Platform", esc((e.platform || "").replace("-", "/"))], ["Claude", claude], ["Tabs", String(n)]];
  $("eFacts").innerHTML = facts.filter(([, v]) => v).map(([k, v]) => `<span>${k}</span><span>${v}</span>`).join("");
}
$("eFacts").addEventListener("click", (e) => {
  const b = e.target.closest("[data-env-act]");
  if (b) { $("envDlg").close(); envAct(b.dataset.envAct, b.dataset.env); }
});
$("eCancel").onclick = () => $("envDlg").close();
$("eRemove").onclick = async () => { $("envDlg").close(); await envAct("remove", envDlgId); };
$("envForm").addEventListener("submit", async (e) => {
  e.preventDefault();
  const to = $("eName").value.trim();
  try {
    if (!$("eName").disabled && to && to !== env(envDlgId)?.name) await renameEnv(envDlgId, to);
    $("envDlg").close();
  } catch (err) {
    $("eErr").textContent = err.message;
  }
});
// renameEnv changes an environment's name: only its label, as nothing is
// kept by it.
async function renameEnv(envId, to) {
  await request("PUT", `/hub/environments/${encodeURIComponent(envId)}`, { name: to });
}

// Reconnect, remove, settings.
async function envAct(what, envId) {
  const name = envName(envId);
  if (what === "reconnect") {
    const n = tabs.filter((t) => t.env === envId).length;
    if (n && !(await sure(`Reconnect ${name}?`, `Its backend starts again: its ${n} tab${n > 1 ? "s are" : " is"} hung up and resumed.`, "Reconnect"))) return;
    await request("POST", `/hub/environments/${encodeURIComponent(envId)}/reconnect`).catch((err) => say(err.message));
    return;
  }
  if (what === "remove") {
    if (await sure(`Remove ${name}?`, "It is disconnected and taken off the list. Its tabs are hung up and kept there: connecting it again brings them back.", "Remove")) {
      await request("DELETE", `/hub/environments/${encodeURIComponent(envId)}`).catch((err) => say(err.message));
    }
    return;
  }
  if (what === "settings") openEnvSettings(envId);
}

// openMissing asks to install claude where an environment hasn't got it,
// the first time a Claude tab starts there, and goes on to New tab (next)
// once it is.
function openMissing(envId, next) {
  const label = TAB_KIND_TEXT.claude;
  const installer = backendOf(envId)?.claude?.installer || "";
  const name = envName(envId);
  $("iTitle").textContent = `${label} isn't installed on ${name}`;
  const e = env(envId);
  $("iMeta").textContent = [e?.kind === "local" ? KIND_TEXT.local : `${KIND_TEXT[e?.kind] || e?.kind} ${e?.target || name}`, (e?.platform || "").replace("-", "/")].filter(Boolean).join(" · ");
  $("iIntro").textContent = installer ? `Install it there to start a ${label} tab; terminal and browser tabs work without it. This runs the official installer:` : `Install it there by hand to start a ${label} tab; terminal and browser tabs work without it.`;
  $("iCmd").textContent = installer;
  $("iCmd").hidden = !installer;
  $("iState").textContent = "Installed it yourself just now? Check again.";
  $("iOut").textContent = "";
  $("iOut").hidden = true;
  $("iRun").hidden = !installer;
  $("iRun").disabled = false;
  $("iCheck").hidden = false;
  const done = () => { $("installDlg").close(); next(); };
  $("iCheck").onclick = async () => {
    try {
      const c = await api(envId, "POST", "/api/claude/check");
      if (c?.path) done();
      else $("iState").textContent = `Still no claude on ${name}.`;
    } catch (err) {
      $("iState").textContent = err.message;
    }
  };
  $("iRun").onclick = async () => {
    $("iRun").disabled = true;
    $("iCheck").hidden = true;
    $("iOut").hidden = false;
    const started = Date.now();
    const tick = () => { $("iState").textContent = `Installing… ${Math.round((Date.now() - started) / 1000)} s`; };
    tick();
    const timer = setInterval(tick, 1000);
    let result = { error: "the connection to the installer broke" };
    try {
      // The installer's output comes as JSON lines while it runs.
      await streamLines(`/env/${encodeURIComponent(envId)}/api/claude/install`, (msg) => {
        if (msg.out === undefined) { result = msg; return; }
        const out = $("iOut");
        // eslint-disable-next-line no-control-regex -- the terminal escapes are what it strips
        out.textContent += msg.out.replace(/\x1b\[[0-9;?]*[A-Za-z]/g, "");
        out.scrollTop = out.scrollHeight;
      });
    } catch (err) {
      result = { error: err.message };
    }
    clearInterval(timer);
    if (result.done && hasClaude(envId)) { done(); return; }
    $("iState").textContent = `The installer failed after ${Math.round((Date.now() - started) / 1000)} s: ${result.error || "no claude found afterwards"}`;
    $("iRun").disabled = false;
    $("iCheck").hidden = false;
  };
  $("iClose").onclick = () => $("installDlg").close();
  $("installDlg").showModal();
}

// ---------- updates ----------
async function applyUpdate() {
  const working = tabs.filter((t) => t.status === "working");
  const text = working.length
    ? `${working.length} tab${working.length > 1 ? "s are" : " is"} working (${working.map((t) => t.name).join(", ")}): the turn${working.length > 1 ? "s" : ""} in progress get${working.length > 1 ? "" : "s"} cut off. Every tab resumes after the restart.`
    : "Every tab is hung up and resumes after the restart.";
  if (!(await sure(`Update to ${update.latest} and restart?`, text, "Update and restart"))) return;
  installVersion(update.latest);
}
$("updatebar").addEventListener("click", (e) => { if (e.target.closest("[data-up=apply]")) applyUpdate(); });

// ---------- what's new ----------
// After an update, the first window on the new version shows its
// highlights once; Settings › Updates opens them again. The notes ship
// inside the build (internal/hub/whatsnew.json).
const NEWS_ICONS = { browser: SHAPES.browser, term: SHAPES.terminal, claude: SHAPES.claude, bolt: "M7.9 1.2 L3 7.8 H6.4 L5.8 12.8 L11 5.9 H7.5 Z" };
let newsShown = false; // this window asked already
function showWhatsNew(after) {
  const u = update || {};
  const n = u.whatsNew;
  if (!n) return;
  $("nIcon").innerHTML = markSvg(40);
  $("nTitle").textContent = `What's new in ${n.version.replace(/^v/, "")}`;
  $("nMeta").textContent = after && u.updatedFrom ? `Updated from ${u.updatedFrom.replace(/^v/, "")} ${dayAndTime(u.updatedAt)} · your tabs kept running` : `claude-mux ${hubVersion}`;
  $("nBody").innerHTML = n.highlights.slice(0, 3).map((h) => `<div class="hl"><span class="ic"><svg width="14" height="14" viewBox="0 0 14 14" aria-hidden="true"><path fill-rule="evenodd" d="${NEWS_ICONS[h.icon] || NEWS_ICONS.bolt}" fill="var(--accent)"/></svg></span>
    <span><b>${esc(h.title)}</b><span class="t">${esc(h.text)}</span></span></div>`).join("") + (n.more ? `<div class="more">${esc(n.more)}</div>` : "");
  const back = after && (u.kept || []).some((k) => k.version === u.updatedFrom) ? u.updatedFrom : "";
  $("nBack").hidden = !back;
  $("nBack").innerHTML = back ? `Something broke? <b>Go back to ${esc(back.replace(/^v/, ""))}</b>` : "";
  $("nBack").dataset.v = back;
  $("newsDlg").dataset.after = after ? "1" : "";
  if (!$("newsDlg").open) $("newsDlg").showModal();
  $("nOk").focus();
}
// Once per update: whichever window shows it tells the hub, so the others don't.
function maybeWhatsNew() {
  if (newsShown || !update?.showWhatsNew || document.querySelector("dialog[open]")) return;
  newsShown = true;
  showWhatsNew(true);
}
$("newsDlg").addEventListener("close", () => {
  if ($("newsDlg").dataset.after) request("POST", "/hub/update/seen").catch(() => {});
  terms.get(selected)?.term.focus();
});
$("nOk").onclick = () => $("newsDlg").close();
$("nX").onclick = () => $("newsDlg").close();
$("nAll").onclick = () => openLink(`https://github.com/askolesov/claude-mux/releases/tag/${update?.whatsNew?.version || hubVersion}`);
$("nBack").onclick = () => {
  const v = $("nBack").dataset.v;
  $("newsDlg").close();
  openSettings("updates");
  pickedVersion = v;
  renderSettings();
};

// installVersion restarts claude-mux on a release of its channel: an
// update, a release candidate, or going back. On success the hub restarts,
// and the page reloads when the new one answers.
async function installVersion(version) {
  let result = { error: "the connection to the hub broke" };
  try {
    await streamLines("/hub/update/install", (msg) => { if (!msg.step) result = msg; }, { version });
  } catch (err) {
    result = { error: err.message };
  }
  if (result.error) say(`Installing ${version} failed: ${result.error}`);
}

// ---------- settings ----------
// A modal of short sections, one row per setting. Environments are managed
// in the tree; new tabs repeat the last one.
let checking = false; // Check now is waiting for its answer
let listing = false; // the Updates tab is fetching the release list

function openSettings(which = "general") {
  settingsTab = which;
  pickedVersion = null;
  renderSettings();
  $("setDlg").showModal();
}
$("sX").onclick = () => $("setDlg").close();
$("setDlg").addEventListener("close", () => terms.get(selected)?.term.focus());

const swRow = (label, on, attrs) => `<button type="button" class="srow" role="switch" aria-checked="${!!on}" ${attrs}><span>${label}</span><span class="switch"></span></button>`;
const pageSw = (key, label) => swRow(label, page[key], `data-page="${key}"`);
const segOf = (key, opts) => `<div class="seg">${opts.map(([v, l]) => `<button type="button" data-page-set="${key}" data-v="${v}" aria-pressed="${page[key] === v}">${l}</button>`).join("")}</div>`;
const sRow = (label, control, cls = "") => `<div class="srow ${cls}"><span>${label}</span>${control}</div>`;

let settingsTab = "general";
let pickedVersion = null; // the release picked in Settings › Updates; null for the channel's latest
$("sTabs").addEventListener("click", (e) => {
  const b = e.target.closest("[data-stab]");
  if (!b) return;
  settingsTab = b.dataset.stab;
  renderSettings();
});
function renderSettings() {
  for (const b of $("sTabs").querySelectorAll("[data-stab]")) b.setAttribute("aria-selected", b.dataset.stab === settingsTab);
  $("sUpDot").hidden = !update?.latest;
  $("sState").textContent = home(hubStateDir);
  if (settingsTab === "updates") {
    // After a start the list is empty until a check: fetch it once here.
    if (update && !update.dev && !update.listed && !checking && !listing) {
      listing = true;
      request("POST", "/hub/update/check").catch(() => {}).finally(() => { listing = false; });
    }
    renderUpdates();
    return;
  }
  const s = hubSettings || {};
  const startup = s.startupMessage || { enabled: false, message: "" };
  const notifyAsk = !hubDesktop && typeof Notification !== "undefined" && Notification.permission === "default";
  $("sBody").innerHTML = `
    <div class="ssec">Appearance</div>
    ${sRow("Theme", segOf("theme", [["auto", "Auto"], ["light", "Light"], ["dark", "Dark"]]))}
    ${sRow(`<label for="sTerm">Terminal colours</label>`, `<select id="sTerm">${TERM_THEME_NAMES.map(([k, l]) => `<option value="${k}" ${page.termTheme === k ? "selected" : ""}>${l}</option>`).join("")}</select>`)}
    ${pageSw("termScrollbar", "Terminal scroll bar")}
    ${sRow("Terminal font size", `<div class="stepper"><button type="button" data-font="-1" aria-label="Smaller">−</button><span>${page.termSize}</span><button type="button" data-font="1" aria-label="Larger">+</button></div>`)}
    ${sRow("Tab rows", segOf("tabRows", [["two", "Detailed"], ["one", "Compact"]]))}
    <div class="ssec">Tabs</div>
    ${closeRow()}
    ${swRow("Startup message for every Claude tab", startup.enabled, `id="sStartup"`)}
    <textarea id="sStartupText" class="stext" rows="2" maxlength="4000" aria-label="Startup message for every Claude tab"
      placeholder="Sent first, before a tab's own, whenever claude starts again in any tab" ${startup.enabled ? "" : "hidden"}>${esc(startup.message || "")}</textarea>
    <div class="ssec">Notifications</div>
    ${pageSw("notifyNeeds", "When a tab needs me")}
    ${pageSw("notifyReady", "When a tab finishes")}
    ${pageSw("notifyAway", "Only while I am in another window")}
    ${notifyAsk ? sRow(`<span class="quiet">This browser asks first</span>`, `<button type="button" class="btn small" id="sAllow">Allow</button>`) : ""}
`;
}

// Settings › Updates (docs/redesign, Settings*.dc.html), one thing per row:
// the installed version, the channel, that channel's releases, one button
// named for what picking one does (Update to, Install for an RC, Go back
// to; no extra confirmation: the button says it), then automatic checks
// and how often. The hub says which releases are RCs and which are older.
const plainVer = (v) => String(v || "").replace(/^v/, "");
const rcTag = (rc) => (rc ? `<span class="rctag">RC</span>` : "");
function renderUpdates() {
  const u = update || {};
  const s = hubSettings || {};
  const days = s.everyDays || 1;
  const rc = u.channel === "rc";
  const list = u.releases || [];
  if (!list.some((r) => r.version === pickedVersion)) pickedVersion = null;
  const pick = list.find((r) => r.version === pickedVersion) || list.find((r) => r.latest) || list[0];
  let checked = checking ? "checking…" : u.lastCheck ? `checked ${shortWhen(u.lastCheck)}` : "not checked yet";
  if (u.error && !checking) checked = `<span title="${esc(u.error)}">check failed</span>`;
  const now = u.updating || checking ? "" : `<button type="button" class="link" id="sNow">Check now</button>`;
  let action = "";
  if (u.dev) {
    action = `<div class="uprow"><span class="quiet">A development build, which doesn't update.</span></div>`;
  } else if (u.updating) {
    action = `<div class="uprow"><span class="quiet">${esc(u.step || "Starting")}…</span></div>`;
  } else if (pick && !pick.installed) {
    const older = pick.older;
    const news = pick.url ? ` <button type="button" class="link" data-notes="${esc(pick.url)}">What's new</button>` : "";
    const [text, label, cls] = older
      ? [`Restarts on ${esc(plainVer(pick.version))}. Tabs and sessions stay; automatic updates pause.`, `Go back to ${plainVer(pick.version)}`, "amber-line"]
      : pick.rc ? [`A release candidate, may have rough edges. Restarts the app.${news}`, `Install ${plainVer(pick.version)}`, "primary"]
        : [`Restarts the app; your tabs keep running.${news}`, `Update to ${plainVer(pick.version)}`, "primary"];
    action = `<div class="uprow"><span class="${older ? "warn" : "quiet"}">${text}</span><button type="button" class="btn act ${cls}" id="sDo" data-v="${esc(pick.version)}">${esc(label)}</button></div>`;
  } else if (pick?.installed) {
    const news = u.whatsNew ? ` <button type="button" class="link" id="sNews">What's new</button>` : "";
    action = `<div class="uprow"><span class="quiet">${pick.latest ? `You're on the latest ${pick.rc ? "release candidate" : "stable version"}.` : "This is the version you have."}${news}</span></div>`;
  }
  const option = (r) => `<option value="${esc(r.version)}" ${r === pick ? "selected" : ""}>${esc(plainVer(r.version))}${r.installed ? " · installed" : r.latest ? " · latest" : ""}</option>`;
  $("sBody").innerHTML = `
    <div class="ssec">Version</div>
    ${sRow("Installed", `<span class="inst"><span class="mono">${esc(plainVer(hubVersion))}</span>${rcTag(list.find((r) => r.installed)?.rc)}${u.dev ? "" : `<span class="quiet">· ${checked}${now ? " ·" : ""}</span>${now}`}</span>`)}
    ${sRow(`<span>Channel<span class="sub">${rc ? "All releases, RCs included" : "Stable releases only"}</span></span>`,
    `<div class="seg" role="radiogroup" aria-label="Channel">${[["stable", "Stable"], ["rc", "Release candidate"]].map(([c, l]) => `<button type="button" role="radio" data-channel="${c}" aria-checked="${(rc ? "rc" : "stable") === c}">${l}</button>`).join("")}</div>`, "tall")}
    ${list.length ? sRow(`<label for="sVer">Version</label>`, `<select id="sVer" ${u.updating ? "disabled" : ""}>${list.map(option).join("")}</select>`, "mid") : ""}
    ${action}
    <div class="ssec">Automatic updates</div>
    ${swRow("Check for updates automatically", !!s.checkUpdates, `id="sCheck"`)}
    ${sRow("How often", `<div class="seg ${s.checkUpdates ? "" : "off"}" role="radiogroup" aria-label="How often">${[[1, "Daily"], [7, "Weekly"]].map(([d, l]) => `<button type="button" role="radio" data-days="${d}" aria-checked="${(days >= 7 ? 7 : 1) === d}" ${s.checkUpdates ? "" : "disabled"}>${l}</button>`).join("")}</div>`, s.checkUpdates ? "" : "off")}`;
}

$("sBody").addEventListener("click", async (e) => {
  const t = e.target;
  const set = t.closest("[data-page-set]");
  if (set) { setPage({ [set.dataset.pageSet]: set.dataset.v }); renderSettings(); return; }
  const sw = t.closest("[data-page]");
  if (sw) { setPage({ [sw.dataset.page]: !page[sw.dataset.page] }); renderSettings(); return; }
  const font = t.closest("[data-font]");
  if (font) { setPage({ termSize: Math.min(20, Math.max(10, page.termSize + Number(font.dataset.font))) }); renderSettings(); return; }
  if (t.closest("#sAllow")) { await Notification.requestPermission(); renderSettings(); return; }
  if (t.closest("#sCheck")) { saveSettings({ checkUpdates: !hubSettings?.checkUpdates }); renderSettings(); return; }
  if (t.closest("#sStartup")) {
    const was = hubSettings?.startupMessage || { enabled: false, message: "" };
    saveSettings({ startupMessage: { enabled: !was.enabled, message: was.message || DEFAULT_STARTUP } });
    renderSettings();
    if (!was.enabled) $("sStartupText").focus();
    return;
  }
  if (t.closest("#sNow")) {
    checking = true;
    renderSettings();
    await request("POST", "/hub/update/check").catch(() => {}); // a failed check shows as update.error
    checking = false;
    setTimeout(renderSettings, 150); // the hub's message with the result comes first
    return;
  }
  const days = t.closest("[data-days]");
  if (days) { saveSettings({ everyDays: Number(days.dataset.days) }); renderSettings(); return; }
  const notes = t.closest("[data-notes]");
  if (notes) { openLink(notes.dataset.notes); return; }
  if (t.closest("#sNews")) { $("setDlg").close(); showWhatsNew(false); return; }
  const ch = t.closest("[data-channel]");
  if (ch) { pickedVersion = null; saveSettings({ channel: ch.dataset.channel }); renderSettings(); return; }
  const go = t.closest("#sDo");
  if (go) { $("setDlg").close(); installVersion(go.dataset.v); }
});
$("sLog").onclick = () => request("POST", "/hub/open-log").catch((err) => say(err.message));
// The global startup message saves as it is typed (saveSettings waits for a pause).
$("sBody").addEventListener("input", (e) => {
  if (e.target.id === "sStartupText") saveSettings({ startupMessage: { enabled: true, message: e.target.value } });
});
$("sBody").addEventListener("change", (e) => {
  const t = e.target;
  if (t.id === "sTerm") setPage({ termTheme: t.value });
  if (t.id === "sVer") { pickedVersion = t.value; renderSettings(); }
  if (t.id === "sClose") { setPage({ closeAsk: t.value, closeNeverByAsk: false }); renderSettings(); }
});

// ---------- jump and move to ----------
// Jump: fuzzy search over the tabs, waiting ones first, then a few
// actions. Move to… lists the groups a tab can go into, the same way.
let pal = { mode: "jump", items: [], on: 0, tab: null };
function openPalette(mode = "jump", t = null) {
  pal = { mode, items: [], on: 0, tab: t };
  $("pIn").value = "";
  $("pIn").placeholder = mode === "move" ? `Move ${t.name} to…` : "Jump to a tab, or type > for actions";
  $("pFoot").innerHTML = mode === "move"
    ? `<span><kbd>↑↓</kbd> move</span><span><kbd>↵</kbd> move here</span><span class="gap"></span><span>Groups in ${esc(envName(t.env))}</span>`
    : `<span><kbd>↑↓</kbd> move</span><span><kbd>↵</kbd> open</span><span><kbd>${MOD}⌫</kbd> close tab</span><span class="gap"></span><span>Waiting tabs first</span>`;
  $("palette").classList.add("open");
  renderPalette();
  $("pIn").focus();
}
function closePalette() {
  $("palette").classList.remove("open");
  terms.get(selected)?.term.focus();
}
// fuzzy: every character of q, in order, in s.
function fuzzy(s, q) {
  s = s.toLowerCase();
  let i = 0;
  for (const c of q.toLowerCase()) { i = s.indexOf(c, i); if (i < 0) return false; i++; }
  return true;
}
const ACTIONS = [["new-claude", "New Claude", NEW_KEYS.claude], ["new-terminal", "New terminal", NEW_KEYS.terminal], ["new-browser", "New browser tab", NEW_KEYS.browser], ["new-group", "New group", GROUP_KEY], ["new-window", "New window", MOD + "N"], ["tab-settings", "Tab settings", MOD + "I"], ["settings", "Settings", MOD + ","]];
function renderPalette() {
  if (!$("palette").classList.contains("open")) return;
  const raw = $("pIn").value;
  let html = "", i = 0;
  const item = (inner) => `<button class="item ${i === pal.on ? "on" : ""}" data-i="${i++}">${inner}</button>`;
  if (pal.mode === "move") {
    const t = pal.tab;
    const all = [{ parent: "", label: envName(t.env) }];
    const add = (parent) => { for (const k of kids(t.env, parent)) if (k.group) { all.push({ parent: k.group.id, label: placeOf(t.env, k.group.id) }); add(k.group.id); } };
    add("");
    const q = raw.trim().toLowerCase();
    // Groups whose name has the text as typed first, then looser matches.
    const plain = (c) => (c.label.toLowerCase().split(" / ").pop().includes(q) ? 0 : 1);
    const found = all.filter((c) => c.parent !== (t.parent || "") && fuzzy(c.label, q)).sort((a, b) => plain(a) - plain(b));
    pal.items = found.map((c) => ({ into: c.parent }));
    pal.on = Math.min(pal.on, Math.max(0, pal.items.length - 1));
    for (const c of found) html += item(`<span class="pad"></span><span class="label">${esc(c.label)}</span>`);
    $("pItems").innerHTML = html || `<div class="empty">No other group here.</div>`;
  } else {
    const actionsOnly = raw.startsWith(">");
    let q = actionsOnly ? raw.slice(1).trim() : raw.trim();
    // "claude", "term" or "web" first keeps that kind.
    const first = q.split(/\s+/)[0].toLowerCase();
    const only = { claude: "claude", term: "terminal", terminal: "terminal", web: "browser", browser: "browser" }[first];
    if (only) q = q.slice(first.length).trim();
    const vis = visual();
    const found = actionsOnly ? [] : vis.filter((t) => (!only || t.kind === only) && fuzzy(`${t.name} ${t.note || ""} ${crumbOf(t)} ${t.branch || ""}`, q))
      .sort((a, b) => look(a).rank - look(b).rank || vis.indexOf(a) - vis.indexOf(b));
    const actions = ACTIONS.filter(([k, l]) => fuzzy(l, q) && (k !== "tab-settings" || selected));
    pal.items = [...found.map((t) => ({ tab: t })), ...actions.map((a) => ({ action: a[0] }))];
    pal.on = Math.min(pal.on, Math.max(0, pal.items.length - 1));
    if (found.length) html += `<div class="sec">Tabs</div>`;
    for (const t of found) {
      const l = look(t);
      const where = crumbOf(t) + (t.kind === "terminal" && t.runsClaude ? " · claude in a terminal" : "");
      html += item(`${glyph(t.kind, t)}<span class="name">${esc(t.name)}${noteOf(t)}</span><span class="where">${esc(where)}</span>
        <span class="st" style="color:var(--${l.ink || l.color})">${l.word}</span><kbd></kbd>`);
    }
    if (actions.length) html += `<div class="sec">Actions</div>`;
    for (const [a2, l, k] of actions) {
      const kind = a2.startsWith("new-") && TAB_KINDS.includes(a2.slice(4)) ? a2.slice(4) : "";
      html += item(`${kind ? glyph(kind) : `<span class="slot"></span>`}<span class="label">${esc(l)}</span><kbd>${k}</kbd>`);
    }
    $("pItems").innerHTML = html || `<div class="empty">Nothing matches.</div>`;
  }
  $("pItems").querySelector(".on")?.scrollIntoView({ block: "nearest" });
}
function runPalette(i) {
  const it = pal.items[i];
  if (!it) return;
  const t = pal.tab;
  closePalette();
  if (it.into !== undefined) {
    for (const g of [...pathOf(t.env, it.into)]) setCollapsed("g:" + t.env + "/" + g.id, false);
    place(t.env, t.id, { parent: it.into, before: "", after: "" });
    return;
  }
  if (it.tab) { select(it.tab.key); return; }
  if (it.action.startsWith("new-") && TAB_KINDS.includes(it.action.slice(4))) openNew({}, it.action.slice(4));
  if (it.action === "new-group") newGroupNear();
  if (it.action === "new-window") newWindow();
  if (it.action === "tab-settings") openTabSettings(selected);
  if (it.action === "settings") openSettings();
}
$("pIn").addEventListener("input", () => { pal.on = 0; renderPalette(); });
$("pIn").addEventListener("keydown", (e) => {
  const mod = isMac ? e.metaKey : e.ctrlKey;
  if (e.key === "ArrowDown") { pal.on = Math.min(pal.on + 1, pal.items.length - 1); renderPalette(); e.preventDefault(); }
  if (e.key === "ArrowUp") { pal.on = Math.max(pal.on - 1, 0); renderPalette(); e.preventDefault(); }
  if (e.key === "Enter") { runPalette(pal.on); e.preventDefault(); }
  if (e.key === "Escape") { closePalette(); e.preventDefault(); }
  // ⌘⌫ closes the highlighted tab, asking first if Settings say so.
  if (mod && e.key === "Backspace" && pal.items[pal.on]?.tab) {
    e.preventDefault();
    const key = pal.items[pal.on].tab.key;
    $("palette").classList.remove("open");
    closeTab(key).then(() => { $("palette").classList.add("open"); renderPalette(); $("pIn").focus(); });
  }
});
$("pItems").addEventListener("click", (e) => { const b = e.target.closest("[data-i]"); if (b) runPalette(Number(b.dataset.i)); });
$("pItems").addEventListener("mousemove", (e) => {
  const b = e.target.closest("[data-i]");
  if (b && Number(b.dataset.i) !== pal.on) { pal.on = Number(b.dataset.i); for (const x of $("pItems").querySelectorAll(".item")) x.classList.toggle("on", x === b); }
});
$("palette").addEventListener("pointerdown", (e) => { if (e.target === $("palette")) closePalette(); });
$("jump").onclick = () => openPalette();
$("jumpKey").textContent = MOD + "K";
$("newTab").title = `New tab (${MOD}T), next to the selected tab`;
$("settings").title = `Settings (${MOD},)`;

// ---------- the sidebar ----------
$("new2").onclick = () => openNew();
// + opens a small menu of the kinds; without it, ⌘T makes the last kind
// and ⌥N, ⌥T, ⌥B a Claude, terminal or browser tab.
$("newTab").onclick = () => {
  const r = $("newTab").getBoundingClientRect();
  openMenu({ x: Math.max(8, r.right - 117), y: r.bottom + 4 }, { kind: "plus" });
};
$("settings").onclick = () => openSettings();
$("head").addEventListener("click", (e) => {
  if (e.target.closest("#tabMore")) { openTabSettings(selected); return; }
  const t = tab(selected);
  if (t?.kind !== "browser") return;
  if (e.target.closest("#pBack")) pageCmd(t.key, "back");
  else if (e.target.closest("#pFwd")) pageCmd(t.key, "forward");
  else if (e.target.closest("#pReload")) pageCmd(t.key, e.shiftKey ? "hard-reload" : views.get(t.key)?.loading ? "stop" : "reload");
  else if (e.target.closest("#pOut")) openExternal(t);
});
$("head").addEventListener("keydown", (e) => {
  if (e.target.id !== "pAddr") return;
  const t = tab(selected);
  if (e.key === "Enter" && t) { e.preventDefault(); goTo(t, e.target.value.trim()); e.target.blur(); }
  if (e.key === "Escape") { e.target.value = pageAddress(t); e.target.blur(); }
});

$("list").addEventListener("click", (e) => {
  if (e.target.closest(".rename")) return;
  const b = e.target.closest("button[data-env-act]");
  if (b) { envAct(b.dataset.envAct, b.dataset.env); return; }
  if (e.target.closest("[data-connect]")) { addEnv(); return; }
  const row = e.target.closest(".trow");
  if (!row) return;
  if (row.dataset.kind === "tab") { select(row.dataset.key); return; }
  toggle(row.dataset.fid);
});
$("list").addEventListener("dblclick", (e) => {
  const row = e.target.closest(".trow");
  if (row && (row.dataset.kind === "group" || row.dataset.kind === "tab") && !e.target.closest("button")) startRename(row.dataset.fid);
});

function toggle(fid) {
  setCollapsed(fid, !collapsed.has(fid));
  render();
}

// newGroup makes a group named "New group" in a container, after a child of
// it or at its end, then names it in place: Enter keeps it, Esc removes it.
async function newGroup(envId, parent, after = "") {
  try {
    const g = await api(envId, "POST", "/api/groups", { name: "New group", parent, after });
    const data = backendOf(envId);
    if (data && !groupOf(envId, g.id)) data.groups = [...(data.groups || []), g];
    setCollapsed("env:" + envId, false);
    for (const p of pathOf(envId, parent)) setCollapsed("g:" + envId + "/" + p.id, false);
    startRename("g:" + envId + "/" + g.id, true);
  } catch (err) {
    say(err.message);
  }
}
// newGroupNear makes a group next to the focused row in the tree, or
// else the selected tab.
function newGroupNear() {
  const row = document.activeElement?.closest?.("#list .trow");
  if (row?.dataset.kind === "env") { newGroup(row.dataset.env, ""); return; }
  if (row) { newGroup(row.dataset.env, row.dataset.parent || "", row.dataset.node); return; }
  const t = tab(selected);
  if (t) { newGroup(t.env, t.parent || "", t.id); return; }
  const e = envs.find((x) => backendOf(x.id));
  if (e) newGroup(e.id, "");
}

// ---------- renaming ----------
// Tabs, groups and environments rename in place; local keeps its name. A
// Claude tab's new name goes to claude as /rename (the backend's Rename).
const canRename = (row) => row.dataset.kind === "group" || row.dataset.kind === "tab" || (row.dataset.kind === "env" && env(row.dataset.env)?.kind !== "local");
function startRename(fid, fresh = false) {
  editing = { fid, fresh };
  render();
}
async function finishRename(input, save) {
  const { fid, fresh } = editing || { fid: input.dataset.rename };
  const to = input.value.trim();
  editing = null;
  try {
    if (fid.startsWith("env:")) {
      const envId = fid.slice(4);
      if (save && to && to !== env(envId)?.name) await renameEnv(envId, to);
    } else if (fid.startsWith("t:")) {
      const t = tab(fid.slice(2));
      if (save && t && to && to !== t.name) await renameTab(t, to);
    } else {
      const [envId, id] = fid.slice(2).split("/");
      if (!save && fresh) await api(envId, "DELETE", `/api/groups/${id}`);
      else if (save && to && to !== groupOf(envId, id)?.name) await api(envId, "PUT", `/api/groups/${id}`, { name: to });
    }
  } catch (err) {
    say(err.message);
  }
  render();
  $("list").querySelector(`.trow[data-fid="${CSS.escape(fid)}"]`)?.focus();
}
$("list").addEventListener("keydown", (e) => {
  const input = e.target.closest(".rename");
  if (!input) return;
  e.stopPropagation();
  if (e.key === "Enter") { e.preventDefault(); finishRename(input, true); }
  if (e.key === "Escape") { e.preventDefault(); finishRename(input, false); }
});
$("list").addEventListener("focusout", (e) => { if (e.target.matches?.(".rename") && editing) finishRename(e.target, true); });
// renameTab names a tab, at once on the page.
async function renameTab(t, name) {
  await api(t.env, "PUT", `/api/sessions/${t.id}/name`, { name });
  t.name = name;
  const s = sessionsOf(t.env).find((x) => x.id === t.id);
  if (s) s.name = name;
  render();
}

// ---------- moving ----------
// Drag a tab or a group: onto a group or an environment (its middle) to go
// in at the end, or between rows, where the line's left edge is the depth
// it lands at: drag left or right to go up or down a level. Only within
// its environment, and a group never into itself. Environments drag by
// their headers, anywhere on another environment: its top half before,
// its bottom half after.
function dropSide(el, e) {
  const r = el.getBoundingClientRect();
  return e.clientY < r.top + r.height / 2 ? "before" : "after";
}
function clearDrop() {
  for (const t of $("list").querySelectorAll(".drop-before, .drop-after, .drop-into")) t.classList.remove("drop-before", "drop-after", "drop-into");
  $("dropline").hidden = true;
}
const envTarget = (e) => (dragEnv ? e.target.closest(".envblock") : null);
const inside = (row, id) => row.dataset.node === id || row.dataset.path.split("/").includes(id);
// nodeDrop is where the dragged node would land, from the row under the
// pointer: {parent, before | after, into?, row?, line?}.
function nodeDrop(e) {
  const el = e.target.closest(".trow");
  if (!drag || !el || el.dataset.env !== drag.env) return null;
  const rows = [...el.closest(".envblock").querySelectorAll(".trow")].filter((r) => r.dataset.kind === "env" || !inside(r, drag.id));
  if (!rows.includes(el)) return null; // the dragged group's own rows
  const r = el.getBoundingClientRect();
  const y = (e.clientY - r.top) / r.height;
  const container = el.dataset.kind !== "tab";
  if (container && y > 0.25 && y < 0.75) return { parent: el.dataset.node, into: el };
  const i = rows.indexOf(el);
  const [a, b] = y < 0.5 ? [rows[i - 1], el] : [el, rows[i + 1]];
  if (!a) return null; // above the environment's own header
  const depth = (row) => Number(row.dataset.depth);
  const open = (row) => row.dataset.kind !== "tab" && row.getAttribute("aria-expanded") === "true";
  const max = open(a) ? depth(a) + 1 : depth(a);
  const min = b ? depth(b) : 1;
  const want = Math.round((e.clientX - $("list").getBoundingClientRect().left - pad(0) - 8) / INDENT);
  const d = Math.max(min, Math.min(max, want, 99), 1);
  const lineAt = { top: (y < 0.5 ? r.top : r.bottom), left: pad(d) };
  if (open(a) && d === depth(a) + 1) {
    return { parent: a.dataset.node, before: b && b.dataset.parent === a.dataset.node ? b.dataset.node : "", line: lineAt };
  }
  // The node at depth d that a is, or is inside: the new one goes after it.
  const x = depth(a) === d ? a : rows.find((row) => row.dataset.node === a.dataset.path.split("/")[d - 1]);
  if (!x) return null;
  return { parent: x.dataset.parent || "", after: x.dataset.node, line: lineAt };
}
$("list").addEventListener("dragstart", (e) => {
  const row = e.target.closest(".trow");
  if (!row || editing) return;
  if (row.dataset.kind === "env") dragEnv = row.dataset.env;
  else { drag = { env: row.dataset.env, id: row.dataset.node, kind: row.dataset.kind }; row.classList.add("dragging"); }
  e.dataTransfer.effectAllowed = "move";
  e.dataTransfer.setData("text/plain", dragEnv || drag.id);
});
$("list").addEventListener("dragover", (e) => {
  const he = envTarget(e);
  if (he) {
    e.preventDefault();
    clearDrop();
    if (he.dataset.env !== dragEnv) he.classList.add("drop-" + dropSide(he, e));
    return;
  }
  clearDrop();
  const at = nodeDrop(e);
  if (!at) return;
  e.preventDefault();
  if (at.into) { at.into.classList.add("drop-into"); return; }
  // The line sits in the sidebar, over the list.
  const side = $("list").parentElement.getBoundingClientRect();
  const list = $("list").getBoundingClientRect();
  const line = $("dropline");
  line.hidden = false;
  line.style.top = at.line.top - side.top - 1 + "px";
  line.style.left = list.left - side.left + 8 + at.line.left + "px";
  line.style.width = list.width - 16 - at.line.left + "px";
});
$("list").addEventListener("drop", async (e) => {
  const he = envTarget(e);
  if (he) {
    e.preventDefault();
    if (he.dataset.env === dragEnv) return;
    const ids = envs.map((x) => x.id).filter((id) => id !== dragEnv);
    ids.splice(ids.indexOf(he.dataset.env) + (dropSide(he, e) === "after" ? 1 : 0), 0, dragEnv);
    envs = ids.map((id) => env(id));
    await request("PUT", "/hub/environments/order", { ids }).catch((err) => say(err.message));
    return;
  }
  const at = nodeDrop(e);
  if (!at) return;
  e.preventDefault();
  const { env: envId, id } = drag;
  if (at.into) setCollapsed(at.into.dataset.fid, false);
  await place(envId, id, { parent: at.parent, before: at.before || "", after: at.after || "" });
});
$("list").addEventListener("dragend", () => {
  dragEnv = null;
  drag = null;
  clearDrop();
  render();
});
async function place(envId, id, where) {
  await api(envId, "PUT", `/api/nodes/${id}/place`, where).catch((err) => say(err.message));
}
// ---------- the tree by keyboard ----------
// ↑/↓ move, → unfolds or steps in, ← folds or steps out, Enter opens a tab
// or folds, Home/End, F2 renames, ⌫ deletes a group, the Menu key or ⇧F10
// opens the row's menu, typing a name jumps to it.
let typeahead = { text: "", at: 0 };
$("list").addEventListener("keydown", (e) => {
  const row = e.target.closest?.(".trow");
  if (!row || e.target.closest(".rename") || e.metaKey || e.ctrlKey || e.altKey) return;
  const rows = [...$("list").querySelectorAll(".trow")];
  const i = rows.indexOf(row);
  const go = (r) => { if (!r) return; for (const x of rows) x.tabIndex = -1; r.tabIndex = 0; r.focus(); };
  const container = row.dataset.kind !== "tab";
  const open = row.getAttribute("aria-expanded") === "true";
  const parentRow = () => rows.slice(0, i).reverse().find((r) => Number(r.dataset.depth) < Number(row.dataset.depth));
  let handled = true;
  if (e.key === "ContextMenu" || (e.key === "F10" && e.shiftKey)) {
    const r = row.getBoundingClientRect();
    openMenu({ x: r.left + Math.min(pad(Number(row.dataset.depth)) + 18, 28), y: r.bottom - 4 }, targetOf(row));
  } else if (e.shiftKey) handled = false;
  else if (e.key === "ArrowDown") go(rows[i + 1]);
  else if (e.key === "ArrowUp") go(rows[i - 1]);
  else if (e.key === "Home") go(rows[0]);
  else if (e.key === "End") go(rows.at(-1));
  else if (e.key === "ArrowRight") { if (container && !open) toggle(row.dataset.fid); else if (container) go(rows[i + 1]); }
  else if (e.key === "ArrowLeft") { if (container && open) toggle(row.dataset.fid); else go(parentRow()); }
  else if (e.key === "Enter" || e.key === " ") { if (container) toggle(row.dataset.fid); else select(row.dataset.key); }
  else if (e.key === "F2") { if (canRename(row)) startRename(row.dataset.fid); }
  else if ((e.key === "Backspace" || e.key === "Delete") && row.dataset.kind === "group") act("delete-group", targetOf(row));
  else if (e.key.length === 1 && /\S/.test(e.key)) {
    typeahead = { text: (Date.now() - typeahead.at < 700 ? typeahead.text : "") + e.key.toLowerCase(), at: Date.now() };
    const name = (r) => (r.querySelector(".name, .gname, .ename")?.textContent || "").toLowerCase();
    go([...rows.slice(i + (typeahead.text.length > 1 ? 0 : 1)), ...rows.slice(0, i)].find((r) => name(r).startsWith(typeahead.text)));
  } else handled = false;
  if (handled) { e.preventDefault(); e.stopPropagation(); }
});

// ---------- context menu ----------
// Right-click, the Menu key or ⇧F10 on a row. Everything here also has a
// key or a visible place.
const targetOf = (row) => ({ kind: row.dataset.kind, key: row.dataset.key, env: row.dataset.env, id: row.dataset.node, fid: row.dataset.fid, row });
function menuItems(target) {
  if (target.kind === "plus") return [...TAB_KINDS.map((k) => ["new-" + k, newLabel(k), NEW_KEYS[k], "", k]), null, ["new-group", "New group", GROUP_KEY]];
  // New Claude, New terminal, with their glyphs.
  const kinds = (can) => TAB_KINDS.map((k) => can && ["new-" + k, newLabel(k), NEW_KEYS[k], "", k]);
  if (target.kind === "env") {
    const e = env(target.env);
    return [...kinds(e?.state === "connected"), null, backendOf(target.env) && ["new-group", "New group", GROUP_KEY], null,
      ["env-reconnect", "Reconnect"], ["env-settings", "Environment settings…"],
      e?.kind !== "local" && null, e?.kind !== "local" && ["env-remove", "Remove environment", "", "danger"]].filter((x) => x !== false && x !== undefined);
  }
  if (target.kind === "group") {
    const shut = collapsed.has(target.fid);
    return [...kinds(env(target.env)?.state === "connected"), null, ["new-group", "New group", GROUP_KEY], null,
      ["rename", "Rename", "F2"], ["fold", shut ? "Expand" : "Collapse", shut ? "→" : "←"], null,
      ["delete-group", "Delete group", "⌫", "danger"]].filter((x) => x !== false);
  }
  const t = tab(target.key);
  if (!t) return [];
  const head = [["tab-settings", "Tab settings…", MOD + "I"], ["rename", "Rename", "F2"], ["duplicate", "Duplicate", ""], ["move", "Move to…", ""], null];
  const close = ["close", "Close tab", MOD + "W", "danger"];
  if (t.kind === "browser") return [...head, ["reload", "Reload", MOD + "R"], ["hard-reload", "Hard reload", SHIFT_MOD + "R"], ["copy-address", "Copy address", SHIFT_MOD + "C"], ["open-external", "Open in default browser", ""], null, close];
  if (dead(t)) return [...head, ["start", t.kind === "terminal" ? "Start the shell" : "Resume", "↵"], close];
  return [...head, ["restart", t.kind === "terminal" ? "Restart shell" : "Restart", ""], close];
}

let menuFrom = null; // the element that had focus, for Esc
function closeMenu() {
  if (!$("menu").classList.contains("open")) return;
  $("menu").classList.remove("open");
  $("newTab").classList.remove("pressed");
}
function openMenu(at, target) {
  const menu = $("menu");
  menuFrom = document.activeElement;
  // A menu never starts or ends with a line, nor has two in a row.
  const items = menuItems(target).filter((it, i, all) => it || (i > 0 && all[i - 1] && i < all.length - 1));
  // An item is [action, label, key, class, glyph kind]; null is a line.
  // When any item has a glyph, every item keeps its 14 px slot, so the labels line up.
  const slots = items.some((it) => it?.[4]);
  menu.classList.toggle("plus", target.kind === "plus");
  menu.innerHTML = items.map((it) => it ? `<button role="menuitem" tabindex="-1" data-act="${it[0]}" class="${it[3] || ""}">${it[4] ? glyph(it[4]) : slots ? `<span class="slot"></span>` : ""}<span class="lbl">${esc(it[1])}</span><kbd>${esc(it[2])}</kbd></button>` : `<hr role="separator">`).join("");
  menu.onclick = (ev) => {
    const b = ev.target.closest("button[data-act]");
    if (!b) return;
    closeMenu();
    act(b.dataset.act, target);
  };
  menu.classList.add("open");
  $("newTab").classList.toggle("pressed", target.kind === "plus");
  const r = menu.getBoundingClientRect();
  menu.style.left = Math.min(at.x, innerWidth - r.width - 8) + "px";
  menu.style.top = Math.min(at.y, innerHeight - r.height - 8) + "px";
  // One item is lit at a time, and it is the one Enter runs: opened from the
  // keyboard, the first; opened with the mouse, none until the mouse or the
  // arrows pick one (the menu itself holds the focus then, so Enter does
  // nothing). Lit is a class of ours, not :focus, whose idea of keyboard use
  // differs between web views.
  if (lastInputKey) lightItem(menu.querySelector("button"));
  else lightItem(null);
}
// lastInputKey: the last input was a key, not the mouse.
let lastInputKey = false;
window.addEventListener("keydown", () => { lastInputKey = true; }, true);
window.addEventListener("pointerdown", () => { lastInputKey = false; }, true);
// lightItem lights b (focusing it) or, for null, no item (the menu keeps the
// focus).
function lightItem(b) {
  const menu = $("menu");
  menu.querySelectorAll("button.lit").forEach((x) => x.classList.remove("lit"));
  if (b) {
    b.classList.add("lit");
    b.focus({ preventScroll: true });
  } else menu.focus({ preventScroll: true });
}
// As in a native menu: the item under the mouse is lit, and leaving the
// menu lights none.
$("menu").addEventListener("mouseover", (e) => {
  const b = e.target.closest("#menu button");
  if (b && !b.classList.contains("lit")) lightItem(b);
});
$("menu").addEventListener("mouseleave", () => {
  if ($("menu").classList.contains("open")) lightItem(null);
});
$("menu").addEventListener("keydown", (e) => {
  const items = [...$("menu").querySelectorAll("button")];
  const i = items.findIndex((b) => b.classList.contains("lit"));
  if (e.key === "ArrowDown") lightItem(items[(i + 1) % items.length]);
  else if (e.key === "ArrowUp") lightItem(items[i < 0 ? items.length - 1 : (i - 1 + items.length) % items.length]);
  else if (e.key === "Home") lightItem(items[0]);
  else if (e.key === "End") lightItem(items.at(-1));
  else if (e.key === "Escape" || e.key === "Tab") { closeMenu(); menuFrom?.focus?.(); }
  else return;
  e.preventDefault();
  e.stopPropagation();
});
// A row's menu opens under the row, inside the sidebar (docs/redesign).
const underRow = (el) => {
  const b = el.getBoundingClientRect();
  return { x: b.left + Math.min(Number(el.dataset.depth || 0) * INDENT + 18, 28), y: b.bottom - 4 };
};
$("list").addEventListener("contextmenu", (e) => {
  const el = e.target.closest(".trow");
  if (!el) return;
  e.preventDefault();
  openMenu(underRow(el), targetOf(el));
});
window.addEventListener("pointerdown", (e) => { if (!e.target.closest("#menu")) closeMenu(); }, true);
window.addEventListener("blur", closeMenu);

// closeTab closes a tab, asking first as Settings › General › Ask before
// closing a tab says: always, only while the tab is busy, or never.
async function closeTab(key) {
  const t = tab(key);
  if (!t) return;
  const busy = t.status === "working" || t.status === "needs-you" || (t.kind === "browser" && views.get(t.key)?.loading);
  const ask = page.closeAsk === "never" ? false : page.closeAsk === "working" ? busy : true;
  if (ask && !(await askClose(t, busy))) return;
  await api(t.env, "DELETE", `/api/sessions/${t.id}`).catch((err) => say(err.message));
}

// closeWhat says what closing a tab does.
function closeWhat(t, busy) {
  if (t.kind === "claude") {
    return (busy ? "Claude is still working here. Closing stops it; " : "Closing stops claude here; ") + "the conversation is kept, so you can resume it later.";
  }
  if (t.kind === "terminal") return t.runsClaude ? "Claude is running in this terminal. Closing stops it and the shell." : busy ? "A command is still running here. Closing stops it and the shell." : "Closing ends the shell in this tab.";
  return "Closing the tab closes its page; the address stays in your history.";
}

// askClose asks before closing a tab; Don't ask again sets the setting to
// Never when the tab is closed.
function askClose(t, busy) {
  $("cTitle").textContent = `Close ${t.name}?`;
  $("cText").textContent = closeWhat(t, busy);
  $("cNever").checked = false;
  $("cHint").hidden = true;
  return new Promise((resolve) => {
    const done = (v) => {
      if (v && $("cNever").checked) setPage({ closeAsk: "never", closeNeverByAsk: true });
      $("closeDlg").close();
      resolve(v);
    };
    $("closeForm").onsubmit = (e) => { e.preventDefault(); done(true); };
    $("cCancel").onclick = () => done(false);
    $("closeDlg").oncancel = () => resolve(false);
    $("closeDlg").showModal();
    $("cOk").focus();
  });
}
$("cNever").addEventListener("change", () => { $("cHint").hidden = !$("cNever").checked; });

// closeRow is Settings' Ask before closing a tab: a picker with a hint,
// marked while Don't ask again turned it off.
function closeRow() {
  const v = page.closeAsk || "always";
  const marked = v === "never" && page.closeNeverByAsk;
  const hint = v === "never" ? (marked ? "Off since you chose \u201CDon\u2019t ask again\u201D" : "Never asks") : v === "working" ? "Only when the tab is busy" : "For every tab";
  const opts = [["always", "Always"], ["working", "Only while working"], ["never", "Never"]].map(([k, l]) => `<option value="${k}" ${k === v ? "selected" : ""}>${l}</option>`).join("");
  return `<div class="srow tall${marked ? " marked" : ""}"><span><label for="sClose">Ask before closing a tab</label><span class="hint2">${hint}</span></span><select id="sClose">${opts}</select></div>`;
}

// act runs one action on a target.
async function act(what, target) {
  const t = target.kind === "tab" ? tab(target.key) : null;
  const envId = t?.env ?? target.env;
  const parent = target.kind === "group" ? target.id : "";
  try {
    if (what === "start") {
      await api(envId, "POST", `/api/sessions/${t.id}/start`);
      terms.get(t.key)?.term.focus();
    } else if (what === "restart") {
      if (t.status !== "working" || await sure(`Restart ${t.name}?`, "It is working: the turn in progress is cut off. Its conversation continues.", "Restart")) await api(envId, "POST", `/api/sessions/${t.id}/restart`);
    } else if (what === "reload" || what === "hard-reload") {
      pageCmd(t.key, what);
    } else if (what === "copy-address") {
      copyText(pageAddress(t));
    } else if (what === "open-external") {
      openExternal(t);
    } else if (what === "tab-settings") {
      openTabSettings(t.key);
    } else if (what === "duplicate") {
      await duplicate(t);
    } else if (what === "move") {
      openPalette("move", t);
    } else if (what === "close") {
      await closeTab(t.key);
    } else if (what === "rename") {
      startRename(target.fid);
    } else if (what === "fold") {
      toggle(target.fid);
    } else if (what === "delete-group") {
      await api(envId, "DELETE", `/api/groups/${target.id}`); // what it held moves up; no tab closes
    } else if (what === "new-tab") {
      openNew({ env: envId, parent, after: "" });
    } else if (what.startsWith("new-") && TAB_KINDS.includes(what.slice(4))) {
      const at = target.kind === "plus" ? {} : t ? { env: envId, parent: t.parent || "", after: t.id } : { env: envId, parent, after: "" };
      openNew(at, what.slice(4));
    } else if (what === "new-group") {
      await newGroup(envId, parent);
    } else if (what.startsWith("env-")) {
      envAct(what.slice(4), envId);
    }
  } catch (err) {
    say(err.message);
  }
}

// newWindow opens another window on this hub, for another tab on another
// screen: a window of the app's own, or a browser window.
function newWindow() {
  if (hubDesktop) request("POST", "/hub/desktop/window").catch((err) => say(err.message));
  else window.open(`${location.origin}/#key=${hubKey}`, "_blank");
}

// sure and say stand in for confirm and alert, which the app's own window
// (a bare web view) answers without showing anything.
function sure(title, text, ok = "OK", cancel = "Cancel") {
  $("mTitle").textContent = title;
  $("mTitle").parentElement.hidden = !title;
  $("mText").textContent = text;
  $("mOk").textContent = ok;
  $("mCancel").textContent = cancel;
  $("mCancel").hidden = false;
  return new Promise((resolve) => {
    const done = (v) => { $("msgDlg").close(); resolve(v); };
    $("msgForm").onsubmit = (e) => { e.preventDefault(); done(true); };
    $("mCancel").onclick = () => done(false);
    $("msgDlg").oncancel = () => resolve(false);
    $("msgDlg").showModal();
    $("mOk").focus();
  });
}
function say(text) {
  const shown = sure("", text);
  $("mCancel").hidden = true;
  return shown;
}

// ---------- keys ----------
// Caught before the terminal sees them.
window.addEventListener("keydown", (e) => {
  const mod = isMac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey;
  const dialog = document.querySelector("dialog[open]");
  if (mod && !e.altKey && e.code === "KeyK") { e.preventDefault(); e.stopPropagation(); $("palette").classList.contains("open") ? closePalette() : openPalette(); return; }
  if (mod && !e.altKey && !e.shiftKey && e.code === "KeyN") { e.preventDefault(); e.stopPropagation(); newWindow(); return; }
  // ⌘T: a new tab next to this one. A browser keeps Ctrl+T for itself.
  if (mod && !e.altKey && !e.shiftKey && e.code === "KeyT") { e.preventDefault(); e.stopPropagation(); if (!dialog) openNew(); return; }
  if (mod && !e.altKey && e.code === "Comma") { e.preventDefault(); e.stopPropagation(); if (!dialog) openSettings(); return; }
  // ⌘W closes the selected tab, asking first if Settings say so.
  if (mod && !e.altKey && !e.shiftKey && e.code === "KeyW") {
    e.preventDefault(); e.stopPropagation();
    if (selected && !dialog) closeTab(selected);
    return;
  }
  // ⌘1–8 go to that tab and ⌘9 to the last, as in a browser.
  if (mod && !e.altKey && !e.shiftKey && /^Digit[1-9]$/.test(e.code)) {
    e.preventDefault(); e.stopPropagation();
    const list = visual();
    const t = e.code === "Digit9" ? list.at(-1) : list[Number(e.code.slice(5)) - 1];
    if (t && !dialog) select(t.key);
    return;
  }
  // ⌃Tab / ⌃⇧Tab: the next / previous tab.
  if (e.ctrlKey && !e.metaKey && !e.altKey && e.code === "Tab") {
    e.preventDefault(); e.stopPropagation();
    if (!dialog) step(e.shiftKey ? -1 : 1);
    return;
  }
  // A browser tab's keys: reload (with Shift, hard), back, forward, copy the address.
  const bt = tab(selected)?.kind === "browser" && !dialog ? tab(selected) : null;
  if (bt && mod && !e.altKey && e.code === "KeyR") { e.preventDefault(); e.stopPropagation(); pageCmd(bt.key, e.shiftKey ? "hard-reload" : "reload"); return; }
  if (bt && mod && !e.altKey && !e.shiftKey && (e.code === "BracketLeft" || e.code === "BracketRight")) {
    e.preventDefault(); e.stopPropagation();
    pageCmd(bt.key, e.code === "BracketLeft" ? "back" : "forward");
    return;
  }
  if (bt && mod && e.shiftKey && !e.altKey && e.code === "KeyC") { e.preventDefault(); e.stopPropagation(); copyText(pageAddress(bt)); return; }
  if (mod && !e.altKey && !e.shiftKey && e.code === "KeyI") {
    e.preventDefault(); e.stopPropagation();
    if (selected && !dialog) openTabSettings(selected);
    return;
  }
  // ⌘⇧↑/↓ moves the focused row (or the selected tab) within its container.
  if (mod && e.shiftKey && !e.altKey && (e.code === "ArrowUp" || e.code === "ArrowDown")) {
    const row = document.activeElement?.closest?.(".trow");
    const t = tab(selected);
    const envId = row && row.dataset.kind !== "env" ? row.dataset.env : t?.env;
    const id = row && row.dataset.kind !== "env" ? row.dataset.node : t?.id;
    if (envId && id) { e.preventDefault(); e.stopPropagation(); shift(envId, id, e.code === "ArrowUp" ? -1 : 1); }
    return;
  }
  if (e.key === "Escape") { closeMenu(); return; }
  // ⌥N / ⌥T / ⌥B: New Claude / terminal / browser tab next to this one;
  // ⇧⌥N: a new group. They work without opening the + menu.
  if (!e.altKey || e.metaKey || e.ctrlKey || dialog) return;
  const kind = { KeyN: "claude", KeyT: "terminal", KeyB: "browser" }[e.code];
  if (!kind) return;
  e.preventDefault(); e.stopPropagation();
  if (e.shiftKey) { if (kind === "claude") newGroupNear(); return; }
  openNew({}, kind);
}, true);

// shift moves a tab or a group one place up or down among its siblings.
function shift(envId, id, dir) {
  const node = groupOf(envId, id) || tabs.find((t) => t.env === envId && t.id === id);
  if (!node) return;
  const sib = kids(envId, node.parent || "").map((k) => (k.group || k.tab).id);
  const i = sib.indexOf(id);
  const other = sib[i + dir];
  if (other) place(envId, id, { parent: node.parent || "", before: dir < 0 ? other : "", after: dir > 0 ? other : "" });
}

// The sidebar's right edge drags to resize it, 200–480 px, showing the
// width meanwhile; double-click resets it, ←/→ move it from the keyboard.
// The width is kept per browser. Content never widens it.
const SIDE_DEFAULT = 260, SIDE_MIN = 200, SIDE_MAX = 480;
function setSide(px) {
  const w = Math.min(SIDE_MAX, Math.max(SIDE_MIN, Math.round(px)));
  document.body.style.setProperty("--side", w + "px");
  $("grip").setAttribute("aria-valuenow", w);
  $("gripW").textContent = w + " px";
  return w;
}
function keepSide(w) { store.set("mux.side", String(w)); fitSelected(); }
{
  setSide(Number(store.get("mux.side")) || SIDE_DEFAULT);
  const grip = $("grip");
  grip.addEventListener("pointerdown", (e) => {
    if (e.target !== grip) return;
    e.preventDefault();
    grip.setPointerCapture(e.pointerId);
    grip.classList.add("dragging");
    $("gripW").hidden = false;
    document.body.classList.add("resizing");
  });
  grip.addEventListener("pointermove", (e) => {
    if (grip.hasPointerCapture(e.pointerId)) setSide(e.clientX);
  });
  grip.addEventListener("pointerup", (e) => {
    if (!grip.hasPointerCapture(e.pointerId)) return;
    grip.releasePointerCapture(e.pointerId);
    grip.classList.remove("dragging");
    $("gripW").hidden = true;
    document.body.classList.remove("resizing");
    keepSide(setSide(e.clientX));
  });
  grip.addEventListener("dblclick", () => keepSide(setSide(SIDE_DEFAULT)));
  grip.addEventListener("keydown", (e) => {
    const w = Number(grip.getAttribute("aria-valuenow"));
    const to = { ArrowLeft: w - 10, ArrowRight: w + 10, Home: SIDE_MIN, End: SIDE_MAX }[e.key];
    if (to === undefined) return;
    e.preventDefault();
    keepSide(setSide(to));
  });
}

window.addEventListener("resize", fitSelected);
// A file dropped anywhere else would make the window open it in place of the page.
for (const type of ["dragover", "drop"]) window.addEventListener(type, (e) => { if (e.dataTransfer?.types.includes("Files")) e.preventDefault(); });
new ResizeObserver(fitSelected).observe($("stage"));
document.addEventListener("visibilitychange", () => {
  if (document.visibilityState === "visible") claimSize();
  if (selected) markSeen(selected);
});
if (document.hasFocus()) store.set("mux.lastWindow", winId);
window.addEventListener("focus", () => { store.set("mux.focus", "1"); store.set("mux.lastWindow", winId); claimSize(); if (selected) markSeen(selected); });
window.addEventListener("blur", () => store.set("mux.focus", "0"));
setInterval(render, 30000); // keep the "for 3m" titles moving
// Measure again once the terminal font has loaded.
document.fonts?.ready.then(() => { for (const t of terms.values()) t.term.options.fontFamily = TERM_FONT; fitSelected(); });

// ---------- boot ----------
applyPage();
streamHub();
