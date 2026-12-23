// canvas-board: puts the nodes that framework/experimental/canvas/board rendered
// where they belong, tells canvas.js where the wires go, and keeps the reader's
// zoom and place. Loaded by the kernel on [data-fui-board].
(() => {
  'use strict';
  const NAME = 'canvas-board';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const SEL = '[data-fui-board]', NODE = '[data-fui-board-node]';
  // LEAST is the smallest zoom a board opens at: its controls stay 24 pixels.
  const ROOM = 40, LEAST = 0.75;
  // The boards of this page by id, and by address and id the zoom and the scroll
  // of the ones that left. An update keeps all of a board. Another page, also one
  // of the same path, gets what its board had last time. So does an intercepted pane
  // with each content it shows, and another widget: the board there can be that of
  // another record, which must not get the changes that still wait.
  const boards = new Map(), seen = new Map();
  const leave = ({ kept, zoom, low, at, least, home }) => Object.assign(kept, { zoom, low, at, least, home });
  const tidy = () => boards.forEach((b, id) => {
    if (b.root.isConnected) return;
    leave(b);
    boards.delete(id);
  });

  const hold = (v, low, high) => Math.min(high, Math.max(low, v));
  const boardOf = (el) => {
    const root = el?.closest?.(SEL);
    return root && [...boards.values()].find((b) => b.root === root);
  };
  const hooks = [];
  // The other files work with these. drag is what the pointer is doing; edit.js
  // replaces place, which is where a node is, and loose, the wire no node has
  // yet.
  const kit = NS._board = {
    boardOf, hold, draw, atOf, portOf, endOf, curve, bring, fit, drag: null,
    place: (b, id) => b.nodes.get(id).at, loose: () => null,
    // each runs hook for every board, also each time an update replaces one:
    // was then has the root and the nodes before it.
    each: (hook) => { hooks.push(hook); boards.forEach((b) => hook(b)); },
  };

  // measure reads how large each node is and where its ports are on it.
  function measure(b) {
    b.ports = new Map();
    for (const [id, node] of b.nodes) {
      const { el } = node, at = el.getBoundingClientRect(), scale = at.width / el.offsetWidth || 1;
      node.size = [el.offsetWidth, el.offsetHeight];
      for (const side of ['in', 'out']) {
        for (const port of el.querySelectorAll('[data-fui-board-' + side + ']')) {
          const r = port.firstElementChild.getBoundingClientRect();
          b.ports.set(JSON.stringify([id, side, port.getAttribute('data-fui-board-' + side)]),
            [(r.left + r.width / 2 - at.left) / scale, (r.top + r.height / 2 - at.top) / scale]);
        }
      }
    }
  }
  function portOf(b, id, side, port) { return b.ports.get(JSON.stringify([id, side, port])); }
  function endOf(b, id, side, port) {
    const [x, y] = b.shown.get(id), [dx, dy] = portOf(b, id, side, port) || [NaN, NaN];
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
  // world holds every node and what the reader sees, so it can scroll there. A
  // board that left the page has no size, and keeps its place.
  function draw(b, at = atOf(b)) {
    const { zoom, view, world } = b;
    if (!view.isConnected) return;
    b.nodes.forEach(({ el }, id) => {
      const place = between(b, id, kit.place(b, id));
      b.shown.set(id, place);
      [el.style.left, el.style.top] = place.map((v) => v + 'px');
    });
    let [low, high] = reach(b, (b, id) => b.shown.get(id));
    low = low.map((v, i) => Math.min(v - ROOM, -at[i] / zoom));
    high = high.map((v, i) => Math.max(v + ROOM, (roomOf(b)[i] - at[i]) / zoom));
    const [x, y] = low.map((v) => -v * zoom + 'px'), [w, h] = high.map((v, i) => v - low[i]);
    Object.assign(b, { low, at });
    world.style.width = w * zoom + 'px';
    world.style.height = h * zoom + 'px';
    world.style.backgroundPosition = x + ' ' + y;
    // Dots closer than 8 pixels are a grey area that hides the wires.
    const gap = 20 * zoom * 2 ** Math.max(0, Math.ceil(Math.log2(0.4 / zoom))) + 'px';
    world.style.backgroundSize = gap + ' ' + gap;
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
  // fit shows every node that has room at the zoom least, and home is what it
  // did: a reader who changed nothing since then gets the same in a view of
  // another size, such as one that was in a closed tab.
  function fit(b, least = b.least) {
    if (!b.nodes.size) return draw(b, b.at);
    const [low, high] = reach(b, kit.place), room = roomOf(b);
    const { left, top } = b.view.getBoundingClientRect(), long = high.map((v, i) => v - low[i]);
    const zoom = hold(Math.min(...long.map((v, i) => (room[i] - 40) / v)), least, 1);
    const [x, y] = long.map((v, i) => Math.max(20, (room[i] - v * zoom) / 2));
    bring(b, zoom, low, left + x, top + y);
    Object.assign(b, { least, home: [...b.at, ...room] });
  }
  const roomOf = ({ view }) => [view.clientWidth, view.clientHeight];
  const touched = ({ at, home }) => at.some((v, i) => Math.abs(v - home[i]) > 1);
  const watch = (b) => new ResizeObserver(() => {
    // Off the page it has no size, and would come back at another zoom.
    if (!b.view.isConnected) return;
    measure(b);
    if (b.home && !touched(b) && roomOf(b).some((v, i) => v !== b.home[i + 2])) fit(b);
    else draw(b, b.at);
  });

  // Not in mount, where it would hold on to the board before this one.
  const follow = (b, view) => view.addEventListener('scroll', () => { if (view.isConnected) b.at = atOf(b); }, { passive: true });

  function mount(root) {
    const old = boards.get(root.id), page = NS._navShown;
    if (old?.root === root) return;
    const pane = root.closest('[data-cui-widget]') ?? NS._paneOf?.(root);
    const key = (NS._navBase ?? location.pathname + location.search) + '\n' + root.id;
    const was = old?.page === page && old.pane === pane && { root: old.root, nodes: old.nodes };
    if (old && !was) leave(old);
    const { zoom = 1, low = [0, 0], at = [20, 20], least = LEAST, home } = seen.get(key) || {};
    const b = was ? old : { zoom, low, at, least, home, page, pane, kept: {}, held: new Map(), queue: [], shown: new Map() };
    const from = b.shown, [view] = root.children, [world] = view.children, [drawing, layer] = world.children;
    const { wires, say: words } = JSON.parse(root.getAttribute('data-fui-board'));
    old?.sizes.disconnect();
    Object.assign(b, { root, view, world, layer, wires, say: words, canvas: drawing.querySelector('canvas'), nodes: new Map(), shown: new Map(), glide: null, sizes: watch(b) });
    for (const el of layer.querySelectorAll(NODE)) {
      b.nodes.set(el.getAttribute('data-fui-board-node'), { el, at: el.getAttribute('data-fui-board-at').split(' ').map(Number) });
      b.sizes.observe(el);
    }
    b.sizes.observe(view);
    b.middles = new Map([...layer.querySelectorAll('[data-fui-board-middle]')].map((el) => [el.getAttribute('data-fui-board-middle'), el]));
    boards.set(root.id, b);
    seen.delete(key);
    seen.set(key, b.kept);
    if (seen.size > 20) seen.delete(seen.keys().next().value);
    // Later: one update can replace several boards, and they mount in turn.
    setTimeout(tidy);
    NS._moduleScanners.canvas(root);
    follow(b, view);
    measure(b);
    hooks.forEach((hook) => hook(b, was));
    layer.dir = getComputedStyle(root).direction;
    const ids = [...b.nodes.keys()];
    if (!b.home || was && !touched(b) && ids.some((id) => !was.nodes.has(id))) return fit(b);
    if (ids.some((id) => from.has(id) && String(from.get(id)) !== String(kit.place(b, id))) && !matchMedia('(prefers-reduced-motion: reduce)').matches) glide(b, from);
    draw(b, b.at);
  }
  // A board in the layout outlives the page.
  window.addEventListener('gofastr:navigate', () => {
    tidy();
    boards.forEach((b) => { b.page = NS._navShown; });
  });

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    if (scope.matches && scope.matches(SEL)) mount(scope);
    for (const el of scope.querySelectorAll(SEL)) mount(el);
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
