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
  // scenes holds each canvas's drawing; shown, by root id, the drawing the
  // next canvas with that id moves on from.
  const scenes = new WeakMap();
  const shown = new Map();

  // A column of numbers: 16-bit steps between min and max, each sent as the
  // difference from the one before. 65535 is NaN.
  function column([min, max, data]) {
    const bytes = atob(data);
    const out = new Float64Array(bytes.length / 2);
    for (let i = 0, q = 0; i < out.length; i++) {
      q = (q + bytes.charCodeAt(2 * i) + 256 * bytes.charCodeAt(2 * i + 1)) & 65535;
      out[i] = q === 65535 ? NaN : min + (max - min) * q / 65534;
    }
    return out;
  }

  function load(el) {
    const s = JSON.parse(el.getAttribute(ATTR));
    const ops = (s.ops || []).map((op) => op.split(' ')), cols = (s.cols || []).map(column);
    const calls = [];
    for (let at = 0; at < s.run.length;) {
      const [name, kinds = ''] = ops[s.run[at++]];
      calls.push([name, kinds, [...kinds].map((kind) => {
        const v = s.run[at++];
        return kind === 'd' ? s.run.slice(at, at += v) : kind === 'p' ? cols[v] : v;
      })]);
    }
    return { ...s, el, calls, now: calls };
  }

  // The calls the browser's context does not have.
  const own = {
    resetTransform: (s) => s.base(),
    fillCircles({ ctx }, xs, ys, r) {
      ctx.beginPath();
      for (let i = 0; i < xs.length; i++) {
        if (isNaN(xs[i] + ys[i])) continue;
        ctx.beginPath();
        ctx.arc(xs[i], ys[i], r, 0, 7);
        ctx.fill();
      }
    },
    polyline({ ctx }, xs, ys) {
      let pen = 'moveTo';
      for (let i = 0; i < xs.length; i++) {
        const gap = isNaN(xs[i] + ys[i]);
        if (!gap) ctx[pen](xs[i], ys[i]);
        pen = gap ? 'moveTo' : 'lineTo';
      }
    },
    label: (s, box, x, y) => own.place(s, box, x, y, 0, 0),
    place({ ctx, el }, box, x, y, w, h) {
      const m = ctx.getTransform();
      const at = [[x, y], [x + w, y], [x, y + h], [x + w, y + h]].map(([a, b]) => m.transformPoint({ x: a, y: b }));
      const put = (from, extent, shares) => {
        const low = Math.min(...shares);
        box.style[from] = low * 100 + '%';
        box.style[extent] = (Math.max(...shares) - low) * 100 + '%';
      };
      put('left', 'width', at.map((p) => p.x / el.width));
      put('top', 'height', at.map((p) => p.y / el.height));
    },
  };

  function resolve(s) {
    const { el, ctx } = s;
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
    const colors = (s.col || []).map((css) => computed('color', css));
    s.tables = {
      s: s.str,
      c: colors,
      f: (s.font || []).map((css) => computed('font', css)),
      g: (s.grad || []).map(([coords, stops]) => {
        const g = ctx[GRADIENTS[coords.length]](...coords);
        for (let i = 0; i < stops.length; i += 2) g.addColorStop(stops[i], colors[stops[i + 1]]);
        return g;
      }),
      i: [...el.querySelectorAll('img')].map((img) => (img.complete && img.naturalWidth ? img : null)),
      b: [...el.parentElement.children].filter((box) => box.matches('[data-fui-canvas-box]')),
    };
  }

  function paint(s) {
    const { el, ctx, w, h, zoom = 1 } = s;
    const scale = Math.min((window.devicePixelRatio || 1) * zoom, Math.sqrt(MAX_PIXELS / (w * h)));
    // Setting the width also clears the canvas and resets its state.
    el.width = Math.max(1, Math.floor(w * scale));
    el.height = Math.max(1, Math.floor(h * scale));
    el.style.width = w * zoom + 'px';
    s.base = () => ctx.setTransform(el.width / w, 0, 0, el.height / h, 0, 0);
    s.base();
    for (const [name, kinds, raw] of s.now) {
      // Shadows ignore the transform, so the pixel ratio goes on here.
      const args = raw.map((v, i) => (kinds[i] === 'x' ? v * scale : s.tables[kinds[i]] ? s.tables[kinds[i]][v] : v));
      if (args[0] === null) continue;
      if (own[name]) own[name](s, ...args);
      else if (name[0] === '=') ctx[name.slice(1)] = args[0];
      else ctx[name](...args);
    }
  }

  function draw(s, moving) {
    try {
      s.ctx = s.ctx || s.el.getContext('2d');
      if (!s.ctx) return;
      if (!moving) resolve(s);
      paint(s);
    } catch (e) { console.error('[gofastr] canvas:', e); }
  }

  // For a module that moves what a drawing shows: change returns the scene's new
  // size, the CSS pixels of a unit (zoom) and the calls to draw now.
  NS._canvasChange = (el, change) => {
    const s = scenes.get(el);
    if (s) draw(Object.assign(s, change(s)), true);
  };

  const between = (a, b, t) => (typeof b === 'number' ? a + (b - a) * t : a.length === b.length ? b.map((v, i) => between(a[i], v, t)) : b);

  // move draws s from the calls on screen to its own, when both make the same
  // calls in the same order.
  function move(s, { now: from }) {
    const start = performance.now();
    const step = (time) => {
      const t = Math.min(1, Math.max(0, time - start) / s.ms), eased = t * t * (3 - 2 * t);
      s.now = t === 1 ? s.calls : s.calls.map(([name, kinds, args], c) =>
        [name, kinds, args.map((v, i) => ('nxdp'.includes(kinds[i]) ? between(from[c][2][i], v, eased) : v))]);
      draw(s, time !== start);
      if (t < 1) requestAnimationFrame((next) => s.el.isConnected && step(next));
    };
    step(start);
  }

  const dirty = new Set();
  function redraw(el) {
    if (!dirty.size) {
      requestAnimationFrame(() => {
        const all = [...dirty];
        dirty.clear();
        for (const one of all) if (one.isConnected) draw(scenes.get(one));
      });
    }
    dirty.add(el);
  }
  function redrawAll() {
    for (const el of document.querySelectorAll(SEL)) if (scenes.has(el)) redraw(el);
  }

  function mount(el) {
    if (scenes.has(el)) return;
    const s = load(el);
    scenes.set(el, s);
    el.addEventListener('contextrestored', () => redraw(el));
    for (const img of el.querySelectorAll('img')) {
      if (!img.complete) img.addEventListener('load', () => redraw(el), { once: true });
    }
    const id = el.parentElement.id, from = shown.get(id);
    if (id) shown.set(id, s);
    const alike = from && from.now.length === s.calls.length && from.now.every(([name, kinds], i) => name === s.calls[i][0] && kinds === s.calls[i][1]);
    if (s.ms && alike && !matchMedia('(prefers-reduced-motion: reduce)').matches) move(s, from);
    else draw(s);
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
    // One answer can replace several drawings, and scans them one by one.
    setTimeout(() => {
      for (const [id, s] of shown) if (!s.el.isConnected) shown.delete(id);
    });
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
