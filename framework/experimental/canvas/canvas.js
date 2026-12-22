// canvas: replays the drawing framework/experimental/canvas recorded onto
// its <canvas>. Loaded by the kernel on [data-fui-canvas].
(() => {
  'use strict';
  const NAME = 'canvas';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const ATTR = 'data-fui-canvas';
  const SEL = '[' + ATTR + ']';
  const MAX_PIXELS = 16777216;
  const GRADIENTS = { 3: 'createConicGradient', 4: 'createLinearGradient', 6: 'createRadialGradient' };
  const painted = new WeakSet();

  function paint(el) {
    const { w, h, ops = [], str = [], col = [], font = [], grad = [], run } = JSON.parse(el.getAttribute(ATTR));
    const ctx = el.getContext('2d');
    if (!ctx) return;
    const scale = Math.min(window.devicePixelRatio || 1, Math.sqrt(MAX_PIXELS / (w * h)));
    // Setting the width also clears the canvas and resets its state.
    el.width = Math.max(1, Math.floor(w * scale));
    el.height = Math.max(1, Math.floor(h * scale));
    el.style.width = w + 'px';
    const base = () => ctx.setTransform(el.width / w, 0, 0, el.height / h, 0, 0);

    // The element resolves var() and color-mix(). An app's own transition
    // would answer with the color it is leaving.
    const computed = (prop, css) => {
      if (css[0] === '#') return css;
      el.style.transition = 'none';
      el.style[prop] = css;
      const value = getComputedStyle(el)[prop];
      el.style[prop] = el.style.transition = '';
      return value;
    };
    const colors = col.map((css) => computed('color', css));
    const tables = {
      s: str,
      c: colors,
      f: font.map((css) => computed('font', css)),
      g: grad.map(([coords, stops]) => {
        const g = ctx[GRADIENTS[coords.length]](...coords);
        for (let i = 0; i < stops.length; i += 2) g.addColorStop(stops[i], colors[stops[i + 1]]);
        return g;
      }),
      i: [...el.querySelectorAll('img')].map((img) => (img.complete && img.naturalWidth ? img : null)),
    };

    const calls = ops.map((op) => op.split(' '));
    base();
    for (let at = 0; at < run.length;) {
      const [name, kinds = ''] = calls[run[at++]];
      const args = [...kinds].map((kind) => {
        const v = run[at++];
        if (kind === 'n') return v;
        // Shadows ignore the transform, so the pixel ratio goes on here.
        if (kind === 'x') return v * scale;
        if (kind === 'd') return run.slice(at, at += v);
        return tables[kind][v];
      });
      if (args[0] === null) continue;
      if (name === 'resetTransform') base();
      else if (name[0] === '=') ctx[name.slice(1)] = args[0];
      else ctx[name](...args);
    }
  }

  function draw(el) {
    try { paint(el); } catch (e) { console.error('[gofastr] canvas:', e); }
  }

  const dirty = new Set();
  function redraw(el) {
    if (!dirty.size) {
      requestAnimationFrame(() => {
        const all = [...dirty];
        dirty.clear();
        for (const one of all) if (one.isConnected) draw(one);
      });
    }
    dirty.add(el);
  }
  function redrawAll() {
    for (const el of document.querySelectorAll(SEL)) if (painted.has(el)) redraw(el);
  }

  function mount(el) {
    if (painted.has(el)) return;
    painted.add(el);
    el.addEventListener('contextrestored', () => redraw(el));
    for (const img of el.querySelectorAll('img')) {
      if (!img.complete) img.addEventListener('load', () => redraw(el), { once: true });
    }
    draw(el);
  }

  // What a drawing reads from the page: the theme, its fonts, the pixel ratio.
  new MutationObserver(redrawAll).observe(document.documentElement, { attributeFilter: ['class', 'data-color-scheme'] });
  document.fonts?.addEventListener('loadingdone', redrawAll);
  (function watchRatio() {
    matchMedia('(resolution: ' + window.devicePixelRatio + 'dppx)').addEventListener('change', () => {
      redrawAll();
      watchRatio();
    }, { once: true });
  })();

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    if (scope.matches && scope.matches(SEL)) mount(scope);
    for (const el of scope.querySelectorAll(SEL)) mount(el);
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
