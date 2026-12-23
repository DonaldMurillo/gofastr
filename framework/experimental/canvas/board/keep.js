// canvas-board-keep: keeps what the reader is in the middle of when an update
// replaces a board: the focus, what is typed in a node and the last sentence it
// said. Loaded by the kernel on [data-fui-board].
(() => {
  'use strict';
  const NAME = 'canvas-board-keep';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const kit = NS._board, { boardOf } = kit;

  // An update replaces the board, so its live region stands outside it: a
  // screen reader misses what a region said that is gone a moment later. In a
  // dialog that is inside it, since the rest of the page is inert.
  const parentOf = kit.parentOf = (b) => {
    const widget = b.root.closest('[data-cui-widget]');
    return widget?.isConnected ? widget : document.body;
  };
  const lines = new Map();
  kit.say = (b, key, vars) => {
    const line = lines.get(b);
    if (line) line.textContent = NS.say('', b.say[key], vars);
  };
  const drop = () => lines.forEach((line, b) => {
    if (b.root.isConnected) return;
    line.remove();
    lines.delete(b);
  });
  window.addEventListener('gofastr:navigate', drop);

  // The control that had the focus, by what it is on the board. Several can
  // have one name, and then their order tells.
  const KINDS = ['data-fui-board-grip', 'data-fui-board-out', 'data-fui-board-in', 'id', 'name'], NODE = '[data-fui-board-node]';
  let focus = null;
  document.addEventListener('focusin', ({ target }) => {
    const b = boardOf(target), kind = KINDS.find((name) => target.hasAttribute(name));
    focus = b && { b, target, kind, id: target.closest(NODE)?.getAttribute('data-fui-board-node') };
  });
  // The reader left it for nothing; an update takes it off the page instead.
  document.addEventListener('focusout', ({ target }) => queueMicrotask(() => {
    if (target.isConnected && document.activeElement === document.body) focus = null;
  }));
  function refocus(b) {
    if (focus?.b !== b || document.activeElement !== document.body) return;
    const { target, kind, id } = focus;
    const alike = (el) => [...el?.querySelectorAll('[' + kind + ']') || []].filter((el) => el.getAttribute(kind) === target.getAttribute(kind));
    const same = kind && alike(id ? b.nodes.get(id)?.el : b.root)[alike(target.closest(id ? NODE : '[data-fui-board]')).indexOf(target)];
    (same || b.view).focus({ preventScroll: true });
    if (same && target.selectionStart != null) same.setSelectionRange?.(target.selectionStart, target.selectionEnd);
  }

  // refill puts what the reader changed in a node's controls into the new ones.
  // The server has the last word: a control it now sends with another value
  // keeps that, and so does a form whose own answer this is.
  const controls = (el) => [...el.querySelectorAll('input[name],select[name],textarea[name]')];
  const isBox = (el) => /^(checkbox|radio)$/.test(el.type);
  const marks = (list) => [...list.options].map((o) => [o.value, o.defaultSelected]).join('\n');
  function refill(from, to) {
    if (from.type === 'file' || from.closest('[aria-busy]')) return;
    const [now, first] = isBox(from) ? ['checked', 'defaultChecked'] : ['value', 'defaultValue'];
    if (!from.options) {
      if (from[first] === to[first]) to[now] = from[now];
    } else if (marks(from) === marks(to)) [...to.options].forEach((o, i) => { o.selected = from.options[i].selected; });
  }

  kit.each((b, was) => {
    drop();
    const line = lines.get(b) || Object.assign(document.createElement('p'), { className: 'fui-visually-hidden', role: 'status' });
    lines.set(b, line);
    if (line.parentNode !== parentOf(b)) parentOf(b).append(line);
    if (!was) return;
    for (const [id, { el }] of was.nodes) {
      const left = controls(el);
      for (const to of b.nodes.has(id) ? controls(b.nodes.get(id).el) : []) {
        const i = left.findIndex((from) => from.name === to.name && from.type === to.type && (!isBox(to) || from.value === to.value));
        if (i >= 0) refill(left.splice(i, 1)[0], to);
      }
    }
    queueMicrotask(() => refocus(b));
  });
})();
