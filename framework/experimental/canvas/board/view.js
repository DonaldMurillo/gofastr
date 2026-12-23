// canvas-board-view: pans the board of canvas-board by a drag and zooms it by
// its buttons and a pinch. Loaded by the kernel on [data-fui-board].
(() => {
  'use strict';
  const NAME = 'canvas-board-view';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const kit = NS._board, { boardOf, hold, draw, atOf } = kit;
  const CONTROLS = 'a,button,input,select,textarea,label,summary,[contenteditable],[tabindex]';
  const NODE = '[data-fui-board-node]', LEAST = 0.25, MOST = 2, ALL = 0.01;

  // spot is where the pointer is, in the board's own units.
  kit.spot = (b, e) => {
    const r = b.layer.getBoundingClientRect();
    return [(e.clientX - r.left) / b.zoom, (e.clientY - r.top) / b.zoom];
  };
  const zoomTo = (b, zoom, x, y) => kit.bring(b, hold(zoom, Math.min(LEAST, b.zoom), MOST), kit.spot(b, { clientX: x, clientY: y }), x, y);

  // A drag has a move, may have a start, a done and an end, and names the node
  // it holds in id. edit.js replaces grab, which returns the drag a press starts.
  kit.grab = () => null;
  const pan = (b, e) => {
    let { clientX: x, clientY: y } = e;
    return { move(e) {
      const at = atOf(b);
      draw(b, [at[0] + e.clientX - x, at[1] + e.clientY - y]);
      [x, y] = [e.clientX, e.clientY];
    } };
  };
  document.addEventListener('pointerdown', (e) => {
    kit.dragged = false;
    const b = boardOf(e.target);
    if (!b || e.button || !e.isPrimary || !b.view.contains(e.target)) return;
    drop();
    // The view has a tabindex, so on nothing else to press it is the closest.
    const free = e.pointerType === 'mouse' && e.target.closest(CONTROLS) === b.view;
    const does = kit.grab(b, e, free) || free && !e.target.closest(NODE) && pan(b, e);
    if (does) kit.drag = Object.assign(does, { board: b, pointer: e.pointerId, x: e.clientX, y: e.clientY });
  });
  document.addEventListener('pointermove', (e) => {
    if (kit.drag?.pointer !== e.pointerId) return;
    // The button came up where the page could not see it, or the board is gone.
    if (!e.buttons || !kit.drag.board.root.isConnected) return drop();
    if (!kit.drag.last) {
      if (Math.hypot(e.clientX - kit.drag.x, e.clientY - kit.drag.y) < 4) return;
      kit.drag.board.view.setPointerCapture(kit.drag.pointer);
      kit.drag.start?.();
    }
    kit.drag.move(kit.drag.last = e);
  });
  // drop ends a drag that changes nothing. dragged says whether there was one:
  // the click after a drag is no click.
  const drop = kit.drop = () => {
    const was = kit.drag;
    kit.drag = null;
    kit.dragged = !!was?.last;
    if (!kit.dragged) return;
    was.end?.();
    draw(was.board);
  };
  document.addEventListener('pointerup', (e) => {
    if (kit.drag?.pointer !== e.pointerId) return;
    if (kit.drag.last && kit.drag.board.root.isConnected) kit.drag.done?.(e);
    drop();
  });
  // The browser's own drags, of a text or a picture, would end this one.
  for (const its of ['selectstart', 'dragstart']) document.addEventListener(its, (e) => { if (kit.drag) e.preventDefault(); });
  document.addEventListener('pointercancel', (e) => { if (kit.drag?.pointer === e.pointerId) drop(); });

  document.addEventListener('click', (e) => {
    const b = boardOf(e.target), id = e.target.closest?.('button')?.id;
    const does = b && ['in', 'out', 'fit'].find((name) => id === b.root.id + '-zoom-' + name);
    if (!does) return;
    const r = b.view.getBoundingClientRect();
    if (does === 'fit') kit.fit(b, ALL);
    else zoomTo(b, b.zoom * (does === 'in' ? 1.25 : 0.8), r.left + r.width / 2, r.top + r.height / 2);
    kit.say(b, 'zoom', { percent: Math.round(b.zoom * 100) });
  });
  kit.each((b) => {
    const { view } = b;
    // A pinch on a trackpad arrives as a wheel with Ctrl; a plain wheel scrolls.
    view.addEventListener('wheel', (e) => {
      if (!e.ctrlKey && !e.metaKey) return;
      e.preventDefault();
      zoomTo(b, b.zoom * Math.exp(-hold(e.deltaY, -50, 50) / 100), e.clientX, e.clientY);
    }, { passive: false });
    const drags = () => kit.drag?.board === b && kit.drag.last;
    view.addEventListener('scroll', () => { if (view.isConnected && drags()) kit.drag.move(kit.drag.last); }, { passive: true });
    if (kit.drag?.board !== b) return;
    if (kit.drag.id && !b.nodes.has(kit.drag.id)) {
      if (kit.drag.last) kit.drag.end();
      kit.drag = null;
    } else if (kit.drag.last) view.setPointerCapture(kit.drag.pointer);
  });
})();
