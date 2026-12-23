// canvas-select: lets the reader mark a box on a drawing, with a pointer or
// the arrow keys, and submits it through the RPC of its form. Loaded by the
// kernel on [data-fui-canvas-select].
(() => {
  'use strict';
  const NAME = 'canvas-select';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;
  // The kernel does not see the form of a drawing, which is in a template.
  if (!document.__fuiStaticDispatch) NS.loadModule('rpc').catch(() => {});

  const SEL = '[data-fui-canvas-select]';
  const hold = (v) => Math.min(1, Math.max(0, v));
  // The area the reader works on, by its root's id, because an update can swap
  // the drawing while they drag: its box, as shares of the drawing, whether
  // the box is still to be submitted, and the drag that is moving it. It ends
  // with the page it is on (shown). focused is the id of the drawing that has
  // the keyboard focus.
  let id = '', box = null, unsent = false, drag = null, focused, shown = NS._navShown;
  // The form that waits for the answer, by its drawing's id. The runtime drops
  // an answer to a form that has left the page, so a form is in the page only
  // while its drawing is. An answer can take the drawing's place, or the widget
  // around it, and the rest of its action needs the form: an answered one stays
  // until its request is over and the reader sends the next box.
  const asking = new Map(), answered = new WeakSet(), over = new WeakSet();
  const waits = (of) => asking.has(of) && !answered.has(asking.get(of));
  const put = (f, drawing) => (drawing.closest('[data-cui-widget]') || document.body).append(f);
  new MutationObserver(() => asking.forEach((f, of) => {
    const drawing = document.getElementById(of);
    if (answered.has(f)) {
      if (!f.isConnected) document.body.append(f);
    } else if (!drawing === !f.isConnected) return;
    else if (drawing) put(f, drawing);
    else f.remove();
  })).observe(document.body, { childList: true, subtree: true });
  const seen = new WeakSet();

  // Asked once here too: a modal focuses the drawing before this script loads.
  const look = () => { focused = document.activeElement?.closest(SEL)?.parentElement.id; };
  look();

  // The element over the drawing. Its form is in a template: an app's own form
  // can be around the drawing, and a form in a form breaks both.
  const areaOf = (of) => document.getElementById(of)?.querySelector(':scope > ' + SEL);
  const area = () => areaOf(id);
  const form = (f) => f.querySelector('template').content.firstElementChild;
  const fields = (el) => [...el.querySelectorAll('input')];
  const size = (f) => f.getAttribute('data-fui-canvas-select').split(' ').map(Number);
  const spanOf = ([x0, y0, x1, y1]) => [Math.min(x0, x1), Math.min(y0, y1), Math.max(x0, x1), Math.max(y0, y1)];

  // The box the server has: the one it marked, or the last one it took.
  function taken(f, from = form(f)) {
    const [w, h] = size(f), v = fields(from).map((input) => input.value);
    return v[2] ? [v[0] / w, v[1] / h, v[2] / w, v[3] / h] : null;
  }
  // The box of the request that is out, or else the server's.
  function sent(f) {
    const of = f.parentElement.id, copy = asking.get(of);
    return taken(f, waits(of) && !over.has(copy) ? copy : undefined);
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
  function say(f) {
    const at = f.querySelector('[role=status]');
    const [left, top, right, bottom] = (box || []).map((v) => Math.round(v * 100));
    at.textContent = box ? NS.say('', at.getAttribute('data-fui-canvas-select-text'), { left, top, right, bottom }) : '';
  }

  function set(b) {
    box = b;
    unsent = !!b;
    show(area(), b);
  }
  // leave takes an unsent box off the drawing the reader is done with.
  function leave() {
    const f = area();
    if (f) show(f, sent(f));
  }
  function turnPage() {
    if (shown === NS._navShown) return;
    shown = NS._navShown;
    leave();
    asking.forEach((f) => f.remove());
    asking.clear();
    id = focused = '';
    box = drag = null;
    unsent = false;
  }
  function start(f) {
    turnPage();
    const next = f.parentElement.id;
    if (next === id) return;
    if (drag) cancel({ pointerId: drag.pointer });
    leave();
    id = next;
    show(f, box = sent(f));
    unsent = false;
  }
  // settle ends a submit. A box the server refused was not sent, and one it did
  // not clear is back.
  function settle(of, values, ok) {
    const f = areaOf(of);
    if (!f) return;
    if (ok) fields(form(f)).forEach((input, i) => { input.value = values[i]; });
    if (of !== id) return;
    if (!ok && box) unsent = true;
    else if (!unsent) {
      show(f, box = taken(f));
      if (!ok) say(f);
    }
  }
  // submit sends the box, or four empty fields for none. A side is at least a
  // pixel: a drag straight across marks a thin area. A copy that no update of
  // the drawing replaces does the asking.
  function submit() {
    const f = area();
    if (!f) return;
    const unit = size(f), b = box && spanOf(box), copy = document.importNode(form(f), true), mine = id;
    fields(copy).forEach((input, i) => {
      const side = i % 2, least = 1 / unit[side];
      const low = b && Math.min(b[side], 1 - least);
      input.value = b ? +((i < 2 ? low : Math.max(b[i], low + least)) * unit[side]).toFixed(2) : '';
    });
    unsent = false;
    asking.forEach((old, of) => {
      if (of !== id && (document.getElementById(of) || !over.has(old))) return;
      old.remove();
      asking.delete(of);
    });
    asking.set(id, copy);
    const values = fields(copy).map((input) => input.value);
    copy.addEventListener('gofastr:formresult', ({ detail }) => {
      answered.add(copy);
      settle(mine, values, detail.ok);
    });
    // It is busy until its request ends, which a newer one on its signal does too.
    new MutationObserver(() => {
      if (copy.hasAttribute('aria-busy')) return;
      over.add(copy);
      const now = areaOf(mine);
      if (now && mine !== id) show(now, sent(now));
    }).observe(copy, { attributeFilter: ['aria-busy'] });
    put(copy, f);
    HTMLFormElement.prototype.requestSubmit.call(copy);
  }

  const at = (e) => {
    const r = area().getBoundingClientRect();
    return [hold((e.clientX - r.left) / r.width), hold((e.clientY - r.top) / r.height)];
  };

  document.addEventListener('pointerdown', (e) => {
    const f = e.target.closest?.(SEL);
    if (!f || e.button || !e.isPrimary) return;
    // A mouse and a finger are each the primary one of their kind.
    if (drag) cancel({ pointerId: drag.pointer });
    start(f);
    drag = { pointer: e.pointerId, x: e.clientX, y: e.clientY, from: at(e), was: box, unsent };
    f.firstElementChild.setPointerCapture(e.pointerId);
  });
  function cancel(e) {
    if (drag?.pointer !== e.pointerId) return;
    const f = area();
    set(drag.unsent || !f ? drag.was : sent(f));
    unsent = drag.unsent;
    drag = null;
  }
  document.addEventListener('pointercancel', cancel);
  document.addEventListener('pointermove', (e) => {
    if (drag?.pointer !== e.pointerId || !area()) return;
    // The button came up where the page could not see it.
    if (!e.buttons) return cancel(e);
    if (!drag.moved && Math.hypot(e.clientX - drag.x, e.clientY - drag.y) < 4) return;
    drag.moved = true;
    set([...drag.from, ...at(e)]);
  });
  document.addEventListener('pointerup', (e) => {
    if (drag?.pointer !== e.pointerId) return;
    const { moved } = drag;
    drag = null;
    if (!moved) return;
    // The click that comes with it is not for what holds the drawing.
    const take = (click) => {
      click.stopPropagation();
      click.preventDefault();
    };
    document.addEventListener('click', take, true);
    setTimeout(() => document.removeEventListener('click', take, true));
    submit();
  });

  // An update that removes the focused area leaves it out of the page, and one
  // the reader left stays in it.
  const refocus = ({ target }) => queueMicrotask(() => target.isConnected && look());
  document.addEventListener('focusin', refocus);
  document.addEventListener('focusout', refocus);

  const KEYS = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] };
  const STEP = 0.02;
  document.addEventListener('keydown', (e) => {
    const f = e.target.closest?.(SEL), by = KEYS[e.key];
    if (!f || !by && e.key !== 'Enter' && e.key !== 'Escape' || e.isComposing || e.keyCode === 229 || e.ctrlKey || e.metaKey || e.altKey) return;
    start(f);
    if (e.key === 'Escape' && (box || drag)) {
      drag = null;
      set(null);
      say(f);
      if (taken(f) || waits(id)) submit();
    } else if (e.key === 'Enter' && box) submit();
    else if (by) {
      const b = box ? spanOf(box) : [0.4, 0.4, 0.6, 0.6];
      if (box) {
        by.forEach((d, i) => {
          if (!d) return;
          const long = b[i + 2] - b[i];
          if (!e.shiftKey) b[i] = Math.min(1 - long, hold(b[i] + d * STEP));
          b[i + 2] = e.shiftKey ? Math.min(1, Math.max(b[i] + STEP, b[i + 2] + d * STEP)) : b[i] + long;
        });
      }
      set(b);
      say(f);
    } else return;
    // Not for a shortcut on the same key, nor for what holds the drawing.
    e.stopPropagation();
    e.preventDefault();
  }, true);

  function scan(root) {
    turnPage();
    const scope = root && root.querySelectorAll ? root : document;
    for (const f of [scope, ...scope.querySelectorAll(SEL)]) {
      if (!f.matches?.(SEL) || seen.has(f)) continue;
      seen.add(f);
      const mine = f.parentElement.id === id;
      if (mine && !drag?.moved && !(unsent && focused === id)) {
        box = sent(f);
        unsent = false;
      }
      show(f, mine ? box : sent(f));
      if (f.parentElement.id === focused && document.activeElement === document.body) f.firstElementChild.focus({ preventScroll: true });
      if (mine && drag) f.firstElementChild.setPointerCapture(drag.pointer);
    }
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
