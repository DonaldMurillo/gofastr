// canvas-select: lets the reader mark a box on a drawing, with a pointer or
// the arrow keys, and submits it through the form's own RPC. Loaded by the
// kernel on [data-fui-canvas-select].
(() => {
  'use strict';
  const NAME = 'canvas-select';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const SEL = '[data-fui-canvas-select]';
  const page = document.documentElement;
  const hold = (v) => Math.min(1, Math.max(0, v));
  // The area the reader works on, by its root's id, because an update can swap
  // the drawing while they drag: its box, as shares of the drawing, whether
  // the box is still to be submitted, the drag that is moving it, and whether
  // the area had the focus.
  let id = '', box = null, unsent = false, drag = null, focused = false;
  const seen = new WeakSet();

  const form = () => document.getElementById(id)?.querySelector(':scope > ' + SEL);
  const fields = (f) => [...f.querySelectorAll('input')];
  const size = (f) => f.getAttribute('data-fui-canvas-select').split(' ').map(Number);
  const spanOf = ([x0, y0, x1, y1]) => [Math.min(x0, x1), Math.min(y0, y1), Math.max(x0, x1), Math.max(y0, y1)];

  // The box the server marked: the fields' own values.
  function sent(f) {
    const [w, h] = size(f), v = fields(f).map((input) => input.defaultValue);
    return v[2] ? [v[0] / w, v[1] / h, v[2] / w, v[3] / h] : null;
  }

  function show(f, b) {
    const mark = f?.querySelector('span');
    if (!mark) return;
    mark.hidden = !b;
    if (!b) return;
    const [x0, y0, x1, y1] = spanOf(b);
    mark.style.left = x0 * 100 + '%';
    mark.style.top = y0 * 100 + '%';
    mark.style.width = (x1 - x0) * 100 + '%';
    mark.style.height = (y1 - y0) * 100 + '%';
  }

  function set(b) {
    box = b;
    unsent = !!b;
    show(form(), b);
  }
  function start(f) {
    const next = f.parentElement.id;
    if (next === id) return;
    if (unsent) set(null);
    id = next;
    box = sent(f);
  }
  function submit() {
    const f = form();
    if (!f) return;
    const [w, h] = size(f);
    const inputs = fields(f);
    spanOf(box).forEach((v, i) => { inputs[i].value = +(v * (i % 2 ? h : w)).toFixed(2); });
    unsent = false;
    HTMLFormElement.prototype.requestSubmit.call(f);
  }

  const at = (e) => {
    const r = form().getBoundingClientRect();
    return [hold((e.clientX - r.left) / r.width), hold((e.clientY - r.top) / r.height)];
  };

  document.addEventListener('pointerdown', (e) => {
    const f = e.target.closest?.(SEL);
    if (!f || e.button || !e.isPrimary) return;
    start(f);
    drag = { pointer: e.pointerId, x: e.clientX, y: e.clientY, from: at(e), was: box, unsent };
    page.setPointerCapture(e.pointerId);
  });
  document.addEventListener('pointermove', (e) => {
    if (drag?.pointer !== e.pointerId || !form()) return;
    if (!drag.moved && Math.hypot(e.clientX - drag.x, e.clientY - drag.y) < 4) return;
    drag.moved = true;
    set([...drag.from, ...at(e)]);
  });
  document.addEventListener('pointerup', (e) => {
    if (drag?.pointer !== e.pointerId) return;
    const { moved } = drag;
    drag = null;
    if (moved) submit();
  });
  document.addEventListener('pointercancel', (e) => {
    if (drag?.pointer !== e.pointerId) return;
    set(drag.was);
    unsent = drag.unsent;
    drag = null;
  });

  const KEYS = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] };
  const STEP = 0.02;
  document.addEventListener('focusin', (e) => { focused = !!e.target.closest?.(SEL); });
  document.addEventListener('keydown', (e) => {
    const f = e.target.closest?.(SEL), by = KEYS[e.key];
    if (!f || e.isComposing || e.keyCode === 229 || e.ctrlKey || e.metaKey || e.altKey) return;
    start(f);
    if (e.key === 'Escape' && box) set(null);
    else if (e.key === 'Enter' && box) submit();
    else if (by) {
      const b = box ? spanOf(box) : [0.4, 0.4, 0.6, 0.6];
      if (box) {
        by.forEach((d, i) => {
          const long = b[i + 2] - b[i];
          if (!e.shiftKey) b[i] = Math.min(1 - long, hold(b[i] + d * STEP));
          b[i + 2] = e.shiftKey ? Math.min(1, Math.max(b[i] + STEP, b[i + 2] + d * STEP)) : b[i] + long;
        });
      }
      set(b);
    } else return;
    e.preventDefault();
  });

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    for (const f of [scope, ...scope.querySelectorAll(SEL)]) {
      if (!f.matches?.(SEL) || seen.has(f)) continue;
      seen.add(f);
      const mine = f.parentElement.id === id;
      if (mine && !unsent && !drag) box = sent(f);
      show(f, mine ? box : sent(f));
      if (mine && focused && document.activeElement === document.body) f.firstElementChild.focus({ preventScroll: true });
    }
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
