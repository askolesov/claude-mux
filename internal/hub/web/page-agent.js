// The agent the hub adds to every page a browser tab shows (internal/hub/
// browse.go). The tab's page is a frame from another origin, which the
// window can't look into: the agent tells it the page's address and title
// as they change, and does back, forward, reload and stop for it. It talks
// only to the window that holds the frame.
(() => {
  if (window.parent === window || window.__claudeMuxAgent) return;
  window.__claudeMuxAgent = true;
  const tell = (state) => {
    try {
      window.parent.postMessage({ claudeMux: "page", state, href: location.href, title: document.title }, "*");
    } catch { /* the window is gone */ }
  };
  // An app that routes without loading (pushState) changes its address too.
  for (const name of ["pushState", "replaceState"]) {
    const orig = history[name];
    history[name] = function (...args) {
      const r = orig.apply(this, args);
      tell("loaded");
      return r;
    };
  }
  window.addEventListener("popstate", () => tell("loaded"));
  window.addEventListener("hashchange", () => tell("loaded"));
  window.addEventListener("beforeunload", () => tell("leaving"));
  if (document.readyState === "complete") tell("loaded");
  else window.addEventListener("load", () => tell("loaded"));
  tell(document.readyState === "complete" ? "loaded" : "loading");
  // The agent runs first in the head, before the title is parsed: watch the
  // title once the page is read.
  document.addEventListener("DOMContentLoaded", () => {
    const title = document.querySelector("title");
    if (title) new MutationObserver(() => tell(document.readyState === "complete" ? "loaded" : "loading")).observe(title, { childList: true, characterData: true, subtree: true });
    tell(document.readyState === "complete" ? "loaded" : "loading");
  });
  // claude-mux's keys work while the page has the focus too: the window
  // doesn't see keys pressed in a frame, so the agent hands those on. Which
  // ones is the window's to say (PAGE_KEYS in app.js): it sends the list in
  // answer to the agent's word, and the page keeps every other key.
  let keys = new Set();
  window.addEventListener("keydown", (e) => {
    const key = [e.ctrlKey && "ctrl", e.metaKey && "meta", e.altKey && "alt", e.shiftKey && "shift", e.code].filter(Boolean).join("+");
    if (!keys.has(key)) return;
    e.preventDefault();
    e.stopPropagation();
    window.parent.postMessage({ claudeMux: "key", code: e.code, key: e.key, meta: e.metaKey, ctrl: e.ctrlKey, alt: e.altKey, shift: e.shiftKey }, "*");
  }, true);
  window.addEventListener("message", (e) => {
    if (e.source !== window.parent || !e.data || typeof e.data.claudeMux !== "string") return;
    switch (e.data.claudeMux) {
      case "back": history.back(); break;
      case "forward": history.forward(); break;
      case "reload": location.reload(); break;
      case "stop": window.stop(); tell("loaded"); break;
      case "keys": keys = new Set(e.data.keys); break;
    }
  });
})();
// window.claudeMux: what the page itself may ask of claude-mux, there only
// in a page framed in a browser tab (not in one opened in the browser):
//   claudeMux.version     the app's version, "0.8.0"
//   claudeMux.can.note    true: note() is there
//   claudeMux.note(text)  sets this tab's note, shown after its name; "" clears it
// Defined before the page's own scripts run, and fixed: a page can't
// replace it or make another look like it. The window trusts it no further
// than the agent: it takes a note only from a tab's own frame, for that tab
// (app.js).
(() => {
  if (window.parent === window || Object.getOwnPropertyDescriptor(window, "claudeMux")) return;
  // The note sent last, and at most one a second: a page may set it on
  // every tick of a timer. The latest asked for goes out when the second
  // is over.
  const EVERY = 1000;
  let sent = null, want = null, last = 0, timer = 0;
  const flush = () => {
    timer = 0;
    if (want === sent) return;
    sent = want;
    last = Date.now();
    try {
      window.parent.postMessage({ claudeMux: "note", text: sent }, "*");
    } catch { /* the window is gone */ }
  };
  const api = Object.freeze({
    version: "__CLAUDE_MUX_VERSION__",
    can: Object.freeze({ note: true }),
    note(text) {
      want = text === undefined || text === null ? "" : String(text);
      if (timer) return;
      const wait = last + EVERY - Date.now();
      if (wait <= 0) flush();
      else timer = setTimeout(flush, wait);
    },
  });
  Object.defineProperty(window, "claudeMux", { value: api, enumerable: false, writable: false, configurable: false });
})();
// The page's cookies, as its site set them: the proxy gives every cookie of
// its site a prefix of its own in the browser, since all the proxies share
// 127.0.0.1's cookies (browse.go). document.cookie shows the page only its
// own cookies, without the prefix, and adds it to the ones the page sets.
// Also in a page that isn't in a tab's frame (opened in the browser).
(() => {
  const PREFIX = "__CLAUDE_MUX_COOKIE_PREFIX__";
  const native = Object.getOwnPropertyDescriptor(Document.prototype, "cookie");
  if (!native || window.__claudeMuxCookies) return;
  window.__claudeMuxCookies = true;
  Object.defineProperty(Document.prototype, "cookie", {
    configurable: true,
    enumerable: native.enumerable,
    get() {
      return native.get.call(this).split("; ").filter((c) => c.startsWith(PREFIX)).map((c) => c.slice(PREFIX.length)).join("; ");
    },
    set(v) {
      native.set.call(this, PREFIX + String(v).trimStart());
    },
  });
})();
