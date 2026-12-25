// Reveal runtime module: one-shot IntersectionObserver entrance animations ([data-cui-reveal]).
(() => {
  'use strict';

  const G = window.__gofastr = window.__gofastr || {};
  const REVEAL_ATTR = 'data-cui-reveal';
  const HIDDEN_CLASS = 'cui-hidden';
  const REVEALED_CLASS = 'cui-revealed';

  const observer = new IntersectionObserver((entries) => {
    for (const entry of entries) {
      if (!entry.isIntersecting) continue;
      const el = entry.target;
      el.classList.remove(HIDDEN_CLASS);
      el.classList.add(REVEALED_CLASS, 'cui-reveal-' + (el.getAttribute(REVEAL_ATTR) || 'fade-in'));
      observer.unobserve(el);
    }
  }, { threshold: 0.1 });

  const onScreen = (el) => {
    const r = el.getBoundingClientRect();
    return r.bottom > 0 && r.right > 0 && r.top < innerHeight && r.left < innerWidth;
  };
  // Track observed nodes in memory so cached screen replays re-observe cleanly.
  const observed = new WeakSet();
  const setupOne = (el, painted) => {
    if (el.classList.contains(REVEALED_CLASS) || observed.has(el)) return;
    observed.add(el);
    if (painted && onScreen(el)) { el.classList.add(REVEALED_CLASS); return; }
    el.classList.add(HIDDEN_CLASS);
    observer.observe(el);
  };

  const scan = (root, painted) => G._each?.(root, '[' + REVEAL_ATTR + ']', (el) => setupOne(el, painted));

  scan(document, true);
  (G.loadedModules ||= {}).reveal = true;
  (G._moduleScanners ||= {}).reveal = (root) => scan(root, false);
})();
