// GoFastr runtime module, shared overlay primitives.
//
// One implementation of Tab containment, focus handoff, and foreign-modal
// detection consumed by widgetfocus, intercept, headless-panehost,
// headless-disclosure, and headless-overlay (Hard Rule 14).
(function () {
  'use strict';
  const G = window.__gofastr = window.__gofastr || {};
  const EDITABLE = '[contenteditable]:not([contenteditable="false"])';
  const FALLBACK_FOCUS = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"]),' + EDITABLE;

  function tabbables(root, active) {
    if (!root || !root.querySelectorAll) return [];
    const base = G._focusSel || FALLBACK_FOCUS;
    const sel = base.includes('[contenteditable]') ? base : base + ',' + EDITABLE;
    const isStop = G._isTabStop || (() => true);
    const rendered = G._rendered || (() => true);
    const items = Array.from(root.querySelectorAll(sel)).filter(el =>
      isStop(el) || (el.isContentEditable && !el.parentElement?.isContentEditable && !(el.hasAttribute('tabindex') && parseInt(el.getAttribute('tabindex'), 10) < 0) && rendered(el))
    );
    const groups = new Map();
    for (const el of items) {
      if (el.type !== 'radio' || !el.name) continue;
      if (!groups.has(el.form)) groups.set(el.form, new Map());
      const group = groups.get(el.form);
      const stop = group.get(el.name);
      if (!stop || el === active || (el.checked && stop !== active)) group.set(el.name, el);
    }
    return groups.size ? items.filter(el => el.type !== 'radio' || !el.name || groups.get(el.form).get(el.name) === el) : items;
  }

  function focusFirst(root, last) {
    const items = tabbables(root);
    const el = items[last ? items.length - 1 : 0];
    if (el) { try { el.focus({ preventScroll: true }); } catch (_) {} }
    return el || null;
  }

  function trapTab(e, root) {
    if (!root || e.defaultPrevented || root.closest('[inert]')) return false;
    const active = document.activeElement;
    const items = tabbables(root, active);
    e.preventDefault();
    if (!items.length) return true;
    const idx = items.indexOf(active);
    if (idx < 0) {
      const next = root.contains(active) && (e.shiftKey
        ? items.findLast(el => el.compareDocumentPosition(active) & 4)
        : items.find(el => el.compareDocumentPosition(active) & 2));
      (next || items[e.shiftKey ? items.length - 1 : 0]).focus();
    } else {
      items[(idx + (e.shiftKey ? -1 : 1) + items.length) % items.length].focus();
    }
    return true;
  }

  function isolate(host) {
    const saved = new Map();
    const toasts = '[data-cui-toast-stack],[data-hui-toast-stack],[data-cui-toast-fallback]';
    const skip = '[inert],dialog,[popover],[data-cui-backdrop],[aria-live],[role=status],[role=alert],' + toasts;
    function hide(el) {
      if (el === host || G._E('matches', el, skip)) return;
      const name = G._E('getAttribute', el, 'data-cui-widget');
      if (name !== null && (el.hidden || G._E('querySelector', el, toasts) ||
        G._popoverStack?.includes(name) || G._modalStack?.includes(name) ||
        Object.hasOwn(G._widgets, name) && G._widgets[name].layer)) return;
      saved.set(el, G._E('getAttribute', el, 'aria-hidden'));
      G._E('setAttribute', el, 'inert', '');
      G._E('setAttribute', el, 'aria-hidden', 'true');
    }
    function restore(el) {
      if (!saved.has(el)) return;
      const value = saved.get(el);
      saved.delete(el);
      G._E('removeAttribute', el, 'inert');
      if (value === null) G._E('removeAttribute', el, 'aria-hidden');
      else G._E('setAttribute', el, 'aria-hidden', value);
    }
    const observer = new MutationObserver(records => {
      for (const { addedNodes, removedNodes } of records) {
        removedNodes.forEach(restore);
        for (const el of addedNodes) if (el instanceof Element) hide(el);
      }
    });
    for (const el of document.body.children) hide(el);
    observer.observe(document.body, { childList: true });
    return () => {
      observer.disconnect();
      for (const el of saved.keys()) restore(el);
    };
  }

  function hasForeignModal(root, ignoreAttr) {
    let d = [];
    try { d = document.querySelectorAll('dialog:modal'); } catch (_) {}
    return [...d].some(x => (!ignoreAttr || !x.hasAttribute(ignoreAttr)) && !(root && root.contains(x)));
  }

  G._overlay = { tabbables, focusFirst, trapTab, isolate, hasForeignModal };
  (G.loadedModules ||= {}).overlay = true;
})();
