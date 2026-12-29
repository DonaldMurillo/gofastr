// GoFastr runtime module, transition
//   - the cancelable gofastr:transition event (same naming family as
// Attributes: data-cui-vt, data-cui-vt-kinds, data-cui-vt-when.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  // _entryVT tracks the pick of the entry the DOM shows: every
  // navigation records the pick it landed with on the entry navigated
  let _navPick = '';
  let _entryVT = history.state?.vt || '';
  // The navigation state the entry points record and the navigator's
  // entry binds: _pending holds what pop()/reload() recorded (a
  let _pending = null;
  let _rec = null;
  let _lastId = history.state?.__fui || 0;
  // The id of the entry the last write through _pushURL left the
  // browser on (null: none since the last take). Only a navigation
  let _pushed = null;
  // The vocabulary that gates an answer's pick is the INCOMING page's:
  // its payload root carries data-cui-vt-kinds, and <html> still holds
  // (the gofastr:navigate listener below). Markup that names none (or
  const _vtKinds = (m) => new Set((/data-cui-vt-kinds="([^"]*)"/.exec(m) ||
    [0, document.documentElement.getAttribute('data-cui-vt-kinds') || ''])[1].split(/\s+/));
  const _withPick = (pick, m) => {
    _navPick = (pick && _vtKinds(m).has(pick)) ? pick : '';
  };
  const _recordVT = () => {
    _entryVT = _navPick;
    try {
      history.replaceState({ ...history.state, vt: _navPick }, '', location.href);
    } catch (_) { /* a hostile URL: the state is cosmetic */ }
  };
  // _vtNames mirrors every data-cui-vt cell onto the CSSOM
  // view-transition-name. data-cui-vt-when gates a name on a media
  const _vtNames = () => {
    for (const el of document.querySelectorAll('[data-cui-vt]')) {
      const n = el.getAttribute('data-cui-vt');
      if (!n) continue;
      const c = el.getAttribute('data-cui-vt-when');
      el.style.viewTransitionName = !c || matchMedia(c).matches ? n : '';
    }
  };
  // _pickFor decides this navigation's keyed pick and returns its
  // name ('' when none). pickSrc is the pick's source — the page
  const _pickFor = (pickSrc, pickDecided, markup) => {
    if (!pickDecided) {
      _withPick(pickSrc?.headers ? pickSrc.headers.get('X-Gofastr-Transition') : pickSrc?.vt, markup);
    }
    _recordVT();
    return _navPick;
  };

  NS._navHooks.transition = {
    // Bind the direction and the pick-edge rule to the navigation
    // that is starting (both navigators call this before any await).
    take(epoch) {
      const id = history.state?.__fui || 0;
      let types, decided = false;
      if (_pending) { types = _pending.types; decided = true; _pending = null; }
      else if (_pushed === id) { types = ['forward']; }
      else {
        // A recorded pick was gated by its own page's vocabulary when it
        // was recorded; the document here is the page being left, so it
        types = [id < _lastId ? 'back' : 'forward']; decided = true;
        _navPick = types[0] === 'back' ? _entryVT : (history.state?.vt || '');
        _recordVT();
      }
      _pushed = null;
      _lastId = id;
      _rec = { epoch, types, decided };
    },

    // The pick this navigation landed with (frag/nav.js's cacheScreen
    // reads it at write time, so a replay keeps the edge rule).
    pick: () => _navPick,

    // Seam (frag/nav.js _swapCommit): run one navigation's commit
    // inside a view transition when the browser has one and the user
    // gofastr:transition (cancelable) fires before the transition
    commit(epoch, from, to, apply, pickSrc, markup) {
      if (!NS._navLive(epoch)) return;
      const run = () => {
        if (!NS._navLive(epoch)) return;
        const r = apply();
        _vtNames();
        return r;
      };
      // The direction and the pick-edge rule come from the record the
      // navigation's ENTRY bound to this epoch; a navigation the entry
      const r0 = _rec?.epoch === epoch ? _rec : null;
      const pick = _pickFor(pickSrc, r0?.decided, markup);
      const sVT = document.startViewTransition;
      if (!sVT || matchMedia('(prefers-reduced-motion: reduce)').matches) { run(); return; }
      const t = (r0 ? r0.types : ['forward']).slice();
      if (pick) t.push(pick);
      if (!document.dispatchEvent(new CustomEvent('gofastr:transition', {
        cancelable: true,
        detail: { from, to, types: t.slice() },
      }))) { run(); return; }
      _vtNames(); // the old-state snapshot must see the names
      let vt = null;
      try { vt = sVT.call(document, { update: run, types: t }); }
      catch (_) { run(); return; }
      // A skip before the animation is ready (the next commit, or a
      // click during it) rejects ready: the skip is ours, not an error.
      vt.ready.catch(() => {});
      vt.finished.catch(() => {});
      return vt.updateCallbackDone;
    },
  };

  // A running view transition hit-tests every point to <html>, so a
  // click during the animation reaches no element. Capture-phase,
  let _held = [], _press;
  const _at = (e) => document.elementFromPoint(e.clientX, e.clientY);
  const _hit = (c, press) => {
    let el = _at(c);
    const from = press && _at(press);
    while (from && el && !el.contains(from)) el = el.parentElement;
    return el && el !== document.documentElement ? el : null;
  };
  const _deliverHeld = () => {
    for (const [c, press] of _held.splice(0)) {
      const el = _hit(c, press);
      if (!el) continue;
      // A dispatched MouseEvent carries the real click's modality
      // (detail 1, the pointer shape) and its coordinates; el.click()
      el.dispatchEvent(new MouseEvent('click', {
        bubbles: true, cancelable: true,
        detail: c.detail || 1, clientX: c.clientX, clientY: c.clientY,
        ctrlKey: c.ctrlKey, metaKey: c.metaKey, shiftKey: c.shiftKey, altKey: c.altKey,
        button: c.button, buttons: c.buttons,
      }));
    }
  };
  document.addEventListener('pointerdown', (e) => { _press = document.activeViewTransition && e; }, true);
  document.addEventListener('pointercancel', () => { _press = null; }, true);
  document.addEventListener('click', (e) => {
    const vt = document.activeViewTransition, press = _press;
    _press = null;
    if ((vt || press) && e.target === document.documentElement && (vt || _hit(e, press))) {
      e.preventDefault();
      e.stopImmediatePropagation();
      _held.push([e, press]);
      if (vt) {
        vt.skipTransition();
        vt.finished.finally(_deliverHeld);
        return;
      }
    }
    _deliverHeld();
  }, true);

  // ─── Self-attachment ────────────────────────────────────────────────
  // gofastr:navigate event (both navigators dispatch it) carries the
  const _origPush = NS._pushURL;
  // An embed has no router, and gets none here.
  if (_origPush) NS._pushURL = (...a) => {
    const v = _origPush(...a);
    _pushed = history.state?.__fui;
    return v;
  };
  const _origRefresh = NS.refresh;
  NS.refresh = function (...a) {
    _pending = { types: ['reload'] };
    return _origRefresh.apply(this, a);
  };
  window.addEventListener('gofastr:navigate', (e) => {
    const root = e.detail?.root;
    const c = root?.matches('[data-cui-vt-kinds]')
      ? root : root?.querySelector('[data-cui-vt-kinds]');
    const kinds = c?.getAttribute('data-cui-vt-kinds');
    // setAttribute directly: the attribute is module-owned (the
    // kernel's manifest allowlist carries no word for it).
    if (kinds) document.documentElement.setAttribute('data-cui-vt-kinds', kinds);
  });

  (NS.loadedModules ||= {}).transition = true;
})();
