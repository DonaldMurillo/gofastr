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
  // dialog that is inside it, since the rest of the page is inert. In an
  // intercepted pane too, whose address the forms write from there.
  const parentOf = kit.parentOf = (b) => {
    const dialog = b.root.closest('dialog,[data-cui-widget],[data-cui-intercept-as]');
    return dialog?.isConnected ? dialog : document.body;
  };
  const lines = new Map();
  // The control that had the focus last, unless the reader left it for nothing.
  let focus = null;
  const place = (b) => {
    const line = lines.get(b);
    if (line.parentNode !== parentOf(b)) parentOf(b).append(line);
  };
  kit.say = (b, key, vars) => {
    const line = lines.get(b);
    if (line) line.textContent = NS.say('', b.say[key], vars);
  };
  // drop lets go of what left the page.
  const drop = () => {
    if (!focus?.target.isConnected) focus = null;
    lines.forEach((line, b) => {
      if (b.root.isConnected) return;
      line.remove();
      b.copy?.remove();
      lines.delete(b);
    });
  };
  window.addEventListener('gofastr:navigate', drop);

  // The control that had the focus, by what it is on the board. Several can
  // have one name, and then their order tells. A control beside the board, which
  // the update replaced too, is found by its id, or a menu by that of its list.
  const KINDS = ['data-fui-board-grip', 'data-fui-board-out', 'data-fui-board-in', 'id', 'name'], NODE = '[data-fui-board-node]';
  const isBox = (el) => /^(checkbox|radio)$/.test(el.type);
  document.addEventListener('focusin', ({ target }) => {
    const b = boardOf(target);
    focus = { b, target, kind: KINDS.find((name) => target.hasAttribute(name)), id: target.closest(NODE)?.getAttribute('data-fui-board-node') };
    // A dialog can take in a board that is on the page.
    if (b) place(b);
  });
  // The reader left it for nothing; an update takes it off the page instead.
  document.addEventListener('focusout', ({ target }) => queueMicrotask(() => {
    if (target.isConnected && document.activeElement === document.body) focus = null;
  }));
  function same(b) {
    const { target, kind, id } = focus;
    const alike = (el) => [...el?.querySelectorAll('[' + CSS.escape(kind) + ']') || []]
      .filter((el) => el.getAttribute(kind) === target.getAttribute(kind) && (!isBox(el) || el.value === target.value));
    const old = alike(target.closest(id ? NODE : '[data-fui-board]')), now = alike(id ? b.nodes.get(id)?.el : b.root);
    return kind && old.length === now.length && now[old.indexOf(target)];
  }
  function refocus(b) {
    if (!focus || document.activeElement !== document.body) return;
    const { target } = focus;
    if (!focus.b) {
      const its = ['id', 'aria-controls'].find((name) => target.getAttribute(name));
      if (its) document.querySelector('[' + CSS.escape(its) + '="' + CSS.escape(target.getAttribute(its)) + '"]')?.focus({ preventScroll: true });
      return;
    }
    if (focus.b !== b) return;
    const to = same(b);
    (to || b.view).focus({ preventScroll: true });
    if (to && target.selectionStart != null) to.setSelectionRange?.(target.selectionStart, target.selectionEnd);
  }

  // has is what a control holds, and first what the server put in it.
  const controls = (el) => [...el?.querySelectorAll('input[name],select[name],textarea[name]') || []];
  const picks = (el, on) => JSON.stringify([...el.options].filter(on).map((one) => one.value).sort());
  // A file field tells its files by more than their names, which are its value.
  const files = (el) => JSON.stringify([...el.files].map((one) => [one.name, one.size, one.lastModified]));
  // Radio buttons of one name are one control: what counts is which one is on, or
  // null for none.
  const chosen = (el, how) => [...(el.form || el.getRootNode()).querySelectorAll('[type=radio]')].find((one) => one.name === el.name && one.form === el.form && one[how])?.value ?? null;
  const has = (el) => el.options ? picks(el, (one) => one.selected) : el.type === 'radio' ? chosen(el, 'checked') : isBox(el) ? el.checked : el.type === 'file' ? files(el) : el.value;
  function sent(el) {
    if (el.type === 'radio') return chosen(el, 'defaultChecked');
    if (!el.options) return isBox(el) ? el.defaultChecked : el.defaultValue;
    const all = [...el.options], one = el.multiple || all.find((one) => one.defaultSelected) || all.find((one) => !one.disabled);
    return picks(el, el.multiple ? (one) => one.defaultSelected : (it) => it === one);
  }
  // idle runs then when the request of el has its whole answer on the page, also
  // when an update took el away meanwhile.
  const idle = kit.idle = (el, then) => new MutationObserver((_, watch) => {
    if (el.hasAttribute('aria-busy')) return;
    watch.disconnect();
    then();
  }).observe(el, { attributeFilter: ['aria-busy'] });
  // A script sets a hidden field's value where the server's was, so that is read
  // when the board comes. asked is the last request that went out with a control,
  // what that held (now), and what it held in the last few before that (old): by is
  // who sent it, until the board that answers it is there, and ok says
  // that the server took it; on has the controls that an update put its text in
  // meanwhile, with what they held then: a shorter range can not hold it all.
  // rpc.js drops a request when another sets its signal.
  // It marks what sends one with a class, or it is a plain form; an app can say
  // aria-busy of something else.
  const first = new WeakMap(), asked = new WeakMap(), last = new Map();
  new MutationObserver((all) => all.forEach(({ target }) => {
    if (!target.matches('.cui-loading[aria-busy],form[aria-busy]:not([data-cui-rpc])')) return;
    const signal = target.getAttribute('data-cui-rpc-signal'), box = target.form || target, ask = { by: target, box, on: [] };
    if (last.has(signal)) last.get(signal).dropped = true;
    if (signal) last.set(signal, ask);
    for (const el of [target, box, ...controls(box)]) {
      const was = asked.get(el);
      asked.set(el, { ask, now: has(el), old: [...was?.old || [], was?.now].slice(-9) });
    }
    idle(target, () => {
      if (last.get(signal) === ask) last.delete(signal);
      // rpc.js says that the server took it only of fields that are still there.
      if (!ask.ok) tell(ask.on.filter(([el, held]) => asked.get(el).ask === ask && has(el) === held).map(([el]) => el));
      ask.by = ask.box = null;
      ask.on = [];
    });
    kit.asked?.(target);
  })).observe(document, { subtree: true, attributeFilter: ['aria-busy'] });
  document.addEventListener('gofastr:formresult', ({ target, detail }) => {
    const went = asked.get(target);
    if (went) went.ask.ok = detail.ok;
  });

  // tell says of controls that they changed, as if it were typed again: a form that
  // saves as the reader types starts over, and one that asks before they leave
  // knows.
  const tell = (all) => all.forEach((el) => ['input', 'change'].forEach((its) => el.dispatchEvent(new Event(its, { bubbles: true }))));

  // refill puts what the reader changed in a control into the new one, and says
  // whether the server has yet to hear of it. The server has the last word: a
  // control it now sends with another value keeps that, and so does one whose own
  // answer this is, unless the reader changed it since. That answer comes in the
  // task that ends the request, or after a form around the board, which stays, said
  // that the server took it. While a request is out, a value the reader sent before
  // it is not the server's own.
  function refill(from, to) {
    const now = has(from), was = first.get(from), next = first.get(to), went = asked.get(from);
    const own = went?.ask.by && (went.ask.ok && went.ask.box.isConnected || !went.ask.by.hasAttribute('aria-busy'));
    const mine = [was, went?.now, ...(went?.ask.by ? went.old : [])];
    if (from.type === 'radio' && !from.checked) return false;
    if (now === has(to) || (own ? now === went.now : !mine.includes(next))) return false;
    if (from.type === 'file') to.files = from.files;
    else if (from.options) {
      const on = new Set([...from.selectedOptions].map((one) => one.value));
      // What the reader chose can be no choice any more.
      if ([...on].some((value) => ![...to.options].some((one) => one.value === value))) return false;
      for (const one of to.options) one.selected = on.has(one.value);
    } else if (isBox(from)) to.checked = from.checked;
    else to.value = from.value;
    // A closed list shows what was picked, and goes back to its default.
    if (from.ariaExpanded === 'false') to.defaultValue = to.value;
    if (went) asked.set(to, went);
    if (from.role === 'combobox') return false;
    if (went?.now !== now || went.ask.dropped) return true;
    // Its form has to ask before the reader leaves when nothing says that the
    // server took it, now or when the request ends. One that saves as the reader
    // types would send it again.
    if (to.closest('[data-cui-rpc-trigger]')) return false;
    if (went.ask.by) went.ask.on = [...went.ask.on.filter(([el]) => el.isConnected), [to, has(to)]];
    return !went.ask.by && !went.ask.ok;
  }

  kit.each((b, was) => {
    setTimeout(drop);
    if (!lines.has(b)) lines.set(b, Object.assign(document.createElement('p'), { className: 'fui-visually-hidden', role: 'status' }));
    place(b);
    const back = [], keyOf = (el) => JSON.stringify([el.id, el.name, el.type, isBox(el) && el.value]);
    b.nodes.forEach(({ el }, id) => {
      const left = controls(was?.nodes?.get(id)?.el), here = controls(el);
      for (const to of here) first.set(to, sent(to));
      for (const to of here) {
        // Those that cannot be told apart keep their order, if none came or went.
        const [from, now] = [left, here].map((all) => all.filter((el) => keyOf(el) === keyOf(to)));
        if (from.length === now.length && refill(from[now.indexOf(to)], to)) back.push(to);
      }
    });
    if (was) queueMicrotask(() => {
      tell(back);
      refocus(b);
    });
  });
})();
