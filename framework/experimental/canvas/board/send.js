// canvas-board-send: sends what the reader changed on a board, one change at a
// time, through the RPC of the board's forms. Loaded by the kernel on
// [data-fui-board-edit].
(() => {
  'use strict';
  const NAME = 'canvas-board-send';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;
  // The kernel does not see the forms of a board, which are in a template.
  if (!document.__fuiStaticDispatch) NS.loadModule('rpc').catch(() => {});

  const kit = NS._board, ASKS = 'data-cui-rpc-signal';
  // The controls that Render puts on a board: titles, ports and the zoom buttons.
  const OWN = '[data-fui-board-grip],[data-fui-board-out],[data-fui-board-in],[data-fui-board] > :nth-child(2)';

  // The answer to a change is a whole board, and rpc.js drops a request when
  // another asks for the same signal. So they take turns. going has what a
  // request is out for: a control of the page, or a form of a board, which can be
  // the board of a page before, with its change. waiting has the boards whose
  // turn it is not yet, with the signal it waits for, and shut the controls that
  // are inert meanwhile.
  const going = new Map(), waiting = new Map(), shut = new Set();
  const signalOf = (el) => el.getAttribute(ASKS);
  const the = (signal) => '[' + ASKS + '="' + CSS.escape(signal) + '"]';
  const out = (el) => el.hasAttribute('aria-busy');
  // Who a control is on the next board: its request, its node and its place among
  // the ones there with that request.
  const nameOf = (el) => {
    const node = el.closest('[data-fui-board-node]'), rpc = el.getAttribute('data-cui-rpc');
    return JSON.stringify([rpc, node && [node.getAttribute('data-fui-board-node'), [...node.querySelectorAll('[data-cui-rpc]')].filter((it) => it.getAttribute('data-cui-rpc') === rpc).indexOf(el)]]);
  };

  function turns() {
    shut.forEach((el) => { el.inert = false; });
    shut.clear();
    for (const one of going.keys()) {
      const its = the(signalOf(one));
      if (![...document.querySelectorAll('[data-fui-board-edit] > template')].some((el) => el.content.querySelector(its))) continue;
      // What has the focus keeps it, and the controls around it wait alone. So do
      // those around a board, but not its own, whose changes wait in its queue. A
      // form that asks, or the one an update put in its place, sends its fields
      // again when they change, so they stay.
      const live = (el) => el.contains(one) || el.contains(document.activeElement);
      const again = (el) => el === one || !one.isConnected && nameOf(el) === nameOf(one) && [el, one].every((it) => it.querySelector('[name]'));
      const around = (el) => [...el.querySelectorAll('button,input,select,textarea')].filter((el) => !el.closest(OWN));
      for (const el of [...document.querySelectorAll(its)].flatMap((el) => again(el) ? [] : live(el) || el.querySelector('[data-fui-board]') ? around(el) : el)) {
        if (el.inert || live(el)) continue;
        el.inert = true;
        shut.add(el);
      }
    }
  }
  // over gives the next its turn, first of all the board b whose request it was.
  function over(el, b) {
    going.delete(el);
    turns();
    const all = new Set(b ? [b, ...waiting.keys()] : waiting.keys());
    waiting.clear();
    all.forEach(next);
  }
  // A request that goes out all the same, of a control with the focus or a timer
  // that ran, drops the one of a board. It came after all that the boards have.
  const late = (b) => b.queue.forEach((one) => { one.late = true; });
  kit.asked = (el) => {
    const its = signalOf(el);
    if (!its || going.get(el)) return;
    waiting.forEach((signal, b) => { if (signal === its) late(b); });
    if (going.has(el)) return;
    going.forEach((item, form) => { if (item && signalOf(form) === its) item.drop(); });
    going.set(el, null);
    kit.idle(el, () => over(el));
    turns();
  };
  // One can be on its way before this file is here.
  document.querySelectorAll('.cui-loading[data-cui-rpc-signal][aria-busy]').forEach(kit.asked);
  // The kernel drops a form that still waited for rpc.js when the page changes.
  window.addEventListener('gofastr:navigate', () => [...going].forEach(([el, item]) => {
    if (!item || out(el)) return;
    item.dropped = true;
    item.end();
  }));
  // A control that comes with an update waits too, unless it gets the focus back.
  kit.each(() => queueMicrotask(turns));

  // One request at a time and in order: an answer can be a new board, whose
  // forms send the next.
  kit.send = (b, kind, values, said) => {
    b.queue = b.queue.filter((old, i) => !i && b.out || old.kind !== 'move' || old.values.node !== values.node);
    b.queue.push({ kind, values, said });
    next(b);
  };
  // has says whether a board shows what item asks for.
  const has = (b, { kind, values: { node, x, y, from, out, to, in: into } }) => kind === 'move'
    ? String(b.nodes.get(node)?.at) === String([x, y])
    : b.wires.some((wire) => JSON.stringify(wire) === JSON.stringify([from, out, to, into]));
  function next(b) {
    if (b.out || !b.queue.length) return;
    const item = b.queue[0], lost = b.root.isConnected ? [] : b.queue.filter((one) => one.late);
    // Another request came after these, and the board is no longer on the page.
    // Sent now they could undo what that one did, and no one would see it. The
    // toast stays until it is closed.
    if (lost.length) {
      if (lost.some((one) => !one.ok)) NS._toastOrFallback?.({ variant: 'error', title: NS.say('', b.say.lost, { board: b.view.getAttribute('aria-label') }) });
      lost.forEach((one) => done(b, one));
      return next(b);
    }
    const form = b.root.querySelector(':scope > template').content.querySelector('[data-fui-board-send="' + CSS.escape(item.kind) + '"]');
    // The server can have a change whose answer was dropped.
    if (item.dropped) item.ok = has(b, item);
    if (!form || item.dropped && item.ok) {
      done(b, item);
      return next(b);
    }
    if ([...going.keys()].some((el) => signalOf(el) && signalOf(el) === signalOf(form))) return waiting.set(b, signalOf(form));
    // The form of a refused request stays until now: its error is shown by it.
    b.copy?.remove();
    const copy = b.out = b.copy = document.importNode(form, true);
    b.queue.forEach((one) => { one.late = false; });
    Object.assign(item, { ok: null, dropped: false });
    item.drop = () => {
      item.dropped = true;
      late(b);
    };
    going.set(copy, item);
    for (const input of copy.querySelectorAll('input')) input.value = item.values[input.name];
    const before = NS.getSignal(signalOf(copy));
    const end = item.end = () => {
      b.out = null;
      // rpc.js says this of an answer that broke off after its status. The one
      // before can be of an earlier request.
      const now = NS.getSignal(signalOf(copy));
      if (now !== before && now?.ok === false) item.ok = false;
      if (!item.dropped) done(b, item);
      over(copy, b);
    };
    // A form that was never busy was not sent: rpc.js did not load.
    copy.addEventListener('gofastr:formresult', ({ detail }) => {
      item.ok = detail.ok;
      if (!out(copy)) end();
    });
    kit.idle(copy, end);
    kit.parentOf(b).append(copy);
    turns();
    HTMLFormElement.prototype.requestSubmit.call(copy);
    // A static export has no server, and says so.
    if (document.__fuiStaticDispatch) end();
    // An answer finds its form gone, and does nothing to the page that is here now.
    if (!b.root.isConnected) copy.remove();
  }
  function done(b, item) {
    b.queue = b.queue.filter((one) => one !== item);
    settle(b, item);
    if (item.ok && item.said) kit.say(b, 'joined', item.said);
    kit.draw(b);
  }
  // settle lets go of the place a move is held at: the server has it now, says
  // another in the board it answered with (fresh), or refused it.
  function settle(b, item, fresh) {
    const { node, x, y } = item.values, n = b.nodes.get(node);
    if (item.settled) return;
    item.settled = true;
    if (item.kind !== 'move') return;
    if (item.ok && n && !fresh) n.at = [x, y];
    kit.letGo(b, node);
  }
  kit.letGo = (b, node) => {
    const moves = kit.keys?.board === b && kit.keys.id === node || b.queue.some((item) => !item.settled && item.values.node === node);
    if (!moves) b.held.delete(node);
  };
  // The board that answers a move has it: what it says is newer.
  kit.each((b) => { if (b.queue[0]?.ok) settle(b, b.queue[0], true); });
})();
