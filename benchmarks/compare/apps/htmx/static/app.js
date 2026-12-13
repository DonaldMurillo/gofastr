document.addEventListener("htmx:beforeSwap", function (evt) {
  if (evt.detail.xhr && evt.detail.xhr.status === 400) {
    evt.detail.shouldSwap = true;
    evt.detail.isError = false;
  }
});

document.addEventListener("click", function (evt) {
  const btn = evt.target.closest("[role='tab'][data-tab-index]");
  if (!btn) return;
  const root = btn.closest("[data-bench-tabs]");
  if (!root) return;
  const idx = btn.getAttribute("data-tab-index");
  root.querySelectorAll("[role='tab'][data-tab-index]").forEach(function (t) {
    const active = t.getAttribute("data-tab-index") === idx;
    t.setAttribute("aria-selected", active ? "true" : "false");
  });
  root.querySelectorAll("[role='tabpanel'][data-tab-panel]").forEach(function (p) {
    p.hidden = p.getAttribute("data-tab-panel") !== idx;
  });
});
