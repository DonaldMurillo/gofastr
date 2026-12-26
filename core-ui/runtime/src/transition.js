// GoFastr runtime module, transition
//
// The view-transition machinery (spike/layout-motion P11,
// spike/layout-resolve), loaded only by a document that declares a
// transition: a [data-cui-vt] cell or a data-cui-vt-kinds
// vocabulary, at boot or after any apply (the kernel's marker scan
// covers both). Before it loads — and on every page that never
// declares one — the swap applies directly, as before the layout
// work, and the X-Gofastr-Transition header is ignored.
//
//   - the startViewTransition wrapper around every navigation's
//     commit (the seam core's _swapCommit delegates to): the DOM
//     swap plus the scroll writes inside it, so the transition's new
//     snapshot shows the restored position;
//   - the direction types — 'forward' for clicks, navigate() and
//     forward popstates, 'back' for a popstate going back, 'reload'
//     for refresh() — recorded at the entry points through the
//     pop/reload seams and taken by the navigation entry;
//   - the cancelable gofastr:transition event (same naming family as
//     gofastr:beforenavigate) and the prefers-reduced-motion gate;
//   - the click-during-transition re-delivery (a running transition
//     hit-tests every point to <html>);
//   - the CSSOM view-transition-name mirror for every [data-cui-vt]
//     cell, with data-cui-vt-when's media gate (a style attribute is
//     refused by the default CSP; a CSSOM write is not);
//   - the keyed pick: the page answer carries it in
//     X-Gofastr-Transition, validated against the document's declared
//     vocabulary (data-cui-vt-kinds) and added to the commit's types
//     beside the direction; the history record (history.state.vt)
//     and the Back/Forward edge rule (Back mirrors the pick of the
//     entry being LEFT).
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  // _entryVT tracks the pick of the entry the DOM shows: every
  // navigation records the pick it landed with on the entry navigated
  // to (history.state.vt), a Back popstate uses the ENTRY BEING LEFT
  // (the mirrored edge), a Forward popstate the destination entry's,
  // and a whole-document load the default.
  let _navPick = '';
  let _entryVT = (history.state && history.state.vt) || '';
  // The navigation state the entry points record and the navigator's
  // entry binds: _pending holds what pop()/reload() recorded (a
  // direction and, for pop, the pick-edge rule), _rec is the same
  // state bound to a navigation's EPOCH by take(epoch) — the plain
  // navigator and the envelope navigator call it before any await, so
  // a superseded navigation can neither lose its record nor leak it
  // into a later click, and commit() reads it back by epoch with no
  // threading through either navigator. _pickSticky carries the
  // decided flag across one retry leg (envelope's retry seam): the
  // pick-edge rule must survive a redirect, the direction must not.
  let _pending = null;
  let _rec = null;
  let _lastId = history.state?.__fui || 0;
  // The id of the entry the last write through _pushURL left the
  // browser on (null: none since the last take). Only a navigation
  // that takes on that entry is click-shaped: a URL-only write
  // (replaceURL, an RPC's push-state, a deep link) followed by Back or
  // Forward must not make that traversal an undecided forward.
  let _pushed = null;
  // The vocabulary that gates an answer's pick is the INCOMING page's:
  // its payload root carries data-cui-vt-kinds, and <html> still holds
  // the outgoing page's copy until the commit's update callback runs
  // (the gofastr:navigate listener below). Markup that names none (or
  // none passed: exec reads it as the string "undefined") falls back to
  // the document's.
  const _vtKinds = (m) => new Set((/data-cui-vt-kinds="([^"]*)"/.exec(m) ||
    [0, document.documentElement.getAttribute('data-cui-vt-kinds') || ''])[1].split(/\s+/));
  const _withPick = (pick, m) => {
    _navPick = (pick && _vtKinds(m).has(pick)) ? pick : '';
  };
  const _recordVT = () => {
    _entryVT = _navPick;
    try {
      history.replaceState(Object.assign({}, history.state, { vt: _navPick }), '', location.href);
    } catch (_) { /* a hostile URL: the state is cosmetic */ }
  };
  // _vtNames mirrors every data-cui-vt cell onto the CSSOM
  // view-transition-name. data-cui-vt-when gates a name on a media
  // condition (Transition.Narrow, the master-detail collapse): below
  // the breakpoint the REGION carries the name and the placed cell
  // must not — two live names of one spelling make the browser skip
  // the whole transition. A failing condition CLEARS any earlier
  // mirror, so a resize across the breakpoint moves the name instead
  // of duplicating it.
  const _vtNames = () => {
    for (const el of document.querySelectorAll('[data-cui-vt]')) {
      const n = el.getAttribute('data-cui-vt');
      if (!n) continue;
      const c = el.getAttribute('data-cui-vt-when');
      const on = !c || (window.matchMedia && matchMedia(c).matches);
      try { el.style.viewTransitionName = on ? n : ''; } catch (_) { /* invalid name: nothing to mirror */ }
    }
  };
  // _pickFor decides this navigation's keyed pick and returns its
  // name ('' when none). pickSrc is the pick's source — the page
  // answer (X-Gofastr-Transition) or a replayed entry (its recorded
  // pick); pickDecided means the popstate's edge rule already settled
  // it and the answer must not override it; markup is the incoming
  // page, whose vocabulary gates the pick. Records the pick on the
  // entry it lands with.
  const _pickFor = (pickSrc, pickDecided, markup) => {
    if (!pickDecided) {
      _withPick(pickSrc?.headers ? pickSrc.headers.get('X-Gofastr-Transition') : pickSrc?.vt, markup);
    }
    _recordVT();
    return _navPick;
  };
  let _activeVT = null;
  const _vtReduced = () => !!(window.matchMedia && window.matchMedia('(prefers-reduced-motion: reduce)').matches);

  NS._navHooks.transition = {
    // Bind the direction and the pick-edge rule to the navigation
    // that is starting (both navigators call this before any await).
    // The direction comes from the history entry ids — core's entries
    // are monotonic, so a smaller id landing is a Back move — and the
    // pushURL wrap below tells a click (or any programmatic push) from
    // a history move: a push preceded this take, so it is an
    // undecided forward whose answer may pick; no push means a
    // popstate, whose edge rule decides NOW (Back mirrors the pick
    // recorded on the entry being LEFT, Forward uses the destination
    // entry's) because the fetch's own header would name the
    // destination's answer, exactly wrong for a Back edge. The
    // refresh() wrap records the reload direction through _pending.
    take(epoch) {
      const id = history.state?.__fui || 0;
      let types, decided = false;
      if (_pending) { types = _pending.types; decided = true; _pending = null; }
      else if (_pushed === id) { types = ['forward']; }
      else {
        // A recorded pick was gated by its own page's vocabulary when it
        // was recorded; the document here is the page being left, so it
        // is not re-gated.
        types = [id < _lastId ? 'back' : 'forward']; decided = true;
        _navPick = types[0] === 'back' ? _entryVT : ((history.state && history.state.vt) || '');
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
    // did not ask to reduce motion — the DOM swap plus the scroll
    // writes inside it, so the transition's new snapshot shows the
    // restored position.
    //
    // gofastr:transition (cancelable) fires before the transition
    // starts: preventDefault claims the swap — the runtime still
    // commits it synchronously with NO transition, the handler is
    // expected to run its own. One transition at a time: a navigation
    // committing while another animates skips the old one;
    // skipTransition still RUNS a pending update callback, so the
    // older navigation's DOM change is never lost — only its
    // animation drops.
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
      // never armed (the module loaded mid-flight) takes the forward
      // default.
      const r0 = _rec && _rec.epoch === epoch ? _rec : null;
      const pick = _pickFor(pickSrc, !!(r0 && r0.decided), markup);
      const sVT = document.startViewTransition;
      if (!sVT || _vtReduced()) { run(); return; }
      const t = (r0 ? r0.types : ['forward']).slice();
      if (pick) t.push(pick);
      if (!document.dispatchEvent(new CustomEvent('gofastr:transition', {
        cancelable: true,
        detail: { from, to, types: t.slice() },
      }))) { run(); return; }
      if (_activeVT) { try { _activeVT.skipTransition(); } catch (_) {} }
      _vtNames(); // the old-state snapshot must see the names
      let vt = null;
      try { vt = sVT.call(document, { update: run, types: t }); }
      catch (_) { run(); return; }
      _activeVT = vt;
      // A skip before the animation is ready (the next commit, or a
      // click during it) rejects ready: the skip is ours, not an error.
      vt.ready.catch(() => {});
      vt.finished.catch(() => {}).finally(() => { if (_activeVT === vt) _activeVT = null; });
      return vt.updateCallbackDone;
    },
  };

  // A running view transition hit-tests every point to <html>, so a
  // click during the animation reaches no element. Capture-phase,
  // before the navigation handler: skip the running transition, then
  // deliver the click to the element under the pointer once the
  // transition has finished. Clicks stay in the order they were made:
  // a click that reaches an element while earlier ones still wait is
  // preceded by them, so an older click never lands after a newer one.
  // A press on <html> released after the transition ended clicks <html>
  // too: it is delivered when both ends are on one element, so a drag
  // clicks nothing.
  let _held = [];
  let _press;
  const _at = (e) => document.elementFromPoint(e.clientX, e.clientY);
  document.addEventListener('pointerdown', (e) => {
    _press = document.activeViewTransition && e.target === document.documentElement && e;
  }, true);
  const _deliverHeld = () => {
    for (const c of _held.splice(0)) {
      const el = _at(c);
      if (!el || el === document.documentElement) continue;
      // A dispatched MouseEvent carries the real click's modality
      // (detail 1, the pointer shape) and its coordinates; el.click()
      // would synthesize detail 0, the keyboard shape, and paint the
      // focus ring (frag/nav.js keys _navRing off e.detail alone).
      try {
        el.dispatchEvent(new MouseEvent('click', {
          bubbles: true, cancelable: true,
          detail: c.detail || 1, clientX: c.clientX, clientY: c.clientY,
        }));
      } catch (_) { /* a detached element between the checks */ }
    }
  };
  document.addEventListener('click', (e) => {
    const vt = document.activeViewTransition;
    if (e.target !== document.documentElement || !(vt || _press && _at(_press) === _at(e))) return _deliverHeld();
    e.preventDefault();
    e.stopImmediatePropagation();
    _held.push(e);
    if (!vt) return _deliverHeld();
    vt.skipTransition();
    vt.finished.finally(_deliverHeld);
  }, true);

  // ─── Self-attachment ────────────────────────────────────────────────
  //
  // The entry-point signals this module once received as core seam
  // calls, self-attached where the signal is public: a _pushURL wrap
  // marks a navigation that takes on the entry it wrote as click-shaped
  // (an undecided forward),
  // a refresh() wrap records the reload direction, and the
  // gofastr:navigate event (both navigators dispatch it) carries the
  // swapped payload for the keyed-transition vocabulary. The direction
  // itself folds into take: entry ids are monotonic, so the id the
  // take reads off history.state names the move — no popstate seam.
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
    const root = e.detail && e.detail.root;
    const c = root && (root.matches('[data-cui-vt-kinds]')
      ? root : root.querySelector('[data-cui-vt-kinds]'));
    const kinds = c && c.getAttribute('data-cui-vt-kinds');
    // setAttribute directly: the attribute is module-owned (the
    // kernel's manifest allowlist carries no word for it).
    if (kinds) document.documentElement.setAttribute('data-cui-vt-kinds', kinds);
  });

  (NS.loadedModules ||= {}).transition = true;
})();
