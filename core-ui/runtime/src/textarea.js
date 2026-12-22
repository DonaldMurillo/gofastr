// TextArea runtime module, applies the data-cui-autogrow handler to
// any textarea on the page, inside widgets and out. This module is the
// sole owner of autogrow wiring (widgets.js demand-loads it and relies
// on the rescan loops for widget-mounted textareas).
//
// Loaded on-demand when a [data-cui-autogrow] textarea is on the page.
//
// Where the engine sizes a field to its content (field-sizing:
// content), the module hands each textarea to it, with its rows and
// cols as the floor, and measures nothing after: no observer, no
// listener, no inline height. Everywhere else the
// scrollHeight fallback below grows it.
(function () {
  'use strict';
  const native = typeof CSS !== 'undefined' && typeof CSS.supports === 'function' && CSS.supports('field-sizing', 'content');

  // Track wired textareas to avoid double-binding when this module
  // runs alongside the widget-scope handler.
  const wired = new WeakMap();
  const observed = new Set();
  const observer = !native && typeof ResizeObserver === 'function' ? new ResizeObserver(entries => {
    for (const entry of entries) {
      const state = wired.get(entry.target);
      if (state && state.width !== entry.contentRect.width) {
        state.width = entry.contentRect.width;
        state.grow();
      }
    }
  }) : null;
  const prune = () => {
    for (const textarea of observed) {
      if (textarea.isConnected) continue;
      observer.unobserve(textarea);
      observed.delete(textarea);
    }
  };
  if (observer) {
    window.addEventListener('gofastr:navigate', prune);
    new MutationObserver(prune).observe(document, { childList: true, subtree: true });
  }

  function wire(ta) {
    if (!ta) return;
    if (native) {
      // field-sizing ignores rows and cols, so they become the floor:
      // an empty box keeps the size it was rendered at.
      const cs = getComputedStyle(ta);
      const px = (a, b, c, d) => cs.boxSizing === 'border-box' ? ' + ' + (parseFloat(cs[a]) + parseFloat(cs[b]) + parseFloat(cs[c]) + parseFloat(cs[d])) + 'px' : '';
      ta.style.minBlockSize = 'calc(' + ta.rows + 'lh' + px('paddingTop', 'paddingBottom', 'borderTopWidth', 'borderBottomWidth') + ')';
      // Never wider than its container: a floor beats the sheet's width.
      ta.style.minInlineSize = 'min(100%, ' + ta.cols + 'ch' + px('paddingLeft', 'paddingRight', 'borderLeftWidth', 'borderRightWidth') + ')';
      ta.style.fieldSizing = 'content';
      return;
    }
    if (observer && !observed.has(ta)) {
      observed.add(ta);
      observer.observe(ta);
    }
    if (wired.has(ta)) {
      wired.get(ta).grow();
      return;
    }
    const grow = () => {
      if (!ta.getClientRects().length) return;
      // Reset to auto first so shrinking works; then read scrollHeight.
      ta.style.height = 'auto';
      // The border is no part of scrollHeight; short of it the box scrolls.
      ta.style.height = ta.scrollHeight + ta.offsetHeight - ta.clientHeight + 'px';
    };
    wired.set(ta, { grow, width: 0 });
    ta.addEventListener('input', grow);
    ta.addEventListener('focus', grow);
    const form = ta.form;
    if (form) form.addEventListener('reset', function () { requestAnimationFrame(grow); });
    // Initial pass after layout so the SSR-rendered value picks up
    // the correct row count.
    Promise.resolve().then(grow);
  }

  // The kernel hands the scanner each inserted node, and a node that IS
  // the textarea is wired like one inside a wrapper.
  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    const sel = 'textarea[data-cui-autogrow]';
    if (scope.matches && scope.matches(sel)) wire(scope);
    scope.querySelectorAll(sel).forEach(wire);
  }
  scan(document);

  // Standard module self-registration: the runtime's MutationObserver
  // and gofastr:navigate loops call the scanner for inserted/swapped
  // DOM, but only for modules marked loaded.
  window.__gofastr = window.__gofastr || {};
  (window.__gofastr._moduleScanners ||= {}).textarea = scan;
  (window.__gofastr.loadedModules ||= {}).textarea = true;
})();
