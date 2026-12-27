// Animate runtime module: signal-driven CSS class toggling ([data-cui-animate-signal], [data-cui-animate-class]).
(() => {
  'use strict';

  const ANIMATE_SEL = '[data-cui-animate-signal]';
  const G = window.__gofastr;
  const wired = new Set();

  const isTruthy = (v) => {
    if (v == null || v === false) return false;
    if (typeof v === 'string') return v !== '' && v !== 'false' && v !== '0';
    if (typeof v === 'number') return v !== 0;
    return true;
  };

  const wire = (el) => {
    const name = el.getAttribute('data-cui-animate-signal');
    const cls = el.getAttribute('data-cui-animate-class');
    if (!name || !cls || !G) return;

    let slot = Object.prototype.hasOwnProperty.call(G._signals, name) ? G._signals[name] : undefined;
    if (!slot) {
      // Guard reserved keys before writing to the shared signal registry.
      if (name === '__proto__' || name === 'constructor' || name === 'prototype') return;
      slot = { value: undefined, listeners: [] };
      G._signals[name] = slot;
    }

    // Avoid double-wiring on SPA re-scan.
    if (el.__fuiAnimateWired) return;
    el.__fuiAnimateWired = true;

    const apply = (value) => el.classList.toggle(cls, isTruthy(value));
    slot.listeners.push(apply);
    el.__fuiAnimateEntry = { name, apply };
    wired.add(el);
    apply(slot.value);
  };

  // Reclaim signal listeners for detached elements on SPA navigation or DOM removal.
  const teardownDetached = () => {
    if (!G || !G._signals) return;
    for (const el of Array.from(wired)) {
      if (el.isConnected) continue;
      const entry = el.__fuiAnimateEntry;
      wired.delete(el);
      el.__fuiAnimateWired = false;
      el.__fuiAnimateEntry = null;
      if (!entry) continue;
      const slot = G._signals[entry.name];
      if (!slot || !slot.listeners) continue;
      const i = slot.listeners.indexOf(entry.apply);
      if (i !== -1) slot.listeners.splice(i, 1);
    }
  };

  const scan = (root) => {
    if (G?._each) return G._each(root, ANIMATE_SEL, wire);
    const s = root?.querySelectorAll ? root : document;
    if (s.matches?.(ANIMATE_SEL)) wire(s);
    s.querySelectorAll(ANIMATE_SEL).forEach(wire);
  };

  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', () => scan(document));
  else scan(document);

  window.addEventListener('gofastr:navigate', teardownDetached);
  if (G?._detach) G._detach.add(teardownDetached);
  else if (typeof MutationObserver !== 'undefined' && document.documentElement) {
    new MutationObserver((ms) => { if (ms.some((m) => m.removedNodes.length)) teardownDetached(); }).observe(document.documentElement, { childList: true, subtree: true });
  }

  if (G) {
    (G._moduleScanners ||= {}).animate = scan;
    (G.loadedModules ||= {}).animate = true;
  }
})();
