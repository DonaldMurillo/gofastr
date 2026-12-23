// canvas-board-edit: lets the reader move the nodes of a board and draw wires.
// Loaded by the kernel on [data-fui-board-edit].
(() => {
  'use strict';
  const NAME = 'canvas-board-edit';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const kit = NS._board, { boardOf, say, send, draw, portOf, endOf, spot } = kit;
  const NODE = '[data-fui-board-node]', GRIP = '[data-fui-board-grip]', OUT = 'button[data-fui-board-out]', IN = 'button[data-fui-board-in]';
  const SNAP = 10, STEP = 20, FAR = 100, LIMIT = 8000;
  // The node under the pointer, and the wire that waits for its other end.
  // kit.keys is the node moved by keys that are still down.
  let hand = null, join = null;

  const snap = (at) => at.map((v) => kit.hold(Math.round(v / SNAP) * SNAP, -LIMIT, LIMIT));
  const idOf = (el) => el.closest(NODE).getAttribute('data-fui-board-node');
  const nameOf = (b, id) => b.nodes.get(id).el.getAttribute('aria-label');
  const outOf = (el) => el.getAttribute('data-fui-board-out'), inOf = (el) => el.getAttribute('data-fui-board-in');

  // Where a node is: under the pointer, where the reader put it, or where the
  // server has it.
  const place = kit.place = (b, id) => (hand?.board === b && hand.id === id && hand.at) || b.held.get(id) || b.nodes.get(id).at;
  // The wire no node has yet: one the reader is drawing or one on its way.
  kit.loose = (b) => {
    const j = join?.board === b ? join : b.queue.find((item) => item.kind === 'connect' && !item.settled), v = j?.values;
    if (!v || !b.nodes.has(v.from) || (v.to ? !b.nodes.has(v.to) : !j.at)) return null;
    return kit.curve(endOf(b, v.from, 'out', v.out), v.to ? endOf(b, v.to, 'in', v.in) : j.at);
  };

  const sendMove = (b, node) => {
    const [x, y] = b.held.get(node);
    send(b, 'move', { node, x, y });
  };

  function joining(on) {
    const { board: b, values: { from, out } } = join;
    b.root.classList.toggle('is-joining', on);
    for (const port of b.nodes.get(from)?.el.querySelectorAll(OUT) || []) port.setAttribute('aria-pressed', on && outOf(port) === out);
  }
  function begin(b, from, out) {
    stop();
    if (!portOf(b, from, 'out', out)) return;
    join = { board: b, values: { from, out } };
    joining(true);
    say(b, 'join', { node: nameOf(b, from) });
  }
  function stop() {
    if (!join) return;
    const { board: b } = join;
    joining(false);
    join = null;
    draw(b);
    say(b, 'stop');
  }
  function finish(port) {
    const { board: b, values } = join, to = idOf(port);
    joining(false);
    join = null;
    send(b, 'connect', { ...values, to, in: inOf(port) }, { from: nameOf(b, values.from), to: nameOf(b, to) });
    draw(b);
  }
  // target is the port under the pointer, or the only one of another node there.
  function target(b, e) {
    const el = document.elementFromPoint(e.clientX, e.clientY);
    if (!b.root.contains(el)) return null;
    const node = el.closest(NODE), ports = node?.querySelectorAll(IN);
    return el.closest(IN) || (ports?.length === 1 && idOf(node) !== join.values.from ? ports[0] : null);
  }
  function aim(e) {
    if (!join) return;
    const { board: b } = join, port = target(b, e);
    join.at = port ? endOf(b, idOf(port), 'in', inOf(port)) : spot(b, e);
    draw(b);
  }
  document.addEventListener('pointermove', (e) => { if (join && !e.buttons && e.pointerType === 'mouse') aim(e); });

  kit.grab = (b, e, free) => {
    const node = e.target.closest(NODE), port = e.target.closest(OUT), grip = node?.querySelector(GRIP);
    if (port) return { start: () => begin(b, idOf(port), outOf(port)), move: aim, end: stop, done(e) {
      const to = join && target(b, e);
      if (to) finish(to);
    } };
    if (!grip || !grip.contains(e.target) && !free) return null;
    const id = idOf(node), [x, y] = spot(b, e), [left, top] = place(b, id);
    const look = (on) => b.nodes.get(id)?.el.classList.toggle('is-held', on);
    return hand = { id, start: () => look(true), move(e) {
      const now = spot(b, e);
      this.at = snap([now[0] + left - x, now[1] + top - y]);
      draw(b);
    }, end() {
      hand = null;
      look(false);
    }, done() {
      const { at } = this;
      this.at = null;
      if (String(at) === String(place(b, id))) return;
      b.held.set(id, at);
      sendMove(b, id);
    } };
  };
  kit.each((b) => {
    for (const id of b.held.keys()) if (!b.nodes.has(id)) b.held.delete(id);
    if (join?.board !== b) return;
    if (portOf(b, join.values.from, 'out', join.values.out)) joining(true);
    else join = null;
  });

  document.addEventListener('click', (e) => {
    const b = boardOf(e.target), out = b && e.target.closest(OUT), into = b && e.target.closest(IN);
    if (out && out.getAttribute('aria-pressed') !== 'true') begin(b, idOf(out), outOf(out));
    else if (into && join?.board === b) finish(into);
    // The reader pans or zooms to where the wire goes.
    else if (join && !kit.dragged && (join.board !== b || b.view.contains(e.target))) stop();
  });

  const ARROWS = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] };
  document.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229 || e.ctrlKey || e.metaKey || e.altKey) return;
    const b = boardOf(e.target), by = ARROWS[e.key], grip = b && e.target.closest(GRIP);
    if (e.key === 'Escape') {
      // One that went with its board is not there to end.
      const ends = [join, kit.drag?.last && kit.drag].some((it) => it?.board.root.isConnected);
      kit.drop();
      stop();
      if (!ends) return;
    } else {
      if (!by || !grip) return;
      const id = idOf(grip), node = grip.closest(NODE), from = place(b, id), [x, y] = snap(from.map((v, i) => v + by[i] * (e.shiftKey ? FAR : STEP)));
      if (kit.keys?.board !== b || kit.keys.id !== id) kit.keys = { board: b, id, from };
      b.held.set(id, [x, y]);
      draw(b);
      node.scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: 'instant' });
      // The scroll event is a frame late for an update that comes first.
      b.at = kit.atOf(b);
      say(b, 'at', { node: nameOf(b, id), x, y });
    }
    e.stopPropagation();
    e.preventDefault();
  }, true);
  // Keys that repeat are one move, sent when the key comes up or the reader leaves.
  const rest = () => {
    if (!kit.keys) return;
    const { board: b, id, from } = kit.keys, at = b.held.get(id);
    kit.keys = null;
    if (at && String(at) !== String(from)) sendMove(b, id);
    else kit.letGo(b, id);
  };
  document.addEventListener('keyup', (e) => { if (ARROWS[e.key]) rest(); });
  // An update that replaces the title takes the focus too, and gives it back.
  document.addEventListener('focusout', ({ target }) => queueMicrotask(() => { if (target.isConnected) rest(); }));
  window.addEventListener('blur', rest);
})();
