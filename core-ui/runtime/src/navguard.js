// GoFastr runtime module, navigation guards
// A blocked move fires gofastr:navigateblocked on window, detail
// Attributes: data-cui-rpc-navigate.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;
  if (NS.loadedModules && NS.loadedModules.navguard) return;

  const N = window.navigation && window.navigation.currentEntry ? window.navigation : null;
  const guards = [];
  let ids = 0;
  // The record whose decision is pending, and the traversal being
  // undone or replayed: {r, src, dst, ok, back, stay}.
  let live = null;
  let move = null;
  // The entry the engine's own traversal is heading to, what to do if
  // it cannot get there, the steps taken toward it and the timer that
  let heading = null;
  let lose = null;
  let tries = 0;
  let timer = 0;
  // The landing an approved history retry of the stack's will make,
  // and the stack's undo in flight: {go}, the retry it holds back.
  let approved = null;
  let undo = null;
  // The URL of the approved continuation running now: a synthetic
  // popstate inside it, or the stack's retry, is the move decided.
  let pass = null;
  const held = new WeakSet();

  // The entry the browser is on, {key, index, url}: the Navigation
  // API's entry, or one read off the tag core writes ({__fui: id,
  const cur = () => {
    if (N) return N.currentEntry;
    const s = history.state, p = s && s.__fup, ok = p && s.__fui && Number.isSafeInteger(p[1]);
    return { key: ok ? p[0] + ':' + p[1] + ':' + s.__fui : null, index: ok ? p : null, url: location.href };
  };
  // How far entry b is from entry a; null when unknown: an entry gone
  // from the list, one without a tag, another numbering.
  const dist = (a, b) => N ? (a.index >= 0 && b.index >= 0 ? b.index - a.index : null)
    : a.key && b.key && a.index[0] === b.index[0] ? b.index[1] - a.index[1] : null;
  const here = () => cur().key || location.href + '\n' + JSON.stringify(history.state);
  // The entry the page shows. A push or a replace moves it; a
  // traversal moves it only once the engine lets it through.
  let shown = cur();
  if (N) {
    N.addEventListener('currententrychange', (e) => {
      if (!heading && e.navigationType !== 'traverse') shown = N.currentEntry;
    });
  } else {
    for (const k of ['pushState', 'replaceState']) {
      const f = history[k];
      history[k] = function (...a) {
        const v = f.apply(this, a);
        if (!heading) shown = cur();
        return v;
      };
    }
  }

  const abs = (u) => { try { return new URL(u, location.href).href; } catch (_) { return String(u); } };
  // The browser may not be on the entry the page shows: the engine's
  // own traversal is in flight, or a move with no known way back waits
  const busy = () => !!heading || !!(move && move.stay);

  function attempt(intent, to, scope, delta, entry, from) {
    const c = new AbortController();
    const list = scope == null ? null : [].concat(scope);
    const a = Object.freeze({
      id: ++ids,
      intent,
      from: Object.freeze({ url: from || shown.url, entry: shown.key }),
      to: Object.freeze({ url: abs(to), entry: entry || null }),
      delta: delta || delta === 0 ? delta : null,
      signal: c.signal,
      affects: (node) => !list || list.some((el) => !!el && el.contains(node)),
    });
    return { a, c, g: null, err: null, why: null, done: null };
  }

  // Runs the guards in order. true or false when every guard answered
  // synchronously, else a promise of the answer. A guard disposed
  function decide(r) {
    const list = guards.slice();
    let i = 0;
    const next = () => {
      while (i < list.length) {
        const g = list[i++];
        if (!guards.includes(g)) continue;
        let v, p;
        try { v = g.fn(r.a); p = !!v && typeof v.then === 'function'; } catch (err) { r.err = err; return false; }
        if (p) {
          r.g = g;
          return Promise.resolve(v).then((ok) => {
            r.g = null;
            return !r.a.signal.aborted && ok !== false && next();
          }, (err) => { r.g = null; r.err = err; return false; });
        }
        if (v === false) return false;
      }
      return true;
    };
    return next();
  }

  // A newer move replaces the pending one: its signal aborts, its late
  // answer is dropped, and an approval it left is void.
  function supersede(why) {
    approved = null;
    if (undo) undo.go = null;
    move = null;
    const r = live;
    live = null;
    if (r) r.c.abort(why);
  }

  // Asks about r: true or false for a synchronous answer, null when a
  // guard moved meanwhile (r is over), undefined while pending, and
  function ask(r, done) {
    supersede('superseded');
    live = r;
    r.done = done;
    const v = decide(r);
    if (v !== true && v !== false) {
      v.then((ok) => { if (live === r) { live = null; done(ok); } });
      return;
    }
    if (live !== r) return null;
    live = null;
    return v;
  }

  function block(r, reason) {
    if (r.err) console.warn('[gofastr] navigation guard failed:', r.err);
    window.dispatchEvent(new CustomEvent('gofastr:navigateblocked', {
      detail: { attempt: r.a, reason: reason || r.why || (r.err ? 'error' : 'denied'), error: r.err },
    }));
  }

  function run(to, go) {
    pass = abs(to);
    try { return go(); } finally { pass = null; }
  }
  const passing = (to) => {
    if (pass === null || pass !== abs(to)) return false;
    pass = null;
    return true;
  };

  // Core's departure seam (a taken link, navigate(), the intercept
  // module's hand-back to the router). The link's scope comes from the
  NS._navAsk = (o, go) => {
    if (passing(o.to) || (o.held && held.delete(o.held) && o.held.to === abs(o.to))) return run(o.to, go);
    const scope = o.anchor && NS._interceptScope ? NS._interceptScope(o.to.split('#')[0], o.anchor) : undefined;
    if (scope === null && !busy()) { supersede('superseded'); return go(); }
    const r = attempt(scope ? 'overlay' : o.replace ? 'replace' : 'push', o.to, scope);
    if (busy()) return block(r, 'pending');
    const v = ask(r, (ok) => (ok ? run(o.to, go) : block(r)));
    if (v) return run(o.to, go);
    if (v === false) block(r);
  };

  // The approval a continuation runs under, kept for a later step of
  // the same move (a page link's walk back out of the stack): single
  NS._navHold = () => {
    if (pass === null) return null;
    const t = { to: pass };
    pass = null;
    held.add(t);
    return t;
  };

  // replaceURL writes the entry the browser is on: refused while that
  // may not be the entry the page shows.
  const replaceURL = NS.replaceURL;
  NS.replaceURL = function (u) { return !busy() && replaceURL.call(this, u); };

  // The intercept stack's guard hook: o = {scope, to, delta, pop, at}.
  // true = go ahead now; false = not now, and retry runs after an
  NS._navGate = (o, retry) => {
    if (passing(o.to)) return true;
    const e = cur();
    const d = o.at ? dist(shown, e) : o.delta;
    const r = attempt(o.at ? 'traverse' : 'overlay', o.to, o.scope, d, o.pop || o.at ? e.key : null);
    if (busy()) { block(r, 'pending'); return o.at ? null : false; }
    const mark = o.pop ? here() : null;
    const m = o.at ? { r, src: shown, dst: e, ok: null, back: false, stay: null } : null;
    const v = ask(r, (ok) => {
      if (m) return settle(m, ok);
      if (!ok) return block(r);
      if (mark === null) return run(o.to, retry);
      approved = mark;
      if (undo) undo.go = retry;
      else retry();
    });
    if (v) return true;
    if (m) {
      if (v !== null) begin(m, d, v);
      return null;
    }
    if (v === false) block(r);
    else if (mark !== null) undo = {};
    return false;
  };

  // A traversal the guards have not allowed at once: back to the entry
  // the page shows, by its distance, or with none known, stay put.
  function begin(m, d, v) {
    move = m;
    if (d) travel(m.src, () => lost(m));
    else lost(m);
    if (v === false) settle(m, false);
  }

  function travel(t, fail) {
    heading = t;
    lose = fail;
    tries = 0;
    if (!N) return step();
    let x;
    try { x = N.traverseTo(t.key); } catch (_) { return miss(); }
    x.finished.catch(() => {});
    x.committed.catch(() => { if (heading === t) miss(); });
  }

  // The engine's own traversal cannot land.
  function miss() {
    const f = lose;
    heading = lose = null;
    clearTimeout(timer);
    if (f) f();
  }

  // Without the API: go the distance from where the browser is. A
  // landing elsewhere (a Back the browser ran first, or a go it
  function step() {
    if (!heading) return;
    const d = dist(cur(), heading);
    if (!d || ++tries > 4) return miss();
    clearTimeout(timer);
    timer = setTimeout(miss, 2000);
    history.go(d);
  }

  // The traversal record m = {r, src, dst, ok, back, stay}: src is the
  // entry the page shows, dst the one the browser moved to; back is set
  function settle(m, ok) {
    if (move !== m) return;
    m.ok = ok;
    if (m.stay) m.stay(ok);
    else if (m.back) back(m);
  }

  // The undo has landed: the browser is on the entry the page shows.
  function back(m) {
    m.back = true;
    if (m.ok) travel(m.dst, () => lost(m));
    else if (m.ok === false) { move = null; block(m.r); }
  }

  // The engine cannot take the browser where m needs it. On the page's
  // own entry: the undo is done, or the approved destination is out of
  function lost(m) {
    if (move !== m) return;
    const e = cur();
    if (e.key && e.key === m.src.key) {
      if (!m.back) return back(m);
      move = null;
      return block(m.r, 'unknown');
    }
    if (!m.back && (!m.dst.key || e.key === m.dst.key)) {
      m.stay = stay(m);
      if (m.ok !== null) m.stay(m.ok);
      return;
    }
    move = null;
    window.dispatchEvent(new PopStateEvent('popstate'));
  }

  // No way back: the browser stays on the landing and the page on the
  // entry it shows. Allowed, the landing goes on to the router.
  function stay(m) {
    const href = location.href, st = history.state;
    return (ok) => {
      move = null;
      if (location.href !== href || history.state !== st) return;
      if (ok) return run(href, () => window.dispatchEvent(new PopStateEvent('popstate')));
      try { history.replaceState({ ...st, ...NS._entryTag(0) }, '', m.src.url); } catch (_) {}
      block(m.r, 'unknown');
    };
  }

  // Core's popstate seam, asked before anything else. true = handled
  // (the router stands down); otherwise the intercept hook's answer.
  NS._navPop = () => {
    const e = cur();
    const legacy = () => {
      shown = e;
      return run(location.href, () => NS._interceptPopstate?.()) || false;
    };
    // A synthetic popstate inside an approved continuation: the
    // intercept module's hand-back (fallbackNav) or claimPanel.
    if (passing(location.href)) return legacy();
    if (heading) {
      // Only the engine's own landing counts. With the API a user move
      // processed before it is overtaken by it (the traversal is by
      if (e.key !== heading.key) {
        if (!N) { clearTimeout(timer); timer = setTimeout(step, 100); }
        return true;
      }
      clearTimeout(timer);
      heading = lose = null;
      const m = move;
      if (m && m.ok && m.back) { move = null; return legacy(); }
      shown = e;
      if (m) back(m);
      return true;
    }
    // A move waiting on its landing is over once the browser leaves it.
    if (move && move.stay) supersede('superseded');
    if (NS._interceptOpen?.()) {
      // The approved retry's landing. The approval outlives the undo's
      // landing, which can arrive after the allow; any move the stack
      if (approved !== null && approved === here()) { approved = null; return legacy(); }
      // The first landing after an undo began is the undo's.
      const u = undo;
      undo = null;
      const h = NS._interceptPopstate();
      // Unless the stack's gate began undoing the move: the page still
      // shows the entry it left.
      if (!heading) shown = e;
      if (u && u.go) setTimeout(u.go);
      return h || false;
    }
    approved = null;
    // The page itself: a fragment move, or a stack's walk back to the
    // page under it.
    if (location.pathname + location.search === NS.currentPath) return legacy();
    const d = dist(shown, e);
    const r = attempt('traverse', location.href, undefined, d, e.key, shown.url);
    const m = { r, src: shown, dst: e, ok: null, back: false, stay: null };
    const v = ask(r, (ok) => settle(m, ok));
    if (v) return legacy();
    if (v !== null) begin(m, d, v);
    return true;
  };

  NS.guardNavigation = (fn) => {
    if (typeof fn !== 'function') throw new TypeError('guardNavigation: a guard is a function');
    const g = { fn };
    guards.push(g);
    return () => {
      const i = guards.indexOf(g);
      if (i < 0) return;
      guards.splice(i, 1);
      // Disposed while it decides: the decision ends as a refusal, its
      // history put back as any refusal's is.
      const r = live;
      if (r && r.g === g) {
        live = null;
        r.why = 'disposed';
        r.c.abort('disposed');
        r.done(false);
      }
    };
  };

  (NS.loadedModules ||= {}).navguard = true;
})();
