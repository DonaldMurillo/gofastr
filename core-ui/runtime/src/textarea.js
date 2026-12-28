// TextArea autogrow module ([data-cui-autogrow]): uses native field-sizing:content where supported, else scrollHeight fallback.
(() => {
  'use strict';
  const G = window.__gofastr = window.__gofastr || {};
  const native = typeof CSS !== 'undefined' && typeof CSS.supports === 'function' && CSS.supports('field-sizing', 'content');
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
    for (const ta of observed) {
      if (ta.isConnected) continue;
      observer.unobserve(ta);
      observed.delete(ta);
    }
  };
  if (observer) {
    if (G?._detach) G._detach.add(prune);
    else if (typeof MutationObserver !== 'undefined' && document.documentElement) {
      new MutationObserver((ms) => { if (ms.some((m) => m.removedNodes.length)) prune(); }).observe(document.documentElement, { childList: true, subtree: true });
    }
  }

  function wire(ta) {
    if (!ta) return;
    if (native) {
      const cs = getComputedStyle(ta);
      const px = (a, b, c, d) => cs.boxSizing === 'border-box' ? ' + ' + (parseFloat(cs[a]) + parseFloat(cs[b]) + parseFloat(cs[c]) + parseFloat(cs[d])) + 'px' : '';
      ta.style.minBlockSize = 'calc(' + ta.rows + 'lh' + px('paddingTop', 'paddingBottom', 'borderTopWidth', 'borderBottomWidth') + ')';
      ta.style.minInlineSize = 'min(100%, ' + ta.cols + 'ch' + px('paddingLeft', 'paddingRight', 'borderLeftWidth', 'borderRightWidth') + ')';
      ta.style.fieldSizing = 'content';
      return;
    }
    if (observer && !observed.has(ta)) { observed.add(ta); observer.observe(ta); }
    if (wired.has(ta)) { wired.get(ta).grow(); return; }
    const grow = () => {
      if (!ta.getClientRects().length) return;
      ta.style.height = 'auto';
      ta.style.height = ta.scrollHeight + ta.offsetHeight - ta.clientHeight + 'px';
    };
    wired.set(ta, { grow, width: 0 });
    ta.addEventListener('input', grow);
    ta.addEventListener('focus', grow);
    if (ta.form) ta.form.addEventListener('reset', () => requestAnimationFrame(grow));
    Promise.resolve().then(grow);
  }

  const scan = (root) => {
    if (G?._each) return G._each(root, 'textarea[data-cui-autogrow]', wire);
    const s = root?.querySelectorAll ? root : document;
    if (s.matches?.('textarea[data-cui-autogrow]')) wire(s);
    s.querySelectorAll('textarea[data-cui-autogrow]').forEach(wire);
  };
  scan(document);

  (G._moduleScanners ||= {}).textarea = scan;
  (G.loadedModules ||= {}).textarea = true;
})();
