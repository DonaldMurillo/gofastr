// GoFastr runtime module: envelope (fills, snapshots, leave-capture, element scroll anchors).
// Demand-loaded on first navigation in documents with [data-cui-outlet], [data-cui-area], or
// template[data-cui-loading]. Reuses shared core helpers from frag/nav.js via NS._navCore.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;
  const H = NS._navHooks;
  const C = NS._navCore;

  const findFillTarget = (addr) => {
    if (!addr) return null;
    for (const el of document.querySelectorAll('[data-cui-outlet],[data-cui-area]')) {
      if (el.getAttribute('data-cui-outlet') === addr || el.getAttribute('data-cui-area') === addr) return el;
    }
    return null;
  };

  const _pend = new Map();

  const screenCache = new Map();
  const MAX_CACHE_SIZE = 20;

  // Snapshot region HTML with transient in-flight RPC/action markers stripped.
  function captureHTML(el) {
    const c = el.cloneNode(true);
    for (const n of c.querySelectorAll('.cui-loading')) {
      n.classList.remove('cui-loading');
      if (!n.classList.length) n.removeAttribute('class');
      n.removeAttribute('aria-busy');
      n.removeAttribute('disabled');
    }
    for (const n of c.querySelectorAll('[data-state="pending"]')) {
      n.setAttribute('data-state', 'idle');
      n.removeAttribute('aria-busy');
    }
    c.querySelectorAll('template[data-cui-page-head]').forEach(node => node.remove());
    NS._uncache?.(el, c);
    return c.innerHTML;
  }

  const cacheScreen = (path, html, title, layer, fills, seed, partAddrs, parts) => {
    if (routeInfo(path)?.entry?.noCache) return;
    screenCache.delete(path);
    if (screenCache.size >= MAX_CACHE_SIZE) screenCache.delete(screenCache.keys().next().value);
    screenCache.set(path, {
      html, title, layer: layer || '',
      fills: fills?.length ? fills : null,
      seed: seed || null,
      partAddrs: partAddrs || null,
      parts: parts || new Map(),
      vt: H.transition?.pick() || '',
    });
  };
  const getCachedScreen = (path) => {
    const v = screenCache.get(path);
    if (v) { screenCache.delete(path); screenCache.set(path, v); }
    return v;
  };

  NS._onSeed = (page, part) => {
    const p = {};
    let n = 0;
    for (const k in page) {
      if (!Object.prototype.hasOwnProperty.call(page, k) || k === '__proto__' || k === 'constructor' || k === 'prototype') continue;
      p[k] = page[k];
      n++;
    }
    if (!part) _pageSeedP = n ? { p } : null;
    else if (n) _pageSeedP = { p: Object.assign({}, _pageSeedP?.p, p) };
  };
  const applyPartialSeed = (data, part) => {
    if (C) return C.applyPartialSeed(data, part);
    if (!NS._mergeSeed || !data) return;
    const s = document.createElement('script');
    s.id = 'gofastr-signals-partial';
    s.type = 'application/json';
    s.append(typeof data === 'string' ? data : JSON.stringify(data));
    const root = document.createElement('div');
    root.appendChild(s);
    NS._mergeSeed(root, part);
  };
  const swapAtSlot = (slot, html) => C.swapAtSlot(slot, html);
  const swapShell = (newRoot) => C.swapShell(newRoot);

  const swapCommit = (epoch, from, to, apply, pickSrc, markup) => {
    const T = H.transition;
    if (T) return T.commit(epoch, from, to, apply, pickSrc, markup);
    if (NS._navLive(epoch)) apply();
  };

  const cssWait = async (epoch, src, fills, parts, load) => {
    await Promise.all([src, ...(fills || []).map((f) => f.html), ...(parts || [])]
      .map((h) => NS._cssReady?.(h)));
    if (load && NS._navLive(epoch)) await load.wait();
    return NS._navLive(epoch);
  };

  const parseEnvelope = (html, primaryAddr) => {
    const tpl = document.createElement('template');
    tpl.innerHTML = NS._html?.(html) ?? html;
    const out = { seed: null, primary: { html: '' }, fills: [] };
    for (const el of tpl.content.children) {
      if (el.tagName === 'SCRIPT' && el.id === 'gofastr-signals-partial') { out.seed = el; continue; }
      if (el.tagName !== 'TEMPLATE') continue;
      const addr = el.getAttribute('data-cui-fill');
      if (!addr) continue;
      const fill = { addr, html: el.innerHTML };
      if (addr === primaryAddr) out.primary = fill;
      else out.fills.push(fill);
    }
    return out;
  };

  // Resolve all fill targets before DOM mutation; missing or nested targets abort to full load.
  const resolveFillTargets = (fills) => {
    const resolved = [];
    for (const f of fills) {
      const t = findFillTarget(f.addr);
      if (!t) return null;
      resolved.push([t, f]);
    }
    for (let i = 0; i < resolved.length; i++) {
      for (let j = 0; j < resolved.length; j++) {
        if (i !== j && resolved[i][0].contains(resolved[j][0])) return null;
      }
    }
    return resolved;
  };

  const applyFillTargets = (resolved) => {
    for (const [t, f] of resolved) t.innerHTML = NS._html?.(f.html) ?? f.html;
    NS._fedScan?.();
    for (const [t] of resolved) {
      NS._paintGlobals?.(t);
      NS.scanAndLoadCSS?.(t);
    }
  };

  const applySeedEl = (seedEl) => {
    if (seedEl) {
      try { applyPartialSeed(JSON.parse(seedEl.textContent || 'null')); } catch (_) {}
    }
  };
  const applyEnvelope = (slot, primaryHtml, resolved, seedEl) => {
    swapAtSlot(slot, primaryHtml);
    applyFillTargets(resolved);
    applySeedEl(seedEl);
    return slot;
  };

  const captureLiveFills = (slot, d) => {
    const fills = [];
    for (const el of (d || document).querySelectorAll('[data-cui-outlet],[data-cui-area]')) {
      if (slot?.contains(el)) continue;
      const addr = el.getAttribute('data-cui-outlet') || el.getAttribute('data-cui-area');
      if (addr) fills.push({ addr, html: d ? el.innerHTML : captureHTML(el) });
    }
    return fills;
  };

  const routeSeedIsland = (seed) => {
    if (!seed) return null;
    const el = document.createElement('script');
    el.type = 'application/json';
    el.id = 'gofastr-signals-partial';
    el.append(JSON.stringify(seed)); // textContent on <script> is a Trusted Types sink
    return el;
  };

  const routeSeedFrom = (flat) => {
    const p = {};
    for (const k in flat) {
      if (Object.prototype.hasOwnProperty.call(flat, k) && k.indexOf('route.') === 0) p[k] = flat[k];
    }
    return Object.keys(p).length ? { p } : null;
  };
  const routeSeedFromHead = (d) => {
    const el = (d || document).querySelector('script#gofastr-signals');
    if (!el) return null;
    try { return routeSeedFrom(JSON.parse(el.textContent || '{}')); } catch (_) { return null; }
  };
  const islandIn = (html) => {
    const t = document.createElement('template');
    t.innerHTML = NS._html?.(html) ?? html;
    return t.content.querySelector('script#gofastr-signals-partial');
  };
  const pageSeedIsland = (d) => islandIn(NS._docSeed(d || document)) || routeSeedIsland(routeSeedFromHead(d));
  const seedOf = (entry) => entry && (entry.seed || islandIn(entry.html));
  const parsedSeed = (el) => {
    try { return el ? JSON.parse(el.textContent || 'null') : null; } catch (_) { return null; }
  };
  let _pageSeedP = parsedSeed(islandIn(NS._docSeed(document))) || routeSeedFromHead();
  const captureEnvelopeSnapshot = (slot) => ({
    fills: captureLiveFills(slot),
    seed: document.querySelector('script#gofastr-signals-partial') || routeSeedIsland(_pageSeedP),
  });

  // Read a full document (e.g. static host response) as a deepest-shared-layer envelope.
  const readDocEnvelope = (pdoc) => {
    const live = C.domChainKeys(), doc = C.domChainKeys(pdoc);
    let d = 0;
    while (d < live.length && d < doc.length && live[d] === doc[d]) d++;
    if (d === 0) return null;
    const swapKey = live[d - 1];
    const slot = C.findSlot(swapKey), docSlot = C.findSlot(swapKey, pdoc);
    if (!slot || !docSlot) return null;
    const seed = pdoc.querySelector('script#gofastr-signals-partial') || pageSeedIsland(pdoc);
    return {
      swapKey, slot, html: NS._docCarrier(pdoc) + docSlot.innerHTML, fills: captureLiveFills(docSlot, pdoc), seed,
      title: pdoc.querySelector('title')?.textContent || document.title,
    };
  };

  // Element scroll anchors keyed by layout-rooted DOM path / #id / [data-key].
  const _domPath = (el) => {
    const steps = [];
    for (let n = el; n && n.nodeType === 1 && n !== document.body; n = n.parentElement) {
      if (n.hasAttribute && n.hasAttribute('data-cui-layout-key')) {
        return 'K' + n.getAttribute('data-cui-layout-key') + '|' + steps.join('|');
      }
      let i = 0;
      for (let s = n; s; s = s.previousElementSibling) if (s.tagName === n.tagName) i++;
      steps.unshift(n.tagName + i);
    }
    return 'B|' + steps.join('|');
  };
  const _pathEl = (path) => {
    const steps = path.split('|');
    let node = document.body;
    if (steps[0].charAt(0) === 'K') {
      const key = steps[0].slice(1);
      node = null;
      for (const el of document.querySelectorAll('[data-cui-layout-key]')) {
        if (el.getAttribute('data-cui-layout-key') === key) { node = el; break; }
      }
      if (!node) return null;
    }
    for (let i = 1; i < steps.length && node; i++) {
      const tag = steps[i].replace(/\d+$/, '');
      const idx = +steps[i].slice(tag.length);
      let k = 0;
      node = [...node.children].find((c) => c.tagName === tag && ++k === idx) || null;
    }
    return node;
  };
  const _elKey = (el) => {
    const id = el.getAttribute?.('id');
    if (id) return '#' + id;
    const k = el.getAttribute?.('data-key');
    return k ? '[' + k + ']' : _domPath(el);
  };
  const _resolveKey = (key) => {
    if (!key) return null;
    if (key.charAt(0) === '#') return document.getElementById(key.slice(1));
    if (key.charAt(0) === '[') {
      const k = key.slice(1, -1);
      for (const el of document.querySelectorAll('[data-key]')) {
        if (el.getAttribute('data-key') === k) return el;
      }
      return null;
    }
    return _pathEl(key);
  };
  const _crosses = (el, edgeY) => {
    const r = el.getBoundingClientRect();
    if (r.height <= 0 || r.bottom <= edgeY || r.top > edgeY + 8) return false;
    for (let p = el.parentElement; p && p !== document.documentElement; p = p.parentElement) {
      if (getComputedStyle(p).overflowY !== 'visible') {
        const clip = p.getBoundingClientRect();
        if (clip.bottom <= edgeY || clip.top > edgeY + 8) return false;
      }
    }
    const pos = getComputedStyle(el).position;
    return pos !== 'fixed' && pos !== 'sticky';
  };
  const _anchorAt = (edgeY) => {
    let cand = null;
    for (const el of document.querySelectorAll('main *, [data-cui-outlet] *, [data-cui-area] *')) {
      if (_crosses(el, edgeY)) { cand = el; break; }
    }
    if (!cand) return null;
    for (;;) {
      let next = null;
      for (const c of cand.children) {
        if (_crosses(c, edgeY)) { next = c; break; }
      }
      if (!next) break;
      cand = next;
    }
    return { id: _elKey(cand), off: Math.round(cand.getBoundingClientRect().top - edgeY) };
  };

  // Match path against raw manifest and capture dynamic params for template substitution.
  const _segName = (seg) => seg.slice(1).split(':')[0].replace(/\*$/, '');
  const routeInfo = (path) => {
    const clean = NS._unlocalize(path.split(/[?#]/)[0]).split('/').map(NS._routeSeg).join('/');
    const list = window.__gofastr_routes || [];
    for (const e of list) {
      const pattern = (e && (e.path || e.Path)) || '';
      if (pattern === clean) return { entry: e, params: null };
    }
    const parts = clean.split('/').filter(Boolean);
    for (const e of list) {
      const pattern = (e && (e.path || e.Path)) || '';
      if (!pattern.includes(':')) continue;
      const pp = pattern.split('/').filter(Boolean);
      if (pattern.includes('*') ? parts.length < pp.length : pp.length !== parts.length) continue;
      if (!pp.every((seg, i) => NS._routeMatch(seg, parts[i]))) continue;
      const params = {};
      const catchAll = pp.length && pp[pp.length - 1].endsWith('*');
      const upto = catchAll ? pp.length - 1 : pp.length;
      for (let i = 0; i < upto; i++) {
        if (pp[i].startsWith(':')) params[_segName(pp[i])] = decodeURIComponent(parts[i]);
      }
      if (catchAll) params[_segName(pp[pp.length - 1])] = parts.slice(pp.length - 1).map(decodeURIComponent).join('/');
      return { entry: e, params };
    }
    return null;
  };
  const substTmpl = (tmpl, params) => params
    ? tmpl.replace(/\/(?::([^/]+)|\{([^/]+)\})(?=\/)/g, (m, seg, brace) => {
      const name = (seg || brace).split(':')[0].replace(/(?:\*|\.\.\.)$/, '');
      return Object.hasOwn(params, name) ? '/' + params[name] : m;
    })
    : tmpl;

  const ANCHOR_KEY = 'gofastr:anchors';
  const _anchors = (() => {
    try { return JSON.parse(sessionStorage.getItem(ANCHOR_KEY)) || {}; } catch (_) { return {}; }
  })();

  let _liveDomPath = NS._navShown ? null : (() => {
    try {
      const n = performance.getEntriesByType('navigation')[0];
      if (n && n.name) { const u = new URL(n.name); return u.pathname + u.search; }
    } catch (_) {}
    return location.pathname + location.search;
  })();
  let _liveStale = 0;
  const _done = (path, prevPath, cached, root, ps, notOk, skipCSRF) => {
    if (!notOk) _liveDomPath = path, _liveStale = 0;
    C.finishNav(path, prevPath, cached, root, ps, skipCSRF, (p) => restoreScroll(path, p));
  };

  /* gofastr:html-response-check */

  const routeLayouts = (path) => {
    const m = routeInfo(path);
    return m?.entry.layouts?.map((k) => substTmpl(k, m.params)) || [];
  };
  const slotFor = (key, layouts) => key ? C.findSlot(key) : ((!layouts.length && !C.domChainKeys().length) ? C.mainEl() : null);
  const retry = (path, o) => { _pend.delete(path); return nav(path, o); };

  const nav = async (path, o) => {
    if (!NS._originOK(path)) return;
    if (!C) { location.replace(path); return; }
    const { bypassCache = false, forceFull = false, from, restore } = o || {};
    if (_pend.get(path) === NS._navEpoch) return;
    const myEpoch = ++NS._navEpoch;
    _pend.set(path, myEpoch);
    const P = H.parts;
    recordScroll(_liveDomPath);
    const parts = P ? P.begin(path, myEpoch) : null;
    const prevPath = from || NS.currentPath;
    if (NS._navBase === null) NS._navBase = prevPath;

    NS._setCurrentPath(path);
    const ps = restore || null;
    NS.doc.setHtmlAttr('aria-busy', 'true');
    const marks = [];
    let load = null;
    const _applied = (slot, resolved) => {
      if (!load) return;
      load.applied.add(slot);
      if (resolved) for (const [t] of resolved) load.applied.add(t);
    };
    H.transition?.take(myEpoch);
    try {
      const busyDepth = C.sharedDepth(routeLayouts(path));
      if (busyDepth > 0) {
        const keys = C.domChainKeys();
        for (const el of document.querySelectorAll('[data-cui-outlet],[data-cui-area]')) {
          const addr = el.getAttribute('data-cui-outlet') || el.getAttribute('data-cui-area') || '';
          for (let i = 0; i < busyDepth; i++) {
            if (addr.startsWith(keys[i] + '#') || addr.startsWith(keys[i] + '~')) {
              el.setAttribute('aria-busy', 'true');
              el._cuiBusy = myEpoch;
              marks.push(el);
              break;
            }
          }
        }
        const busySlot = C.findSlot(keys[busyDepth - 1]);
        if (busySlot) {
          busySlot.setAttribute('aria-busy', 'true'); busySlot._cuiBusy = myEpoch; marks.push(busySlot);
          if (prevPath && prevPath !== path && _liveDomPath === prevPath && !_liveStale) {
            const prevEntry = getCachedScreen(prevPath);
            const lsnap = captureEnvelopeSnapshot(busySlot);
            const ps0 = P && P.leaveSnap(prevEntry);
            cacheScreen(prevPath, NS._docCarrier(document) + captureHTML(busySlot), document.title, keys[busyDepth - 1],
              lsnap.fills, seedOf(prevEntry) || lsnap.seed, ps0 && ps0.partAddrs, ps0 && ps0.parts);
          }
          if (!H.loading && document.querySelector('template[data-cui-loading]')) {
            await NS.loadModule('loading').catch(() => null);
            if (!NS._navLive(myEpoch)) return;
          }
          load = H.loading?.schedule({ marks, path, epoch: myEpoch, parts }) || null;
        }
      }
      const layouts = routeLayouts(path);
      const cached = (bypassCache || forceFull) ? null : getCachedScreen(path);
      if (cached) {
        const slot = slotFor(cached.layer, layouts);
        if (slot && (cached.fills || cached.partAddrs)) {
          const resolved = resolveFillTargets(cached.fills || []);
          const heldAddrs = cached.partAddrs ? cached.partAddrs.filter((a) => cached.parts.has(a)) : [];
          if (!resolved) return retry(path, { bypassCache: true, forceFull: true, from: prevPath, restore: ps });
          _pend.delete(path);
          if (!(await cssWait(myEpoch, cached.html, cached.fills, cached.parts && [...cached.parts.values()], load))) return;
          document.title = cached.title;
          C.announceRoute(cached.title);
          if (parts && P) {
            P.launch(parts, cached.partAddrs ? cached.partAddrs.filter((a) => !heldAddrs.includes(a)) : []);
            parts.pending = true;
          }
          await swapCommit(myEpoch, prevPath, path, () => {
            applyEnvelope(slot, cached.html, resolved, cached.seed);
            _applied(slot, resolved);
            load?.sweep();
            if (parts && P && P.commit(parts, true)) {
              for (const a of heldAddrs) P.applyNow(parts, a, { html: cached.parts.get(a), seed: null });
              P.flush(parts);
            }
            _done(path, prevPath, true, slot, ps);
          }, cached, cached.html);
          return;
        }
        if (slot) {
          _pend.delete(path);
          if (!(await cssWait(myEpoch, cached.html, null, null, load))) return;
          document.title = cached.title;
          C.announceRoute(cached.title);
          await swapCommit(myEpoch, prevPath, path, () => {
            _applied(slot);
            const root = swapAtSlot(slot, cached.html);
            applySeedEl(cached.seed);
            load?.sweep();
            _done(path, prevPath, true, root, ps);
          }, cached, cached.html);
          return;
        }
      }

      if (!cached && !bypassCache && !forceFull && NS._takePrefetched) {
        const pf = NS._takePrefetched(path);
        const slot = pf && slotFor(pf.layer, layouts);
        if (slot) {
          let body = pf.html, pfFills = null, pfSeed = null;
          if (pf.envelope) {
            const snap = parseEnvelope(pf.html, pf.layer);
            body = snap.primary.html;
            pfFills = snap.fills;
            pfSeed = snap.seed;
          }
          const pfResolved = pfFills ? resolveFillTargets(pfFills) : null;
          if (pf.envelope && !pfResolved) {
            _pend.delete(path);
            return retry(path, { bypassCache: true, forceFull: true, from: prevPath, restore: ps });
          }
          _pend.delete(path);
          if (!(await cssWait(myEpoch, body, pfFills, null, load))) return;
          document.title = pf.title;
          C.announceRoute(pf.title);
          if (parts && P) { P.launch(parts, parts.addrs); parts.pending = true; }
          await swapCommit(myEpoch, prevPath, path, () => {
            cacheScreen(path, body, pf.title, pf.layer,
              (pfFills && pfResolved) ? pfFills : null, pfSeed || null,
              parts ? parts.addrs : null, parts ? parts.parts : null);
            if (pfResolved) applyEnvelope(slot, body, pfResolved, pfSeed);
            else swapAtSlot(slot, body);
            _applied(slot, pfResolved);
            load?.sweep();
            if (parts && P && P.commit(parts, true)) P.flush(parts);
            _done(path, prevPath, false, slot, ps, false, true);
          }, pf, body);
          return;
        }
      }

      if (forceFull || ((layouts.length > 0 || C.domChainKeys().length > 0) && C.sharedDepth(layouts) === 0)) {
        if (P && parts) P.kill(parts);
        const fr = await NS.fetch(path);
        if (!NS._navLive(myEpoch)) return;
        NS._inval(fr);
        const pdoc = NS._parseDoc(await fr.text());
        if (!NS._navLive(myEpoch)) return;
        const to = NS._followed(fr, path);
        if (to === null) return;
        htmlOnly(fr);
        const dest = to || path;
        if (to) { NS._pushURL(dest, { replace: true }); NS._setCurrentPath(dest); }
        if (!(await cssWait(myEpoch, pdoc.body))) return;
        const t = pdoc.querySelector('title')?.textContent || document.title;
        document.title = t;
        C.announceRoute(t);
        NS._viewer(fr, pdoc);
        await C.adoptVisitor?.(pdoc);
        if (!NS._navLive(myEpoch)) return;
        const nm = pdoc.querySelector('main');
        await swapCommit(myEpoch, prevPath, dest, () => {
          const sourceRoot = C.shellEl(pdoc) || nm;
          (nm || sourceRoot)?.insertAdjacentHTML("afterbegin", NS._html?.(NS._docCarrier(pdoc)) ?? NS._docCarrier(pdoc));
          const el = swapShell(sourceRoot);
          const dsd = pageSeedIsland(pdoc);
          applySeedEl(dsd);
          if (fr.ok) {
            const fsnap = captureEnvelopeSnapshot(C.mainEl());
            cacheScreen(dest, nm ? nm.innerHTML : '', t,
              nm ? (nm.getAttribute('data-cui-layout-slot') || '') : '', fsnap.fills, dsd || fsnap.seed);
          }
          _done(dest, prevPath, false, el || C.mainEl(), ps, !fr.ok);
        }, null);
        return;
      }

      const hdrs = Object.assign({ 'X-Gofastr-Navigate': '1', 'X-Gofastr-Fills': '2' }, NS._styleHdr?.());
      if (NS._markup) hdrs['X-Gofastr-Markup'] = NS._markup;
      const fromPath = (prevPath || '').split('?')[0];
      if (fromPath && routeInfo(fromPath)) hdrs['X-Gofastr-From'] = fromPath;
      if (parts) { hdrs['X-Gofastr-Defer'] = '1'; P.launch(parts, parts.addrs); }
      const resp = await NS.fetch(path, Object.assign({ headers: hdrs }, parts && parts.fetchOpts));
      if (!NS._navLive(myEpoch)) return;
      NS._viewer(resp);
      const notOk = !resp.ok;
      NS._inval(resp);
      const followed = NS._followed(resp, path);
      if (followed === null) { if (P && parts) P.kill(parts); return; }
      const redirectTo = resp.headers.get('X-Gofastr-Location') || followed;
      if (redirectTo) {
        if (NS._docRedirect(redirectTo)) {
          _pend.delete(path);
          if (P && parts) P.kill(parts);
          return;
        }
        NS._pushURL(redirectTo, { replace: true });
        let to = redirectTo;
        if (NS._sameOrigin(to)) { const u = new URL(to, location.href); to = u.pathname + u.search; }
        NS._setCurrentPath(to);
        NS.doc.removeHtmlAttr('aria-busy');
        if (P && parts) P.kill(parts);
        return retry(to, { bypassCache, from: prevPath, restore: ps });
      }
      htmlOnly(resp);
      const rawHtml = await resp.text();
      if (!NS._navLive(myEpoch)) return;
      const html = NS._adoptPartialCSS ? NS._adoptPartialCSS(resp, rawHtml, !!hdrs['X-Gofastr-Styles']) : rawHtml;

      if (resp.headers.get('X-Gofastr-Envelope') === '2') {
        const envSwapKey = C.swapKeyOf(resp);
        const snap = parseEnvelope(html, envSwapKey);
        const envSlot = envSwapKey ? C.findSlot(envSwapKey) : null;
        const resolved = envSlot ? resolveFillTargets(snap.fills) : null;
        if (!envSlot || !resolved) return retry(path, { bypassCache: true, forceFull: true, from: prevPath, restore: ps });
        if (!(await cssWait(myEpoch, snap.primary.html, snap.fills, null, load))) return;
        const envTitle = NS._title(resp);
        document.title = envTitle;
        C.announceRoute(envTitle);
        if (parts) parts.pending = true;
        await swapCommit(myEpoch, prevPath, path, () => {
          applyEnvelope(envSlot, snap.primary.html, resolved, snap.seed);
          _applied(envSlot, resolved);
          load?.sweep();
          if (parts && P && P.commit(parts, !notOk)) P.flush(parts);
          if (!notOk) cacheScreen(path, snap.primary.html, envTitle, envSwapKey,
            snap.fills, snap.seed, parts ? parts.addrs : null, parts ? parts.parts : null);
          _done(path, prevPath, false, envSlot, ps, notOk);
        }, resp, html);
        return;
      }

      const partial = resp.headers.get('X-Gofastr-Partial') === 'true';
      let title, body;
      let swapKey = (partial && C.swapKeyOf(resp)) || '';
      if (partial) {
        title = NS._title(resp);
        body = html;
      } else {
        const pdoc = NS._parseDoc(html);
        await C.adoptVisitor?.(pdoc);
        if (!NS._navLive(myEpoch)) return;
        const docEnv = readDocEnvelope(pdoc);
        const docResolved = docEnv ? resolveFillTargets(docEnv.fills) : null;
        if (docEnv && docResolved) {
          if (!(await cssWait(myEpoch, docEnv.html, docEnv.fills, null, load))) return;
          document.title = docEnv.title;
          C.announceRoute(docEnv.title);
          if (parts) parts.pending = true;
          await swapCommit(myEpoch, prevPath, path, () => {
            applyEnvelope(docEnv.slot, docEnv.html, docResolved, docEnv.seed);
            _applied(docEnv.slot, docResolved);
            load?.sweep();
            if (P && parts) { parts.committed = true; P.kill(parts); }
            if (!notOk) cacheScreen(path, docEnv.html, docEnv.title, docEnv.swapKey, docEnv.fills, docEnv.seed);
            _done(path, prevPath, false, docEnv.slot, ps, notOk);
          }, null);
          return;
        }
        const nm = pdoc.querySelector('main');
        title = pdoc.querySelector('title')?.textContent || document.title;
        body = NS._docCarrier(pdoc) + NS._docSeed(pdoc) + (nm?.innerHTML ?? '');
        swapKey = nm?.getAttribute('data-cui-layout-slot') || '';
      }
      const slot = slotFor(swapKey, layouts);
      if (!slot) return retry(path, { bypassCache: true, forceFull: true, from: prevPath, restore: ps });
      if (partial) {
        for (const el of document.querySelectorAll('[data-cui-outlet],[data-cui-area]')) {
          if (!slot.contains(el)) return retry(path, { bypassCache: true, forceFull: true, from: prevPath, restore: ps });
        }
      }
      if (!(await cssWait(myEpoch, body, null, null, load))) return;
      document.title = title;
      C.announceRoute(title);
      if (parts) parts.pending = true;
      await swapCommit(myEpoch, prevPath, path, () => {
        const root = swapAtSlot(slot, body);
        _applied(slot);
        load?.sweep();
        P?.land(parts, notOk);
        if (!notOk) cacheScreen(path, body, title, swapKey);
        _done(path, prevPath, false, root, ps, notOk);
      }, resp, body);
    } catch (err) {
      if (!NS._navLive(myEpoch)) return;
      C._navFail(path, err);
    } finally {
      if (_pend.get(path) === myEpoch) _pend.delete(path);
      load?.finish();
      if (parts) parts.pending = false;
      P?.finish(parts);
      for (const el of marks) if (el._cuiBusy === myEpoch) el.removeAttribute('aria-busy');
      if (NS._navLive(myEpoch)) {
        NS._navBase = null;
        NS.doc.removeHtmlAttr('aria-busy');
      }
    }
  };

  const recordScroll = (path) => {
    if (!path) return;
    const rec = { y: scrollY | 0, a: _anchorAt(0), e: {} };
    for (const el of document.querySelectorAll('*')) {
      if (el.scrollTop || el.scrollLeft) {
        const r = el.getBoundingClientRect();
        rec.e[_elKey(el)] = { t: el.scrollTop | 0, l: el.scrollLeft | 0, a: _anchorAt(r.top) };
      }
    }
    delete _anchors[path];
    _anchors[path] = rec;
    const ids = Object.keys(_anchors);
    for (const id2 of ids.slice(0, ids.length - 50)) delete _anchors[id2];
    try { sessionStorage.setItem(ANCHOR_KEY, JSON.stringify(_anchors)); } catch (_) {}
  };

  const restoreScroll = (path, ps) => {
    let rec = _anchors[path];
    if (rec?.y !== ps[1]) rec = {};
    const wEl = _resolveKey(rec.a?.id);
    window.scrollTo(ps[0], wEl ? Math.max(0, wEl.getBoundingClientRect().top + scrollY - (rec.a.off || 0)) : ps[1]);
    if (rec.e) {
      for (const p in rec.e) {
        if (!Object.prototype.hasOwnProperty.call(rec.e, p)) continue;
        const r0 = rec.e[p], el = _resolveKey(p);
        if (!el) continue;
        const aEl = _resolveKey(r0.a?.id);
        if (aEl) {
          el.scrollTop = el.scrollTop + (aEl.getBoundingClientRect().top - el.getBoundingClientRect().top) - (r0.a.off || 0);
        } else if (Array.isArray(r0)) {
          el.scrollTop = r0[0]; el.scrollLeft = r0[1];
        } else {
          el.scrollTop = r0.t; el.scrollLeft = r0.l;
        }
      }
    }
    return true;
  };

  H.envelope = {
    nav,
    parse: parseEnvelope,
    target: findFillTarget,
    subst: (tmpl, path) => substTmpl(tmpl, routeInfo(path)?.params),
    manifest: routeInfo,
    applySeed: (data) => (NS._fedScan?.(), applyPartialSeed(data, true)),
    cacheGet: getCachedScreen,
    restore(path, ps) { return restoreScroll(path, ps); },
  };

  if (document.querySelector('template[data-cui-loading]')) NS.loadModule('loading').catch(() => null);

  {
    const m = C?.mainEl ? C.mainEl() : (document.querySelector('[role="main"]') ?? document.querySelector('main'));
    if (m && NS._cached?.(_liveDomPath) === false) _liveStale = 1;
    if (m && _liveDomPath && !_liveStale) {
      const snap = captureEnvelopeSnapshot(m);
      cacheScreen(_liveDomPath, NS._docCarrier(document) + captureHTML(m), document.title,
        m.getAttribute('data-cui-layout-slot') || '', snap.fills, pageSeedIsland() || snap.seed);
    }
    recordScroll(_liveDomPath);
  }

  const _origInval = NS.invalidate;
  NS.invalidate = function (...sels) {
    for (const s of sels) {
      for (const k of [_liveDomPath || '', ...screenCache.keys()]) {
        const u = NS._unlocalize?.(k) ?? k;
        if (s === '*' || s?.[0] === '/' && (s.includes('?') ? u === s : u === s || u.startsWith(s + '?'))) {
          screenCache.delete(k);
          if (k === _liveDomPath) _liveStale = 1;
        }
      }
    }
    return _origInval.apply(this, sels);
  };

  (NS.loadedModules ||= {}).envelope = true;
})();
