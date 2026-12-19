// Computed runtime module, client-side derived signals (core-ui/store).
//
// An element carries:
//   data-cui-computed="<reducerName>"   : host-registered reducer fn
//   data-cui-computed-deps="a,b"        : dependency signal names
//   data-cui-signal="<name>"            : this computed's own signal name
//
// On wire, the module subscribes to each dependency signal. When any
// dependency changes, it runs the reducer over the current dep values
// and broadcasts the result via setSignal(ownName, …), which fans out
// to every consumer of the computed signal. No eval: the reducer is a
// real JS function the host registers on window.__gofastr._reducers by
// name (CSP-safe).
//
// Loaded on-demand when a [data-cui-computed] element appears.
(() => {
  'use strict';

  const SEL = '[data-cui-computed]';

  // Track wired elements + their dependency subscriptions so we can splice the
  // recompute closures back out of each G._signals[dep].listeners once the
  // element is detached by SPA navigation. Without this the closures (and the
  // detached nodes they close over) leak across every page swap.
  const wired = new Set();

  const wire = (el) => {
    if (el.__fuiComputedWired) return;
    const G = window.__gofastr;
    if (!G) return;

    const reducerName = el.getAttribute('data-cui-computed');
    const ownName = el.getAttribute('data-cui-signal');
    if (!reducerName || !ownName) return;

    const deps = (el.getAttribute('data-cui-computed-deps') || '')
      .split(',').map((s) => s.trim()).filter(Boolean);

    el.__fuiComputedWired = true;
    G._reducers = G._reducers || {};
    G._signals = G._signals || {};

    // A node never recomputes inside its own recompute: re-entry can only
    // come round through a cycle (a reads b, b reads a), which would
    // otherwise ping-pong until the stack overflowed. store.Computed
    // refuses cycles it can see; this covers hand-written attributes.
    let running = false;
    const recompute = () => {
      if (running) return;
      running = true;
      try { run(); } finally { running = false; }
    };
    const run = () => {
      // Own-property lookup only: a reducer name like "constructor" /
      // "toString" / "valueOf" would otherwise resolve to the inherited
      // Object.prototype method (typeof === 'function') and get invoked
      // as a reducer, breaking the "missing reducer → no-op" contract.
      const fn = Object.prototype.hasOwnProperty.call(G._reducers, reducerName)
        ? G._reducers[reducerName]
        : undefined;
      if (typeof fn !== 'function') return; // missing reducer → no-op
      const vals = {};
      // A result derived from an untrusted value (one seeded from the
      // URL) is untrusted too, or the reducer would launder it into
      // markup for an html-mode binding. So is one over a slot a live
      // feed on the page fills (G._fed), however its value got in.
      let untrusted = false;
      for (const d of deps) {
        // Reserved keys never key the vals object handed to the reducer:
        // "__proto__" re-parents it via the setter. The kernel's
        // isReservedSignalKey guard, spelled inline (demand module).
        if (d === '__proto__' || d === 'constructor' || d === 'prototype') continue;
        vals[d] = G.getSignal(d);
        if ((Object.prototype.hasOwnProperty.call(G._signals, d) && G._signals[d] && G._signals[d].untrusted) || G._fed?.has(d)) untrusted = true;
      }
      let out;
      try { out = fn(vals); } catch (_) { return; } // a throwing reducer never breaks the page
      G.setSignal(ownName, out, untrusted ? { untrusted } : undefined);
    };

    // Subscribe to every dependency. Ensure the slot exists so a
    // dependency that hasn't been seeded/set yet still wires up.
    for (const d of deps) {
      // Same reserved-key skip: the slot-creation write below re-parents
      // the shared signal store exactly like animate's does.
      if (d === '__proto__' || d === 'constructor' || d === 'prototype') continue;
      if (!Object.prototype.hasOwnProperty.call(G._signals, d) || !G._signals[d]) G._signals[d] = { value: undefined, listeners: [] };
      G._signals[d].listeners.push(recompute);
    }

    // Remember the subscription so we can tear it down on SPA navigation.
    el.__fuiComputedEntry = { deps: deps, recompute: recompute };
    wired.add(el);

    // Initial compute fills the (SSR-empty) computed node on boot.
    recompute();
  };

  // Remove subscriptions for computed elements that left the document. Called
  // on gofastr:navigate so per-page recompute listeners don't leak across swaps.
  const teardownDetached = () => {
    const G = window.__gofastr;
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
    if (!root || !root.querySelectorAll) return;
    root.querySelectorAll(SEL).forEach(wire);
    if (root.matches && root.matches(SEL)) wire(root);
  };

  if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', () => scan(document));
  } else {
    scan(document);
  }

  // On SPA navigation, tear down listeners for computed elements that left the
  // DOM BEFORE the new page's scanner re-wires the fresh markers.
  window.addEventListener('gofastr:navigate', teardownDetached);
  // A non-navigate swap (island/poll/signal innerHTML) that removes a
  // computed node never fires gofastr:navigate, so the handler above
  // alone leaks the recompute closure. A MutationObserver catches the
  // detach: teardownDetached is idempotent (it only reclaims nodes no
  // longer isConnected), so running it on any childList change is safe
  // and cheap, the wired set is tiny.
  if (typeof MutationObserver === 'function') {
    new MutationObserver(() => { teardownDetached(); })
      .observe(document, { childList: true, subtree: true });
  }

  if (window.__gofastr) {
    window.__gofastr._moduleScanners = window.__gofastr._moduleScanners || {};
    window.__gofastr._moduleScanners['computed'] = (root) => scan(root);
  }
  (window.__gofastr.loadedModules = window.__gofastr.loadedModules || {}).computed = true;
})();
