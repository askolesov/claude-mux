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
  window.addEventListener("beforeunload", () => tell("loading"));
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
  window.addEventListener("message", (e) => {
    if (e.source !== window.parent || !e.data || typeof e.data.claudeMux !== "string") return;
    switch (e.data.claudeMux) {
      case "back": history.back(); break;
      case "forward": history.forward(); break;
      case "reload": location.reload(); break;
      case "stop": window.stop(); tell("loaded"); break;
    }
  });
})();
