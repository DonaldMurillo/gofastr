// GoFastr runtime module, intercepting routes
// Attributes: data-cui-intercept-close, data-cui-intercept-swap.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  const OVERLAY_ID = 'cui-intercept';
  const MAX_LAYERS = 4;
  // Each layer: { el, key, p0, cur, url, fromURL, restoreFocus }. A
  // layer owns the history entries p0..p0+cur (its open and its query
  const layers = [];
  let underPath = ''; // the page under the stack, captured at first open
  // Identity for history entries: stackId names the open stack, each
  // layer gets a key. RUN keeps entries from an earlier document load
  const RUN = Math.random().toString(36).slice(2) + ':';
  let seq = 0;
  let stackId = '';
  // Bumped by every move that changes what the stack shows. A fetch
  // captures it and drops its answer when it moved meanwhile, so a pane
  let epoch = 0;
  // Both counts only go up, so an equal sum says that no move dropped a fetch.
  const moves = () => epoch + NS._navEpoch;
  // The entry a declined move's history.go is heading back to: its
  // popstate is the repair arriving, not a move of its own.
  let repair = null;
  // A history move of the stack lands later: until then the address is that of
  // the entry the move leaves.
  let away = 0;
  const go = (d) => {
    away = 1;
    window.addEventListener('popstate', () => { away = 0; }, { once: true });
    history.go(d);
  };
  // A save that keeps a layer changes what the layers under it and the
  // page under the stack show; each re-renders when it is uncovered.
  let pageStale = false;

  // Routes register unprefixed: /es/pricing matches /pricing.
  const routeFor = (path) => {
    const p = NS._unlocalize?.(path) ?? path;
    const parts = p.split('/').filter(Boolean).map(NS._routeSeg);
    return (Array.isArray(window.__gofastr_routes) ? window.__gofastr_routes : []).find(({path}) => {
      if (!path) return false;
      const segs = path.split('/').filter(Boolean);
      return (segs.length === parts.length || segs.length < parts.length && /^:.*\*$/s.test(segs.at(-1))) &&
        segs.every((seg, i) => NS._routeMatch(seg, parts[i]));
    });
  };
  const pathOf = (u) => u.split(/[?#]/)[0];
  const top = () => layers.at(-1);
  // An answer writes the address only when it is that of the content its control was
  // in. _paneOf is the content of the layer el is in, itself or by the widget w that
  NS._paneOf = (el, w) => (Element.prototype.closest.call(el, '[data-cui-intercept-as]') || w?.layer?.isConnected && w.layer)?._cuiGen;
  NS._pane = () => away || top()?.loads === moves() ? NaN : top()?.el._cuiGen;
  // Does the route's intercept open over the origin route o? Its from
  // pattern, or any of its also patterns.
  const fromOK = (target, o) => o.path === target.intercept.from || target.intercept.also?.includes(o.path);

  // Every history write here is a RAW pushState on purpose: currentPath
  // must stay on the page UNDER the stack, so popstate diffs inside the
  function rawPush(t, replace, url = t.url, cur = t.cur) {
    const was = history.state;
    history[replace ? 'replaceState' : 'pushState']({ ...replace && history.state, ...NS._entryTag(+!replace), cui: { s: stackId, k: t.key, i: cur } }, '', url);
    if (history.state !== was) t.cur = cur;
    t.url = location.pathname + location.search + location.hash;
  }

  const pushURL = NS._pushURL;
  let pagePush = false;
  NS._pushURL = (url, opts = {}) => {
    const t = top();
    const page = pagePush;
    pagePush = false;
    if (!t || page) return pushURL(url, opts);
    // 1, as core's choke point answers: the browser refused the write.
    try { rawPush(t, opts.replace, url, t.cur + !opts.replace); } catch (_) { return 1; }
  };

  // A fresh render of a layer, wearing the presentation the server
  // chose for it. Each layer carries its own: a stack can mix them. The
  function swap(t, res) {
    NS._closeInterceptWidgets?.(t.el);
    t.el._cuiGen = { el: t.el }; // equal to itself alone
    t.el.innerHTML = NS._html?.(res.html) ?? res.html;
    const h = document.createElement('div');
    h.setAttribute('data-cui-drag-handle', 'true');
    h.setAttribute('aria-hidden', 'true');
    t.el.prepend(h);
    // The pane's page signals, as an in-page navigation seeds them.
    NS._mergeSeed?.(t.el);
    t.el.setAttribute('data-cui-intercept-as', res.as);
    t.el.setAttribute('data-cui-drag-dismiss', 'true');
    t.stale = false;
  }

  function refresh(t, res, focus) {
    const id = (focus || document.activeElement)?.id;
    swap(t, res);
    refocus(id && t.el.querySelector('#' + CSS.escape(id)));
    if (!t.el.contains(document.activeElement)) focusFirst(t.el);
  }

  function overlayHost() {
    let el = document.getElementById(OVERLAY_ID);
    if (el) return el;
    el = document.createElement('div');
    el.id = OVERLAY_ID;
    el.setAttribute('data-cui-intercept-overlay', '');
    document.body.appendChild(el);
    return el;
  }

  function setStacking() {
    for (const layer of layers) {
      const el = layer.el;
      if (layer === top()) {
        el.removeAttribute('inert');
        el.removeAttribute('aria-hidden');
      } else {
        el.setAttribute('inert', '');
        el.setAttribute('aria-hidden', 'true');
      }
    }
  }

  function focusFirst(el) {
    const first = NS._firstStop(el);
    const target = first || el.querySelector(':scope > :not([data-cui-drag-handle])') || el.firstElementChild;
    if (!target) return;
    if (!first) target.setAttribute('tabindex', '-1');
    refocus(target);
  }

  function refocus(el) {
    try { el?.focus?.({ preventScroll: true }); } catch (_) { el.focus(); }
  }

  // The guard hooks: the navigation guards (src/navguard.js, once a
  // script registers one) and then the leave guard (headless-leaveguard,
  function guardOK(scope, retry, o) {
    return (!NS._navGate || NS._navGate({ scope, ...o }, retry)) && (NS._leaveGuard?.ok(scope, retry) ?? true);
  }

  // fetchOverlay asks the server for the overlay variant of path,
  // naming fromURL as the origin the way a host resolves it. Resolves
  function fetchOverlay(path, fromURL) {
    const n = NS._navEpoch, e = epoch;
    const hdrs = {
      'X-Gofastr-Navigate': '1',
      'X-Gofastr-Intercept': '1',
      'X-Gofastr-From': fromURL,
    };
    if (NS._markup) hdrs['X-Gofastr-Markup'] = NS._markup;
    return NS.fetch(path, { headers: hdrs, credentials: 'same-origin' }).then((r) => {
      // An intercepted response can invalidate regular screens even
      // though the overlay itself is never cached. An answer a newer move
      if (n === NS._navEpoch && e === epoch) NS._viewer(r);
      if (r.ok) {
        NS._inval?.(r);
      }
      // A record that is gone (404/410) is gone as a page too: drop any
      // cached copy so the fallback navigation fetches the 404 page
      else if (r.status === 404 || r.status === 410) NS.invalidate(NS._unlocalize?.(pathOf(path)) ?? pathOf(path));
      const as = r.headers.get('X-Gofastr-Overlay');
      // A redirect, signalled or followed, falls back to the navigator,
      // which takes it.
      if (!r.ok || !as || r.redirected || r.headers.get('X-Gofastr-Location')) return null;
      return r.text().then(async (html) => {
        await Promise.all([NS._cssReady?.(html), NS.loadModule?.('overlay')]);
        return { html, as };
      });
    }).then((v) => n === NS._navEpoch ? v : new Promise(() => {}), (err) => {
      if (n !== NS._navEpoch) return new Promise(() => {});
      throw err;
    });
  }

  function mountLayer(res, path, hash, fromURL, trigger) {
    const below = top();
    if (!below) {
      // The page under the stack is entry 0 of the new stack.
      underPath = location.pathname + location.search;
      stackId = RUN + ++seq;
      try { history.replaceState({ ...history.state, cui: { s: stackId } }, '', location.href); } catch (_) {}
    }
    const t = { el: document.createElement('div'), key: RUN + ++seq, p0: below ? below.p0 + below.cur + 1 : 1, cur: 0, url: path + (hash || ''), fromURL, restoreFocus: trigger };
    swap(t, res);
    overlayHost().appendChild(t.el);
    NS.doc?.lockScroll('intercept');
    layers.push(t);
    setStacking();
    rawPush(t);
    focusFirst(t.el);
    // No explicit rescan: core's MutationObserver watches document.body
    // with subtree:true and demand-loads modules for markers in newly
  }

  // A query/hash-only change of the pane's own URL re-renders inside
  // the pane: one history entry per click, the contract a list at top
  function claimQuery(path, hash) {
    const t = top();
    const u = path + (hash || '');
    const e = ++epoch;
    fetchOverlay(path, t.fromURL)
      .then((res) => {
        if (e !== epoch) return;
        if (!res) { fallbackNav(path, hash); return; }
        swap(t, res);
        // The push drops the entries ahead of this one, the same as the
        // browser does: the layer now ends here.
        if (u !== t.url) NS._pushURL(u);
        focusFirst(t.el);
      })
      .catch(() => { if (e === epoch) fallbackNav(path, hash); });
  }

  // Close the top layer from a direct gesture (Esc, the close control,
  // the backdrop): guard, drop the DOM, restore focus to the control
  function closeTopDirect(t = top()) {
    if (!t || !layers.includes(t)) return;
    epoch++;
    if (!guardOK(t.el, () => closeTopDirect(t), { to: layers[layers.indexOf(t) - 1]?.url ?? underPath, delta: -t.cur - 1 })) return;
    layers.splice(layers.indexOf(t), 1);
    drop(t);
    settleAfterDrop(t.restoreFocus);
    // A stale layer or page re-renders once the move has landed.
    const below = top();
    if (below ? below.stale : pageStale) repair = { k: below?.key, i: below?.cur, then: () => uncover(t.restoreFocus) };
    go(-(t.cur + 1)); // the entries this layer owns
  }

  // The top layer, or the page when none is left, has just been
  // uncovered: re-render it if a save above it went stale on it.
  function uncover(focus) {
    const lay = top();
    if (!(lay ? lay.stale : pageStale)) return;
    const e = epoch;
    if (!guardOK(lay?.el ?? document, () => { if (e === epoch) uncover(focus); }, { to: location.href })) return;
    if (lay) refetchLayer(lay, focus, e);
    else NS.refresh?.();
  }

  function refetchLayer(lay, focus, e) {
    const u = lay.url;
    lay.loads = moves();
    fetchOverlay(u, lay.fromURL)
      .then((res) => {
        if (e !== epoch) return;
        lay.loads = 0;
        if (!res) { fallbackNav(u, ''); return; }
        refresh(lay, res, focus);
      })
      .catch(() => { if (e === epoch) { lay.loads = 0; fallbackNav(u, ''); } });
  }

  // Drop every layer without a history move: a real navigation has
  // taken over the URL (gofastr:navigate) or a popstate left the stack.
  function closeAllNow() {
    epoch++;
    if (!layers.length) return;
    for (const layer of layers) drop(layer);
    layers.length = 0;
    settleAfterDrop();
  }

  function drop(layer) {
    NS._closeInterceptWidgets?.(layer.el);
    layer.el.remove();
    layer.el._cuiGen.el = null;
  }

  // After dropping layer(s): expose the new top (or nothing), restore
  // the presentation and the scroll lock, and hand focus back.
  function settleAfterDrop(focus) {
    if (layers.length) {
      setStacking();
    } else {
      document.getElementById(OVERLAY_ID)?.remove();
      NS.doc?.unlockScroll('intercept');
    }
    refocus(focus);
  }

  // Hand a navigation back to the normal SPA path. loadPage is private
  // to core, so reach it the way the browser does: move the URL, then
  function fallbackNav(path, hash, held) {
    const u = path + (hash || '');
    NS._navAsk({ to: u, held }, () => {
      // Deliberately NOT NS._pushURL: the choke point syncs
      // currentPath, and the popstate handler below loads only when the
      history.pushState(NS._entryTag(1), '', u);
      window.dispatchEvent(new PopStateEvent('popstate'));
    });
  }

  // What a link to path, clicked at anchor, does here: null when the
  // module does not claim it, else { kind: 'query' | 'open' | 'refuse',
  function decide(path, anchor) {
    const cont = document.getElementById(OVERLAY_ID);
    const target = routeFor(pathOf(path));
    if (layers.length && cont) {
      const t = top();
      const inPane = !!(anchor && cont.contains(anchor));
      // A link in the top pane marked data-cui-intercept-page opens its
      // target as the page: the stack closes and the router loads it.
      if (inPane && anchor.hasAttribute('data-cui-intercept-page')) return { kind: 'page' };
      // The pane's own URL, query-only change, or a link marked
      // data-cui-intercept-swap (a drawer's previous/next record): render
      if (inPane && (pathOf(path) === pathOf(t.url) || (anchor.hasAttribute('data-cui-intercept-swap') && NS._originOK?.(path)))) return { kind: 'query' };
      const origin = inPane ? t.url : underPath;
      if (!target?.intercept) return null;
      const o = routeFor(pathOf(origin));
      if (!o || !fromOK(target, o)) return null;
      if (!NS._originOK?.(path)) return null;
      return { kind: layers.length >= MAX_LAYERS ? 'refuse' : 'open', origin };
    }
    if (!target?.intercept) return null;
    const o = routeFor(location.pathname);
    if (!o || !fromOK(target, o)) return null;
    if (!NS._originOK?.(path)) return null;
    return { kind: 'open', origin: location.pathname + location.search };
  }

  // The leave guard's question, asked from gofastr:beforenavigate before
  // core calls _intercept: what would this link discard? undefined = the
  NS._interceptScope = function (path, anchor) {
    const d = decide(path, anchor);
    if (!d || d.kind === 'page') return undefined;
    return d.kind === 'query' ? top().el : null;
  };

  // Is a stack open? The leave guard stands down on history moves while
  // one is, because _interceptPopstate guards those itself.
  NS._interceptOpen = () => layers.length > 0;

  // Called by core's link handler before it pushes state, with the
  // link clicked: it tells a link inside the top pane from one on the
  NS._intercept = function (path, hash, anchor) {
    if (claimPanel(anchor, path, hash)) return true;
    const d = decide(path, anchor);
    if (!d) { pagePush = true; return false; }
    if (d.kind === 'query') {
      claimQuery(path, hash);
      return true;
    }
    if (d.kind === 'page') {
      // Every entry the layers wrote goes first (each layer's open and
      // its pane's own query moves), so Back from the page returns to
      const n = top().p0 + top().cur;
      const held = NS._navHold?.();
      closeAllNow();
      repair = { then: () => fallbackNav(path, hash, held) };
      go(-n);
      return true;
    }
    if (d.kind === 'refuse') {
      // Claimed and refused: the stack, the URL and every layer's
      // content stay as they are.
      NS._toastOrFallback?.({ variant: 'warning', title: NS.say('runtime.panel_limit', '{{n}} panels is the limit', { n: NS.formatNumber(MAX_LAYERS) }), body: NS.say('runtime.panel_limit_hint', 'Open this one as a page, or close a panel first.') });
      return true;
    }
    const trigger = anchor || document.activeElement;
    // This drops the refetch the top layer waits for, so it is still to come.
    if (top()?.loads === moves()) top().stale = true;
    const e = ++epoch;
    fetchOverlay(path, d.origin)
      .then((res) => {
        if (e !== epoch) return;
        if (!res) { fallbackNav(path, hash); return; }
        mountLayer(res, path, hash, d.origin, trigger);
      })
      .catch(() => { if (e === epoch) fallbackNav(path, hash); });
    return true;
  };

  // A link on a page marked data-cui-intercept-panel="<record>" is the
  // drawer's open-as-page in reverse: its href is the page the record
  let panel = null;
  NS._cancelPanel = () => { panel = null; };
  function claimPanel(anchor, path, hash) {
    const rec = !layers.length && anchor?.getAttribute('data-cui-intercept-panel');
    if (!rec) return false;
    const target = routeFor(pathOf(rec));
    const o = routeFor(pathOf(path));
    if (!target?.intercept || !o || !fromOK(target, o) || !NS._originOK?.(rec)) return false;
    panel = { rec, under: path };
    // The list takes this entry's place in history as an entry of its
    // own: core's popstate handler gives it a new id.
    history.replaceState({ __fup: history.state?.__fup }, '', path + (hash || ''));
    window.dispatchEvent(new PopStateEvent('popstate'));
    return true;
  }

  // The rpc module asks this before a success navigation (a save that
  // names where to go next) made by node. When node sits in the top
  NS._interceptReturn = function (path, node) {
    const t = top();
    if (!t || !node || !t.el.contains(node)) return false;
    const p = pathOf(path);
    let i = layers.length - 1;
    while (i >= 0 && pathOf(layers[i].url) !== p) i--;
    if (i < 0 && pathOf(underPath) !== p) return false;
    const e = ++epoch;
    if (!guardOK(i < 0 ? null : layers.slice(i).map((l) => l.el), () => NS._interceptReturn(path, node), { to: path })) return true;
    let focus = null;
    while (layers.length > i + 1) {
      const shut = layers.pop();
      focus = shut.restoreFocus;
      drop(shut);
    }
    const lay = top();
    const back = t.p0 + t.cur - (lay ? lay.p0 + lay.cur : 0);
    if (back) {
      // The popstate this move fires is the return arriving, not a move.
      repair = { k: lay?.key, i: lay?.cur };
      go(-back);
    }
    settleAfterDrop(focus);
    pageStale = true;
    for (const l of layers) l.stale = true;
    if (lay) refetchLayer(lay, focus, e);
    else NS.refresh?.();
    return true;
  };

  // Core's popstate handler calls this FIRST: an open stack owns every
  // history move onto an entry one of its layers wrote. true = handled,
  NS._interceptPopstate = function () {
    const tag = history.state?.cui || {};
    if (repair) {
      const r = repair;
      repair = null;
      // A repair carrying then is a move that continues once it lands
      // (a page link's walk back to the page under the stack); run it
      if (r.k === tag.k && r.i === tag.i) { if (r.then) setTimeout(r.then); return true; }
    }
    epoch++;
    if (!layers.length) return false;
    const t = top();
    // A declined move cannot be cancelled; go back to the entry it left
    // by the distance it moved, so nothing ahead of it is truncated.
    const undo = (p) => { repair = { k: t.key, i: t.cur }; go(t.p0 + t.cur - p); };
    const i = tag.s === stackId && tag.k ? layers.findIndex((l) => l.key === tag.k) : -1;
    if (i >= 0) {
      const lay = layers[i];
      const j = tag.i;
      if (lay === t && j === t.cur) return true; // nothing to do
      // What the move discards: the layers closing above i, plus layer
      // i's current content when the move refetches it.
      const scope = layers.slice(i + 1).map((l) => l.el);
      const refetch = j !== lay.cur;
      if (refetch) scope.push(lay.el);
      const d = lay.p0 + j - t.p0 - t.cur;
      if (!guardOK(scope, () => go(d), { to: location.href, delta: d, pop: 1 })) { undo(lay.p0 + j); return true; }
      // Focus returns to the control that opened the LOWEST closed
      // layer: it lives in layer i, the one left showing.
      let focus = null;
      while (layers.length > i + 1) {
        const shut = layers.pop();
        focus = shut.restoreFocus;
        drop(shut);
      }
      if (refetch) {
        lay.cur = j;
        lay.url = location.pathname + location.search + location.hash;
        refetchLayer(lay, focus, epoch);
      }
      settleAfterDrop(focus);
      if (!refetch) uncover(focus);
      return true;
    }
    // The entry belongs to none of the layers (the page under the
    // stack, or a page further afield): closing the whole stack still
    const base = tag.s === stackId && !tag.k;
    const dest = location.href;
    const ok = guardOK(base ? layers.map((l) => l.el) : null, () => (base ? go(-t.p0 - t.cur) : NS.navigate(dest)), base ? { to: dest, delta: -t.p0 - t.cur, pop: 1 } : { to: dest, at: 1 });
    if (!ok) {
      if (base) undo(0);
      else if (ok === false) rawPush(t);
      return true;
    }
    // Back on the page under the stack, focus returns to the control
    // that opened the first layer.
    const focus = base && layers[0].restoreFocus;
    closeAllNow();
    refocus(focus);
    if (base && pageStale) { uncover(); return true; }
    return false;
  };

  // A real client-side navigation took the URL: the stack's layers are
  // gone with the page they floated over. No history move — the
  // Attributes: data-cui-intercept-panel.
  window.addEventListener('gofastr:navigate', () => {
    pageStale = false;
    closeAllNow();
    const p = panel;
    panel = null;
    if (!p || location.pathname + location.search !== p.under) return;
    const e = epoch;
    // A record that will not open over the list (a redirect, a decline)
    // still opens: as its own page.
    fetchOverlay(p.rec, p.under)
      .then((res) => {
        if (e !== epoch || layers.length) return;
        if (res) mountLayer(res, p.rec, '', p.under, null);
        else fallbackNav(p.rec, '');
      })
      .catch(() => { if (e === epoch) fallbackNav(p.rec, ''); });
  });

  const modalOwnsKeys = () => {
    try { return NS._modalStack?.length || document.querySelector(':modal'); } catch (_) { return false; }
  };

  document.addEventListener('keydown', (e) => {
    if (!layers.length || e.key !== 'Escape' || e.isComposing || e.keyCode === 229) return;
    // Surfaces inside the layer that own Escape themselves consume it:
    // a modal widget, an open dropdown, an overlay-mode pane host, or an
    // open disclosure that headless-disclosure will close on window keydown.
    const l = top().el, a = document.activeElement;
    if (modalOwnsKeys() || document.querySelector('[data-cui-dropdown-open],[data-hui-pane-mode="overlay"]')
      || NS.loadedModules?.['headless-disclosure'] && (l.querySelector('[data-hui-disclosure][open][data-hui-disclosure-dismiss]:not([inert],[inert] *)') || l.contains(a) && a?.closest?.('[data-hui-disclosure][open]'))) return;
    e.preventDefault();
    closeTopDirect();
  });

  // Tab stays inside the top layer: the overlay is a modal surface
  // (fullscreen scrim, scroll lock), so focus must not reach the page
  NS.loadModule?.('overlay')?.catch(() => {});

  document.addEventListener('keydown', (e) => {
    if (!layers.length || e.key !== 'Tab' || modalOwnsKeys()) return;
    if (NS._overlay) { NS._overlay.trapTab(e, top().el); return; }
    e.preventDefault();
    NS.loadModule?.('overlay')?.catch(() => {});
  }, true);

  document.addEventListener('click', (e) => {
    if (!layers.length) return;
    const el = document.getElementById(OVERLAY_ID);
    if (el && e.target === el) closeTopDirect();  // backdrop
    if (e.target.closest?.('[data-cui-intercept-close]')) {
      e.preventDefault();
      closeTopDirect();
    }
  });

  NS._closeInterceptTop = () => closeTopDirect();

  (NS.loadedModules ||= {}).intercept = true;
})();
