// GoFastr runtime module, shared overlay primitives.
//
// One implementation of Tab containment, focus handoff, and foreign-modal
// detection consumed by widgetfocus, intercept, headless-panehost,
// headless-disclosure, and headless-overlay (Hard Rule 14).
(function () {
  'use strict';
  const G = window.__gofastr = window.__gofastr || {};
  const FALLBACK_FOCUS = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';

  function tabbables(root) {
    if (!root || !root.querySelectorAll) return [];
    const sel = G._focusSel || FALLBACK_FOCUS;
    const isStop = G._isTabStop || (() => true);
    return Array.from(root.querySelectorAll(sel)).filter(isStop);
  }

  function focusFirst(root, last) {
    const items = tabbables(root);
    const el = items[last ? items.length - 1 : 0];
    if (el) { try { el.focus({ preventScroll: true }); } catch (_) {} }
    return el || null;
  }

  function trapTab(e, root) {
    if (!root) return false;
    const items = tabbables(root);
    if (!items.length) { e.preventDefault(); return true; }
    const first = items[0], last = items[items.length - 1];
    const active = document.activeElement;
    if (!items.includes(active)) {
      const next = root.contains(active) && (e.shiftKey
        ? items.findLast(el => el.compareDocumentPosition(active) & 4)
        : items.find(el => el.compareDocumentPosition(active) & 2));
      e.preventDefault();
      (next || (e.shiftKey ? last : first)).focus();
      return true;
    }
    if (e.shiftKey && active === first) { e.preventDefault(); last.focus(); return true; }
    if (!e.shiftKey && active === last) { e.preventDefault(); first.focus(); return true; }
    return false;
  }

  function hasForeignModal(root, ignoreAttr) {
    let d = [];
    try { d = document.querySelectorAll('dialog:modal'); } catch (_) {}
    return [...d].some(x => (!ignoreAttr || !x.hasAttribute(ignoreAttr)) && !(root && root.contains(x)));
  }

  G._overlay = { tabbables, focusFirst, trapTab, hasForeignModal };
  (G.loadedModules ||= {}).overlay = true;
})();
