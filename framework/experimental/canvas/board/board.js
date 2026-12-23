// canvas-board: puts the nodes that framework/experimental/canvas/board rendered
// where they belong, tells canvas.js where the wires go, and keeps the reader's
// place over an update. Loaded by the kernel on [data-fui-board].
(() => {
  'use strict';
  const NAME = 'canvas-board';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const SEL = '[data-fui-board]', NODE = '[data-fui-board-node]';
  const ROOM = 40;
  // By page and id, what an update of the board must not lose: the zoom, the
  // scroll, where each node is shown and what is still to send.
  const boards = new Map();

  const hold = (v, low, high) => Math.min(high, Math.max(low, v));
  const boardOf = (el) => {
    const root = el?.closest?.(SEL);
    return root && [...boards.values()].find((b) => b.root === root);
  };
  const say = (b, key, vars) => { b.root.querySelector(':scope > [role=status]').textContent = NS.say('', b.say[key], vars); };
  const hooks = [];
  // view.js and edit.js work with these. drag is what the pointer is doing;
  // edit.js replaces place, which is where a node is, and loose, the wire no
  // node has yet.
  const kit = NS._board = {
    boardOf, say, hold, draw, atOf, endOf, curve, bring, fit, drag: null,
    place: (b, id) => b.nodes.get(id).at, loose: () => null,
    // each runs hook for every board, also each time an update replaces one.
    each: (hook) => { hooks.push(hook); boards.forEach(hook); },
  };

  // measure reads how large each node is and where its ports are on it.
  function measure(b) {
    b.ports = new Map();
    for (const [id, node] of b.nodes) {
      const { el } = node, at = el.getBoundingClientRect();
      node.size = [el.offsetWidth, el.offsetHeight];
      for (const side of ['in', 'out']) {
        for (const port of el.querySelectorAll('[data-fui-board-' + side + ']')) {
          const r = port.getBoundingClientRect();
          b.ports.set([id, side, port.getAttribute('data-fui-board-' + side)].join('\n'),
            [(r.left + r.width / 2 - at.left) / b.zoom, (r.top + r.height / 2 - at.top) / b.zoom]);
        }
      }
    }
  }
  function endOf(b, id, side, port) {
    const [x, y] = b.shown.get(id), [dx, dy] = b.ports.get([id, side, port].join('\n')) || [NaN, NaN];
    return [x + dx, y + dy];
  }
  function curve([x0, y0], [x1, y1]) {
    const bend = Math.max(40, Math.abs(x1 - x0) / 2);
    return [x0, y0, x0 + bend, y0, x1 - bend, y1, x1, y1];
  }

  // atOf is where the board's (0, 0) is in the view, in pixels.
  function atOf(b) { return [-b.low[0] * b.zoom - b.view.scrollLeft, -b.low[1] * b.zoom - b.view.scrollTop]; }
  // reach is the least and the most any node covers, each way.
  function reach(b, place) {
    const low = [Infinity, Infinity], high = [-Infinity, -Infinity];
    b.nodes.forEach(({ size }, id) => place(b, id).forEach((v, i) => {
      low[i] = Math.min(low[i], v);
      high[i] = Math.max(high[i], v + size[i]);
    }));
    return [low, high];
  }
  // draw puts everything where it is now, and the board's (0, 0) at at. The
  // world holds every node and what the reader sees, so it can scroll there.
  function draw(b, at = atOf(b)) {
    const { zoom, view, world } = b;
    b.nodes.forEach(({ el }, id) => {
      const place = between(b, id, kit.place(b, id));
      b.shown.set(id, place);
      [el.style.left, el.style.top] = place.map((v) => v + 'px');
    });
    let [low, high] = reach(b, (b, id) => b.shown.get(id));
    low = low.map((v, i) => Math.min(v - ROOM, -at[i] / zoom));
    high = high.map((v, i) => Math.max(v + ROOM, ([view.clientWidth, view.clientHeight][i] - at[i]) / zoom));
    const [x, y] = low.map((v) => -v * zoom + 'px'), [w, h] = high.map((v, i) => v - low[i]);
    Object.assign(b, { low, at });
    world.style.width = w * zoom + 'px';
    world.style.height = h * zoom + 'px';
    world.style.backgroundPosition = x + ' ' + y;
    world.style.backgroundSize = 20 * zoom + 'px ' + 20 * zoom + 'px';
    b.layer.style.transform = 'translate(' + x + ',' + y + ') scale(' + zoom + ')';
    const [left, top] = low.map((v, i) => -v * zoom - at[i]);
    if (Math.abs(left - view.scrollLeft) + Math.abs(top - view.scrollTop) > 1) view.scrollTo({ left, top, behavior: 'instant' });
    drawWires(b, w, h);
  }
  function drawWires(b, w, h) {
    const lines = b.wires.map(([from, out, to, into]) => curve(endOf(b, from, 'out', out), endOf(b, to, 'in', into)));
    lines.forEach((line, i) => {
      const middle = b.middles.get(String(i));
      if (!middle) return;
      middle.style.left = (line[0] + line[6]) / 2 + 'px';
      middle.style.top = (line[1] + line[7]) / 2 + 'px';
    });
    lines.push(kit.loose(b) || Array(8).fill(NaN));
    NS._canvasChange(b.canvas, (scene) => {
      const now = scene.calls.slice(), first = now.length - 5 * lines.length;
      lines.forEach((line, i) => {
        line = line.map((v, i) => v - b.low[i % 2]);
        now[first + 5 * i + 2] = ['moveTo', 'nn', line.slice(0, 2)];
        now[first + 5 * i + 3] = ['bezierCurveTo', 'nnnnnn', line.slice(2)];
      });
      return { w, h, zoom: b.zoom, now };
    });
  }

  // between is where a node is on its way from its last place to at.
  function between(b, id, at) {
    const from = b.glide?.from.get(id);
    if (!from || kit.drag?.id === id) return at;
    const t = b.glide.t, eased = t * t * (3 - 2 * t);
    return at.map((v, i) => from[i] + (v - from[i]) * eased);
  }
  function glide(b, from) {
    const start = performance.now(), root = b.root;
    b.glide = { from, t: 0 };
    const step = (time) => {
      if (b.root !== root || !root.isConnected) return;
      b.glide.t = hold((time - start) / 300, 0, 1);
      if (b.glide.t === 1) b.glide = null;
      draw(b);
      if (b.glide) requestAnimationFrame(step);
    };
    requestAnimationFrame(step);
  }

  // bring zooms and scrolls until the board's (ux, uy) is at (x, y) of the window.
  function bring(b, zoom, [ux, uy], x, y) {
    const r = b.view.getBoundingClientRect();
    b.zoom = zoom;
    draw(b, [x - r.left - ux * zoom, y - r.top - uy * zoom]);
  }
  // fit shows every node, and home is what it did: a reader who changed nothing
  // since then sees every node in a view of another size too, such as one that
  // was in a closed tab.
  function fit(b, least = 0.6) {
    if (!b.nodes.size) return draw(b, b.at);
    const [low, high] = reach(b, kit.place), room = [b.view.clientWidth, b.view.clientHeight];
    const { left, top } = b.view.getBoundingClientRect(), long = high.map((v, i) => v - low[i]);
    const zoom = hold(Math.min(...long.map((v, i) => (room[i] - 40) / v)), least, 1);
    const [x, y] = long.map((v, i) => Math.max(20, (room[i] - v * zoom) / 2));
    bring(b, zoom, low, left + x, top + y);
    b.home = [...b.at, ...room];
  }
  function away(b) {
    const home = b.home || [], now = [...b.at, b.view.clientWidth, b.view.clientHeight];
    return now.some((v, i) => i > 1 && v !== home[i]) && !now.some((v, i) => i < 2 && Math.abs(v - home[i]) > 1);
  }

  const sizes = new ResizeObserver((entries) => {
    for (const b of new Set(entries.map((e) => boardOf(e.target)))) {
      if (!b) continue;
      measure(b);
      if (away(b)) fit(b);
      else draw(b, b.at);
    }
  });

  // The control that had the focus, by what it is on the board: an update puts
  // another one in its place.
  const KINDS = ['data-fui-board-grip', 'data-fui-board-out', 'data-fui-board-in', 'id'], FOCUS = KINDS.map((kind) => '[' + kind + ']').join();
  document.addEventListener('focusin', ({ target }) => {
    const b = boardOf(target), kind = KINDS.find((name) => target.hasAttribute(name));
    boards.forEach((one) => { one.focus = one === b && [target.closest(NODE)?.getAttribute('data-fui-board-node'), kind, kind && target.getAttribute(kind)]; });
  });
  function refocus(b) {
    if (!b.focus || document.activeElement !== document.body) return;
    const [id, kind, value] = b.focus, within = id ? b.nodes.get(id)?.el : b.root;
    const same = kind && [...within?.querySelectorAll(FOCUS) || []].find((el) => el.getAttribute(kind) === value);
    (same || b.view).focus({ preventScroll: true });
  }

  const keyOf = (root) => location.pathname + '\n' + root.id;
  function mount(root) {
    const key = keyOf(root), old = boards.get(key);
    if (old?.root === root) return;
    const b = old || { zoom: 1, held: new Map(), queue: [], shown: new Map(), low: [0, 0], at: [20, 20] };
    const from = b.shown, [view] = root.children, [world] = view.children, [drawing, layer] = world.children;
    const { wires, say: words } = JSON.parse(root.getAttribute('data-fui-board'));
    Object.assign(b, { root, view, world, layer, wires, say: words, canvas: drawing.querySelector('canvas'), nodes: new Map(), shown: new Map(), glide: null });
    for (const el of layer.querySelectorAll(NODE)) {
      b.nodes.set(el.getAttribute('data-fui-board-node'), { el, at: el.getAttribute('data-fui-board-at').split(' ').map(Number) });
      sizes.observe(el);
    }
    b.middles = new Map([...layer.querySelectorAll('[data-fui-board-middle]')].map((el) => [el.getAttribute('data-fui-board-middle'), el]));
    sizes.observe(view);
    boards.set(key, b);
    for (const [of, one] of boards) if (boards.size > 20 && !one.root.isConnected) boards.delete(of);
    NS._moduleScanners.canvas(root);
    view.addEventListener('scroll', () => { if (view.isConnected) b.at = atOf(b); }, { passive: true });
    measure(b);
    hooks.forEach((hook) => hook(b));
    layer.dir = getComputedStyle(root).direction;
    if (!b.home) fit(b);
    else {
      const moved = [...b.nodes.keys()].some((id) => from.has(id) && String(from.get(id)) !== String(kit.place(b, id)));
      if (moved && !matchMedia('(prefers-reduced-motion: reduce)').matches) glide(b, from);
      draw(b, b.at);
    }
    refocus(b);
  }
  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    if (scope.matches && scope.matches(SEL)) mount(scope);
    for (const el of scope.querySelectorAll(SEL)) mount(el);
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
