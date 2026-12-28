// Computed runtime module: CSP-safe derived signals ([data-cui-computed], [data-cui-computed-deps]).
(() => {
  'use strict';

  const SEL = '[data-cui-computed]';
  const G = window.__gofastr;
  const wired = new Set();

  const wire = (el) => {
    if (el.__fuiComputedWired || !G) return;

    const reducerName = el.getAttribute('data-cui-computed');
    const ownName = el.getAttribute('data-cui-signal');
    if (!reducerName || !ownName) return;

    const deps = (el.getAttribute('data-cui-computed-deps') || '')
      .split(',').map((s) => s.trim()).filter(Boolean);

    el.__fuiComputedWired = true;
    G._reducers = G._reducers || {};
    G._signals = G._signals || {};

    // Re-entry guard breaks cyclic computed dependencies.
    let running = false;
    const recompute = () => {
      if (running) return;
      running = true;
      try { run(); } finally { running = false; }
    };
    const run = () => {
      // Own-property lookup prevents Object.prototype methods from running as reducers.
      const fn = Object.prototype.hasOwnProperty.call(G._reducers, reducerName)
        ? G._reducers[reducerName] : undefined;
      if (typeof fn !== 'function') return;
      const vals = {};
      let untrusted = false;
      for (const d of deps) {
        if (d === '__proto__' || d === 'constructor' || d === 'prototype') continue;
        vals[d] = G.getSignal(d);
        if ((Object.prototype.hasOwnProperty.call(G._signals, d) && G._signals[d]?.untrusted) || G._fed?.has(d)) untrusted = true;
      }
      let out;
      try { out = fn(vals); } catch (_) { return; }
      G.setSignal(ownName, out, untrusted ? { untrusted } : undefined);
    };

    // Subscribe to every dependency.
    for (const d of deps) {
      if (d === '__proto__' || d === 'constructor' || d === 'prototype') continue;
      if (!Object.prototype.hasOwnProperty.call(G._signals, d) || !G._signals[d]) G._signals[d] = { value: undefined, listeners: [] };
      G._signals[d].listeners.push(recompute);
    }

    el.__fuiComputedEntry = { deps, recompute };
    wired.add(el);
    recompute();
  };

  // Reclaim dependency listeners for detached computed nodes.
  const teardownDetached = () => {
    if (!G || !G._signals) return;
    for (const el of Array.from(wired)) {
      if (el.isConnected) continue;
      const entry = el.__fuiComputedEntry;
      wired.delete(el);
      el.__fuiComputedWired = false;
      el.__fuiComputedEntry = null;
      if (!entry) continue;
      for (const d of entry.deps) {
        const slot = Object.prototype.hasOwnProperty.call(G._signals, d) ? G._signals[d] : undefined;
        if (!slot || !slot.listeners) continue;
        const i = slot.listeners.indexOf(entry.recompute);
        if (i !== -1) slot.listeners.splice(i, 1);
      }
    }
  };

  const scan = (root) => {
    if (G?._each) return G._each(root, SEL, wire);
    const s = root?.querySelectorAll ? root : document;
    if (s.matches?.(SEL)) wire(s);
    s.querySelectorAll(SEL).forEach(wire);
  };

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', () => scan(document));
  else scan(document);

  window.addEventListener('gofastr:navigate', teardownDetached);
  if (G?._detach) G._detach.add(teardownDetached);
  else if (typeof MutationObserver !== 'undefined' && document.documentElement) {
    new MutationObserver((ms) => { if (ms.some((m) => m.removedNodes.length)) teardownDetached(); }).observe(document.documentElement, { childList: true, subtree: true });
  }

  if (G) {
    (G._moduleScanners ||= {}).computed = scan;
    (G.loadedModules ||= {}).computed = true;
  }
})();
