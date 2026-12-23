// canvas-board-edit: lets the reader move the nodes of a board and draw wires,
// and sends each change through the RPC of its form. Loaded by the kernel on
// [data-fui-board-edit].
(() => {
  'use strict';
  const NAME = 'canvas-board-edit';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;
  // The kernel does not see the forms of a board, which are in a template.
  if (!document.__fuiStaticDispatch) NS.loadModule('rpc').catch(() => {});

  const kit = NS._board, { boardOf, say, draw, endOf, spot } = kit;
  const NODE = '[data-fui-board-node]', GRIP = '[data-fui-board-grip]', OUT = 'button[data-fui-board-out]', IN = 'button[data-fui-board-in]';
  const SNAP = 10, STEP = 20, FAR = 100, LIMIT = 8000;
  // The node under the pointer or moved by keys that are still down, and the
  // wire that waits for its other end.
  let hand = null, keys = null, join = null;

  const snap = (at) => at.map((v) => kit.hold(Math.round(v / SNAP) * SNAP, -LIMIT, LIMIT));
  const idOf = (el) => el.closest(NODE).getAttribute('data-fui-board-node');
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

  // One request at a time and in order: an answer can be a new board, whose
  // forms send the next.
  function send(b, kind, values) {
    b.queue = b.queue.filter((old, i) => !i && b.out || old.kind !== 'move' || old.values.node !== values.node);
    b.queue.push({ kind, values });
    next(b);
  }
  function next(b) {
    if (b.out || !b.queue.length) return;
    const item = b.queue[0], form = b.root.querySelector(':scope > template').content.querySelector('[data-fui-board-send="' + CSS.escape(item.kind) + '"]');
    if (!form) return done(b, item);
    // The form of a refused request stays until now: its error is shown by it.
    b.copy?.remove();
    const copy = b.out = b.copy = document.importNode(form, true);
    for (const input of copy.querySelectorAll('input')) input.value = item.values[input.name];
    copy.addEventListener('gofastr:formresult', ({ detail }) => { item.ok = detail.ok; });
    // rpc.js holds the form busy until the whole answer is on the page.
    new MutationObserver(() => copy.hasAttribute('aria-busy') || done(b, item)).observe(copy, { attributeFilter: ['aria-busy'] });
    (b.root.closest('[data-cui-widget]') || document.body).append(copy);
    HTMLFormElement.prototype.requestSubmit.call(copy);
    // An answer finds its form gone, and does nothing to the page that is here now.
    if (!b.root.isConnected) copy.remove();
  }
  function done(b, item) {
    if (b.queue[0] !== item) return;
    b.queue.shift();
    b.out = null;
    settle(b, item);
    draw(b);
    next(b);
  }
  // settle lets go of the place a move is held at: the server has it now, says
  // another in the board it answered with (fresh), or refused it.
  function settle(b, item, fresh) {
    const { node, x, y } = item.values, n = b.nodes.get(node);
    if (item.settled) return;
    item.settled = true;
    if (item.kind !== 'move') return;
    if (item.ok && n && !fresh) n.at = [x, y];
    letGo(b, node);
  }
  function letGo(b, node) {
    const moves = keys?.board === b && keys.id === node || b.queue.some((item) => !item.settled && item.values.node === node);
    if (!moves) b.held.delete(node);
  }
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
    join = { board: b, values: { from, out } };
    joining(true);
    say(b, 'join', { node: b.nodes.get(from).el.getAttribute('aria-label') });
  }
  function stop() {
    if (!join) return false;
    const { board: b } = join;
    joining(false);
    join = null;
    draw(b);
    return true;
  }
  function finish(port) {
    const { board: b, values } = join;
    stop();
    send(b, 'connect', { ...values, to: idOf(port), in: inOf(port) });
    draw(b);
  }
  // target is the port under the pointer, or the only one of the node there.
  function target(b, e) {
    const el = document.elementFromPoint(e.clientX, e.clientY);
    if (!b.root.contains(el)) return null;
    const ports = el.closest(NODE)?.querySelectorAll(IN);
    return el.closest(IN) || (ports?.length === 1 ? ports[0] : null);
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
    // The board that answers a move has it: what it says is newer.
    if (b.queue[0]?.ok) settle(b, b.queue[0], true);
    for (const id of b.held.keys()) if (!b.nodes.has(id)) b.held.delete(id);
    if (join?.board !== b) return;
    if (b.nodes.has(join.values.from)) joining(true);
    else join = null;
  });

  document.addEventListener('click', (e) => {
    const b = boardOf(e.target), out = b && e.target.closest(OUT), into = b && e.target.closest(IN);
    if (out && out.getAttribute('aria-pressed') !== 'true') begin(b, idOf(out), outOf(out));
    else if (into && join?.board === b) finish(into);
    else stop();
  });

  const ARROWS = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] };
  document.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229 || e.ctrlKey || e.metaKey || e.altKey) return;
    const b = boardOf(e.target), by = ARROWS[e.key], grip = b && e.target.closest(GRIP);
    if (e.key === 'Escape') {
      const dropped = kit.drop();
      if (!stop() && !dropped) return;
    } else {
      if (!by || !grip) return;
      const id = idOf(grip), node = grip.closest(NODE), from = place(b, id), [x, y] = snap(from.map((v, i) => v + by[i] * (e.shiftKey ? FAR : STEP)));
      if (keys?.board !== b || keys.id !== id) keys = { board: b, id, from };
      b.held.set(id, [x, y]);
      draw(b);
      node.scrollIntoView({ block: 'nearest', inline: 'nearest', behavior: 'instant' });
      say(b, 'at', { node: node.getAttribute('aria-label'), x, y });
    }
    e.stopPropagation();
    e.preventDefault();
  }, true);
  // Keys that repeat are one move, sent when the key comes up or the reader leaves.
  const rest = () => {
    if (!keys) return;
    const { board: b, id, from } = keys, at = b.held.get(id);
    keys = null;
    if (at && String(at) !== String(from)) sendMove(b, id);
    else letGo(b, id);
  };
  document.addEventListener('keyup', (e) => { if (ARROWS[e.key]) rest(); });
  // An update that replaces the title takes the focus too, and gives it back.
  document.addEventListener('focusout', ({ target }) => queueMicrotask(() => { if (target.isConnected) rest(); }));
  window.addEventListener('blur', rest);
})();
