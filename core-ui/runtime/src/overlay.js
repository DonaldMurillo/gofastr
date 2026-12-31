// GoFastr runtime module, shared overlay primitives.
//
// One implementation of Tab containment, focus handoff, and foreign-modal
// detection consumed by widgetfocus, intercept, headless-panehost,
// headless-disclosure, and headless-overlay (Hard Rule 14).
(function () {
  'use strict';
  const G = window.__gofastr = window.__gofastr || {};
  const FALLBACK_FOCUS = 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]';
  const MEDIA = 'audio[controls],video[controls]';
  const nativeTab = new WeakSet(), guards = new WeakSet(), guarded = new WeakMap();

  function isInert(el) {
    const i = el?.closest('[inert]'), m = el?.closest('dialog:modal');
    return !!(i && (!m || m.contains(i)));
  }

  const origRendered = G._rendered;
  if (origRendered && !origRendered._modalAware) {
    G._rendered = el => {
      if (isInert(el)) return false;
      if (!el.closest('[inert]')) return origRendered(el);
      if (el.checkVisibility) return el.checkVisibility({ visibilityProperty: true });
      return !!el.getClientRects().length && getComputedStyle(el).visibility === 'visible';
    };
    G._rendered._modalAware = true;
  }

  function deepActive() {
    let el = document.activeElement;
    while (el?.shadowRoot?.activeElement) el = el.shadowRoot.activeElement;
    return el;
  }

  // Some browsers give overflowing regions without tabbable descendants
  // a native stop even though their tabIndex still reads -1.
  function scrollable(el) {
    const x = el.scrollWidth > el.clientWidth, y = el.scrollHeight > el.clientHeight;
    if (!x && !y) return false;
    const style = getComputedStyle(el);
    return x && /auto|scroll/.test(style.overflowX) || y && /auto|scroll/.test(style.overflowY);
  }

  function scan(root, active) {
    const items = [], groups = new Map(), mark = {};
    const sel = (G._focusSel || FALLBACK_FOCUS) + ',iframe,' + MEDIA;
    const isStop = G._isTabStop || (el => el.tabIndex >= 0);
    const rendered = G._rendered || (() => true);

    let focusable = 0;
    // Follow the rendered order, including light DOM distributed through slots.
    function visit(parent) {
      const children = parent instanceof HTMLSlotElement ? parent.assignedElements({ flatten: true }) : parent.children;
      for (const el of children) {
        if (el.inert || guards.has(el)) continue;
        const start = focusable, before = items.length;
        const negative = el.tabIndex < 0 && Element.prototype.hasAttribute.call(el, 'tabindex');
        // WebKit reports -1 for media with native controls even when Tab enters them.
        const editable = el.isContentEditable && !el.parentElement?.isContentEditable;
        const matched = Element.prototype.matches.call(el, sel);
        const media = el instanceof HTMLMediaElement && el.controls;
        if (matched || media || editable) focusable++;
        if (!negative && (matched && isStop(el) || (media || editable) && rendered(el))) items.push(el);
        else if (el === active) items.push(mark);
        if (el.shadowRoot && negative) continue;
        visit(el.shadowRoot || el);
        if (!negative && focusable === start && el instanceof HTMLElement &&
          !Element.prototype.matches.call(el, ':disabled,[role=listbox],[role=menu]') &&
          scrollable(el) && rendered(el)) {
          if (items.length === before + 1 && items[before] === mark) items[before] = el;
          else items.push(el);
        }
      }
    }
    if (root?.children) visit(root.shadowRoot || root);
    for (const el of items) {
      if (el === mark || el.type !== 'radio' || !el.name) continue;
      const owner = el.form || el.getRootNode();
      if (!groups.has(owner)) groups.set(owner, new Map());
      const group = groups.get(owner);
      const stop = group.get(el.name);
      if (!stop || el === active || (el.checked && stop !== active)) group.set(el.name, el);
    }
    const out = groups.size ? items.filter(el => el === mark || el.type !== 'radio' || !el.name || groups.get(el.form || el.getRootNode()).get(el.name) === el) : items;
    const after = out.indexOf(mark);
    if (after >= 0) out.splice(after, 1);
    return { items: out, after };
  }

  function tabbables(root, active) { return scan(root, active).items; }

  function segmented(el) {
    return el instanceof HTMLMediaElement && el.controls || el.localName === 'input' && /^(date|time|datetime-local|month|week)$/.test(el.type);
  }

  // Frame and media keys need not bubble out. Keep a stop on either side
  // while the browser owns focus and resume explicit stepping on exit.
  function guardNative(root, items, index, reverse) {
    const existing = guarded.get(items[index]);
    if (existing && !reverse) return;
    existing?.();

    // Keep adjacent segmented controls together. Native Shift+Tab enters
    // the previous field at its last segment, whereas focus() selects its first.
    let first = index, last = index;
    if (segmented(items[index])) {
      while (first && segmented(items[first - 1])) first--;
      while (last + 1 < items.length && segmented(items[last + 1])) last++;
    }
    const range = items.slice(first, last + 1);
    function guard(el, back) {
      const span = document.createElement('span');
      guards.add(span);
      span.className = 'cui-visually-hidden';
      span.setAttribute('aria-hidden', 'true');
      span.tabIndex = Math.max(0, el.tabIndex);
      if (el.slot) span.slot = el.slot;
      if (back) el.before(span);
      else el.after(span);
      if (reverse && !back) span.focus({ preventScroll: true });
      span.onfocus = () => { clear(); step(root, el, back); };
      return span;
    }
    const before = guard(items[first], true), after = guard(items[last], false);
    function clear() {
      before.remove();
      after.remove();
      for (const el of range) {
        guarded.delete(el);
        el.removeEventListener('blur', blur);
      }
    }
    // Blur precedes focus on a guard. Leave both in place for that handoff.
    function blur() {
      setTimeout(() => {
        if (guarded.get(items[index]) === clear && !range.includes(deepActive())) clear();
      });
    }
    for (const el of range) {
      guarded.set(el, clear);
      el.addEventListener('blur', blur);
    }
  }

  function focusFirst(root, last) {
    try { return step(root, null, last); } catch (_) { return null; }
  }

  function step(root, active, back, e) {
    const { items, after } = scan(root, active);
    const idx = items.indexOf(active);
    // Native segments share one activeElement. Let the browser step inside
    // the control, intercepting only the Tab that actually leaves it.
    if (e && idx >= 0 && segmented(active)) {
      nativeTab.add(e);
      guardNative(root, items, idx);
      return;
    }
    const advance = i => (i + (back ? -1 : 1) + items.length) % items.length;
    let index = idx < 0 ? -1 : advance(idx);
    if (idx < 0 && after >= 0 && items.length) {
      index = back ? (after > 0 ? after - 1 : items.length - 1) : (after < items.length ? after : 0);
    }
    if (index < 0) index = back ? items.length - 1 : 0;
    if (e && back && items.length && segmented(items[index])) {
      nativeTab.add(e);
      guardNative(root, items, index, true);
      return;
    }
    e?.preventDefault();
    // Engines without implicit scroll stops ignore focus() on those regions.
    for (let left = items.length; left; left--, index = advance(index)) {
      const next = items[index];
      next.focus(active ? undefined : { preventScroll: true });
      if (deepActive() === next) {
        if (next.localName === 'iframe' || segmented(next)) guardNative(root, items, index);
        return next;
      }
    }
    return null;
  }

  function trapTab(e, root) {
    if (!root || e.defaultPrevented || nativeTab.has(e) || isInert(root)) return false;
    step(root, deepActive(), e.shiftKey, e);
    return true;
  }

  function isolate(host) {
    const owned = new Set(), claims = G._inertClaims ||= new WeakMap();
    const toasts = '[data-cui-toast-stack],[data-hui-toast-stack],[data-cui-toast-fallback]';
    const skip = 'dialog,[popover],[data-cui-backdrop],[aria-live],[role=status],[role=alert],' + toasts;
    function hide(el) {
      if (el === host || owned.has(el) || G._E('matches', el, skip)) return;
      const name = G._E('getAttribute', el, 'data-cui-widget');
      if (name !== null && (el.hidden || G._E('querySelector', el, toasts) ||
        G._popoverStack?.includes(name) || G._modalStack?.includes(name) ||
        Object.hasOwn(G._widgets, name) && G._widgets[name].layer)) return;
      const n = claims.get(el) || 0;
      if (!n && G._E('hasAttribute', el, 'inert')) return;
      claims.set(el, n + 1);
      owned.add(el);
      if (!n) G._E('setAttribute', el, 'inert', '');
    }
    function restore(el) {
      if (!owned.delete(el)) return;
      const n = claims.get(el) || 0;
      if (n <= 1) {
        claims.delete(el);
        if (n === 1) G._E('removeAttribute', el, 'inert');
      } else claims.set(el, n - 1);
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
      for (const el of [...owned]) restore(el);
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
