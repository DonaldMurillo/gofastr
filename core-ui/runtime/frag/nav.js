// nav.js: SPA router (spec fragment `nav`, boot class; deps: kernel+signals).
// Owns: <a> click hijack, history/scroll restoration, screen cache, layout-chain swaps,
// document-lifetime script boundaries, and _navCore helpers shared with src/envelope.js.

  // -----------------------------------------------------------------------
  // Router table (populated from window.__gofastr_routes)
  // -----------------------------------------------------------------------
  const routes = new Map();
  const registerRoutes = (routeList) => {
    if (!Array.isArray(routeList)) return;
    for (const r of routeList) {
      routes.set(r.path ?? r.Path, {
        preload: r.preload ?? r.Preload ?? '',
        layouts: r.layouts ?? r.Layouts ?? [],
        redirect: r.redirect ?? r.Redirect ?? '',
        docScripts: r.docScripts ?? r.DocScripts ?? [],
        noCache: !!r.noCache,
      });
    }
  };
  registerRoutes(window.__gofastr_routes);

  // LRU screen cache (path -> { html, title, layer, vt }).
  const screenCache = new Map();
  const sseMeta = (d) => (d || document).querySelector('meta[name="gofastr-sse"]');
  const _who = /\b(session|tab)=[^&]*/g;
  const MAX_CACHE_SIZE = 20;

  const cacheScreen = (path, html, title, layer) => {
    if (routeEntry(path)?.noCache) return;
    screenCache.delete(path);
    if (screenCache.size >= MAX_CACHE_SIZE) screenCache.delete(screenCache.keys().next().value);
    screenCache.set(path, { html, title, layer: layer || '', vt: (_G._navHooks.transition?.pick() || '') });
  };

  // Layout chain walkers (attribute-compare because keys contain '/' and ':').
  const domChainKeys = (d) => [...(d || document).querySelectorAll('[data-cui-layout-key]')].map((el) => el.getAttribute('data-cui-layout-key'));
  const findSlot = (key, d) => {
    if (!key) return null;
    for (const el of (d || document).querySelectorAll('[data-cui-layout-slot]')) {
      if (el.getAttribute('data-cui-layout-slot') === key) return el;
    }
    return null;
  };
  const mainEl = () => document.querySelector('[role="main"]') ?? document.querySelector('main');
  const swapKeyOf = (r) => {
    const k = r.headers.get('X-Gofastr-Swap') || '';
    try { return decodeURIComponent(k); } catch (_) { return k; }
  };

  // Typed segment constraints matching core-ui/app/constraints.go.
  const _segTest = { int: /^\d+$/, uuid: /^[\da-f]{8}(-[\da-f]{4}){3}-[\da-f]{12}$/i, alpha: /^[a-z]+$/i, alnum: /^[a-z\d]+$/i };
  const _routeSeg = (s) => { try { s = decodeURIComponent(s); } catch (_) {} return s.replace(/[%/]/g, (part) => encodeURIComponent(part)); };
  const _routeMatch = (seg, part) => seg[0] === ':' ? (_segTest[seg.split(':')[2]] || /./).test(part) : seg === part;
  const routeEntry = (path) => {
    const clean = _unlocalize(path.split(/[?#]/)[0]).split('/').map(_routeSeg).join('/');
    const r = routes.get(clean) || clean !== '/' && routes.get(clean.endsWith('/') ? clean.slice(0, -1) : clean + '/');
    if (r) return r;
    const parts = clean.split('/').filter(Boolean);
    for (const [pattern, entry] of routes) {
      if (!pattern.includes(':')) continue;
      const pp = pattern.split('/').filter(Boolean);
      if (pattern.includes('*') ? parts.length < pp.length : pp.length !== parts.length) continue;
      if (pp.every((seg, i) => _routeMatch(seg, parts[i]))) return entry;
    }
    return null;
  };
  // Follow manifest entry.redirect chains (<=8 hops), merging query/hash.
  const _red = (cur) => {
    let d = null;
    for (let n = 0; n <= 8; n++) {
      const to = routeEntry(cur)?.redirect;
      if (!to || to.includes('/:') || to.includes('{') || !_G._originOK(to)) return d;
      try {
        const s = new URL(cur, document.baseURI);
        d = new URL(routeEntry(to) ? _lp(to) : to, document.baseURI);
        if (!d.search) d.search = s.search;
        else if (s.search) {
          const dp = d.searchParams, keys = new Set(dp.keys());
          for (const [k, v] of s.searchParams) if (!keys.has(k)) dp.append(k, v);
        }
        d.hash ||= s.hash;
        cur = d.pathname + d.search + d.hash;
      } catch (_) { return null; }
    }
    return null;
  };
  const sharedDepth = (layouts) => {
    const dom = domChainKeys();
    let d = 0;
    while (d < dom.length && d < layouts.length && layouts[d] && dom[d] === layouts[d]) d++;
    return d;
  };

  // Document boundaries: locale switch or changed [data-cui-doc] script set requires a real document load.
  const crossesDocBoundary = (destPath) => {
    if (_localeOf(destPath) !== _localeOf(location.pathname)) return true;
    const dest = routeEntry(destPath)?.docScripts || [];
    const srcs = [...document.querySelectorAll('script[data-cui-doc]')].map((s) => s.getAttribute('src')).filter(Boolean);
    return srcs.sort().join('\n') !== dest.join('\n');
  };
  const _docRedirect = (to) => !_G._originOK(to) || (crossesDocBoundary(to) && (location.replace(to), true));
  _G._docRedirect = _docRedirect;
  const _followed = (r, path) => {
    const d = r.headers.get('X-Gofastr-Document');
    if (d) {
      if (!/^https?:\/\//i.test(d)) throw new Error('HTTP 303');
      location.replace(d);
      return null;
    }
    if (!r.redirected || !r.url) return '';
    if (!_G._sameOrigin(r.url)) { location.replace(r.url); return null; }
    const to = resolvePath(r.url);
    return to === path ? '' : _docRedirect(to) ? null : to;
  };
  _G._followed = _followed;

  // Sync page-owned head metadata (<meta>/<link data-cui-page-meta> + csrf-token); never copies scripts or on* handlers.
  const syncPageHead = (root, skipCSRF) => {
    const c = root && (root.matches?.('template[data-cui-page-head]') ? root : root.querySelector('template[data-cui-page-head]'));
    const s = c ? new DOMParser().parseFromString(_html(c.getAttribute('data-cui-page-head') || ''), 'text/html') : (root?.nodeType === 9 ? root : null);
    if (!s) return;
    const nodes = s.querySelectorAll(':is(meta,link)[data-cui-page-meta],meta[name="csrf-token"]');
    document.head.querySelectorAll(':is(meta,link)[data-cui-page-meta]').forEach(n => { if (n.name !== 'csrf-token') n.remove(); });
    for (const n of nodes) {
      if (n.matches('meta:not([name]):not([property]),meta[http-equiv]')) continue;
      if (n.tagName === 'LINK') {
        try { if (!/^https?:$/.test(new URL(n.getAttribute('href'), location.href).protocol)) continue; } catch (_) { continue; }
      }
      const copy = n.cloneNode();
      for (const a of copy.getAttributeNames()) if (/^on/i.test(a)) copy.removeAttribute(a);
      if (copy.name === 'csrf-token') {
        if (skipCSRF) continue;
        document.head.querySelector('meta[name="csrf-token"]')?.remove();
      }
      document.head.append(copy);
    }
  };

  // Strip head inline <style> blocks before DOMParser so strict CSP never reports foreign hashes.
  const parseDoc = (h) => {
    const re = /<script\b[^]*?(?:<\/script\s*>|$)|<!--[^]*?(?:-->|$)|<title\b[^]*?(?:<\/title\s*>|$)|(<style\b[^]*?(?:<\/style\s*>|$))|(<body\b)/gi;
    let out = '', i = 0, m;
    while ((m = re.exec(h)) && !m[2]) if (m[1]) { out += h.slice(i, m.index); i = re.lastIndex; }
    return new DOMParser().parseFromString(_html(m ? out + h.slice(i) : h), 'text/html');
  };
  _G._parseDoc = parseDoc;
  const docCarrier = (s) => {
    const c = s.createElement('template');
    c.setAttribute('data-cui-page-head', [...s.head.querySelectorAll(':is(meta,link)[data-cui-page-meta],meta[name="csrf-token"]')].map(n => n.outerHTML).join(''));
    for (const a of ['lang', 'dir']) {
      const v = s.documentElement[a];
      if (v) c.setAttribute('data-cui-' + a, v);
    }
    const skip = s.querySelector('[data-skip-link]');
    if (skip) c.setAttribute('data-cui-skip-label', skip.textContent);
    c.setAttribute('data-cui-strings', JSON.stringify(s == document ? _says : _json(s.getElementById('gofastr-strings')?.textContent)));
    return c.outerHTML;
  };
  _G._docCarrier = docCarrier;
  const docSeed = (s) => {
    const flat = _json(s.getElementById('gofastr-signals')?.textContent);
    const names = _json(s.getElementById('gofastr-signals-page')?.textContent);
    if (!flat || !Array.isArray(names)) return '';
    const p = {};
    for (const k of names) p[k] = flat[k];
    return '<script type="application/json" id="gofastr-signals-partial">' + JSON.stringify({ p }).replace(/</g, '\\u003c') + '</script>';
  };
  _G._docSeed = docSeed;

  const initialMain = mainEl();
  if (initialMain) {
    cacheScreen(location.pathname + location.search, docCarrier(document) + docSeed(document) + initialMain.innerHTML, document.title, initialMain.getAttribute('data-cui-layout-slot') || '');
  }

  const resolvePath = (href) => {
    try { const u = new URL(href, location.href); return u.pathname + u.search; }
    catch (_) { return href; }
  };

  const _pendingNav = new Map();
  const _navLive = (epoch) => epoch === _G._navEpoch;

  // Strict-CSP-clean error toast (styled via frameworkBuiltinCSS .cui-nav-toast).
  const _showNavToast = (msg) => {
    const t = doc.singleton('cui-nav-toast', () => {
      const d = document.createElement('div');
      d.className = 'cui-nav-toast';
      d.setAttribute('role', 'alert');
      return d;
    });
    t.textContent = msg;
    t.classList.add('is-visible');
    clearTimeout(t._fuiTimer);
    t._fuiTimer = setTimeout(() => t.classList.remove('is-visible'), 8000);
  };

  // Wait for component sheets before hash/history scroll; cancel only on superseding nav or real user input.
  let _userScrolls = 0;
  const _userIntent = () => { _userScrolls++; };
  for (const ev of ['wheel', 'touchmove', 'keydown', 'pointerdown']) {
    addEventListener(ev, _userIntent, { capture: true, passive: true });
  }
  const _settleScroll = async (fn) => {
    const epoch = _G._navEpoch, u0 = _userScrolls;
    await _G._sheetsFor(document);
    if (!_navLive(epoch) || _userScrolls !== u0) return;
    fn();
    const x = scrollX, y = scrollY;
    requestAnimationFrame(() => requestAnimationFrame(() => {
      if (_navLive(epoch) && _userScrolls === u0 && scrollX === x && scrollY === y) fn();
    }));
  };

  const scrollToHash = () => {
    const id = (location.hash || '').replace(/^#/, '');
    _settleScroll(() => {
      if (id) {
        let el = document.getElementById(id);
        if (!el) try { el = document.getElementById(decodeURIComponent(id)); } catch (_) {}
        if (el) { el.scrollIntoView({ block: 'start' }); return; }
      }
      scrollTo(0, 0);
    });
  };

  // Manual history entry tagging ({__fui, __fup}) and scroll/disclosure reload restoration.
  try { history.scrollRestoration = 'manual'; } catch (_) {}
  const SCROLL_KEY = 'gofastr:scroll';
  const _scrollStore = (() => {
    try { return JSON.parse(sessionStorage.getItem(SCROLL_KEY)) || {}; } catch (_) { return {}; }
  })();
  let _entrySeq = 0;
  for (const k in _scrollStore) { const n = +k; if (n > _entrySeq) _entrySeq = n; }
  let _entryId = 0, _held = 0;
  addEventListener('gofastr:navigate', () => _held = 0);
  const _entryTag = (step) => {
    const s = history.state, p = s && s.__fup;
    return { __fui: step || !(s && s.__fui) ? ++_entrySeq : s.__fui, __fup: p ? [p[0], p[1] + step] : [Math.random(), 0] };
  };
  const _adopt = () => {
    const s = history.state;
    _entryId = s && s.__fui;
    if (_entryId > _entrySeq) _entrySeq = _entryId;
    if (!_entryId || !s.__fup) {
      const t = _entryTag(0);
      _entryId = t.__fui;
      try { history.replaceState({ ...s, ...t }, '', location.href); } catch (_) {}
    }
  };
  _adopt();
  const _bootEntry = _scrollStore[_entryId] || [];
  const _pos = (o = {}) => {
    for (const el of document.querySelectorAll('[data-cui-scroll-persist]')) {
      const k = el.getAttribute('data-cui-scroll-persist');
      if (!k || isReservedSignalKey(k)) continue;
      o[k] = el.scrollTop | 0;
    }
    return [scrollX | 0, scrollY | 0, o, document.querySelector('[data-hui-toc] a.is-active, [data-hui-rail] a.is-active')?.getAttribute('href')];
  };
  const _persistScroll = () => {
    _scrollStore[_held || _entryId] = _pos();
    const ids = Object.keys(_scrollStore);
    if (ids.length > 50) {
      ids.sort((a, b) => a - b);
      for (const id of ids.slice(0, ids.length - 50)) delete _scrollStore[id];
    }
    try { sessionStorage.setItem(SCROLL_KEY, JSON.stringify(_scrollStore)); } catch (_) {}
  };
  addEventListener('scroll', () => { _scrollStore[_held || _entryId] = [scrollX | 0, scrollY | 0]; }, { passive: true });
  addEventListener('scrollend', _persistScroll);
  document.addEventListener('scrollend', (e) => { if (e.target?.hasAttribute?.('data-cui-scroll-persist')) _persistScroll(); }, { capture: true, passive: true });
  addEventListener('visibilitychange', () => document.hidden && _persistScroll());
  addEventListener('pagehide', _persistScroll);
  const _restoreKeyed = (keyed, restored = []) => {
    for (const el of document.querySelectorAll('[data-cui-scroll-persist]')) {
      const y = keyed?.[el.getAttribute('data-cui-scroll-persist')];
      if (typeof y === 'number') {
        el.scrollTop = y;
        el._cuiScrollRestored = true;
        restored.push([el, y]);
      }
    }
    return restored;
  };
  const _putScroll = (p) => { _restoreKeyed(p[2]); scrollTo(p[0], p[1]); };
  const _restoreReloadState = () => {
    for (const d of document.querySelectorAll('details[data-hui-disclosure-persist]')) _restoreDisclosure(d);
    const e = _bootEntry, restored = _restoreKeyed(e[2]);
    const tocHref = location.hash || e[3];
    if (typeof tocHref === 'string' && tocHref) {
      for (const nav of document.querySelectorAll('[data-hui-toc], [data-hui-rail]')) {
        for (const a of nav.querySelectorAll('a[href^="#"]')) {
          if (a.getAttribute('href') === tocHref) {
            a.classList.add('is-active');
            a.setAttribute('aria-current', 'true');
            break;
          }
        }
      }
    }
    const p0 = !location.hash && e.length && e;
    if (p0) scrollTo(p0[0], p0[1]);
    if (p0 || restored.length) {
      requestAnimationFrame(() => {
        if (_userScrolls) return;
        for (const [el, y] of restored) if (el.scrollTop !== y) el.scrollTop = y;
        if (p0 && (scrollX !== p0[0] || scrollY !== p0[1])) scrollTo(p0[0], p0[1]);
      });
    }
  };
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', _restoreReloadState, { once: true });
  else _restoreReloadState();

  const _pushPub = (url, o) => _G._pushURL(url, o);
  const _pushURL = (url, { replace = false } = {}) => {
    if (!replace) _scrollStore[_held || _entryId] = _pos();
    const t = _entryTag(+!replace);
    try { history[replace ? 'replaceState' : 'pushState'](replace ? { ...history.state, ...t } : t, '', url); } catch (_) { return 1; }
    _entryId = t.__fui;
    if (!replace || url === _G._navBase) _held = 0;
    currentPath = location.pathname + location.search;
  };

  let _navRing;
  const _focusSwapTarget = (el) => {
    if (_navRing === null) return _navRing = void 0;
    el?.focus({ preventScroll: true, focusVisible: _navRing });
  };

  const swapAtSlot = (slot, html) => {
    slot.innerHTML = _html(html);
    mergeSeedFromDOM(slot);
    _G.scanAndLoadCSS(slot);
    _focusSwapTarget(slot);
    return slot;
  };

  let _visitorLoad;
  const adoptVisitor = (pdoc) => {
    const vs = pdoc?.querySelector('script[data-cui-visitor]');
    const src = vs?.getAttribute('src');
    if (!vs || !src || !/^\/__gofastr\/visitor\.js(\?[^"'<>]*)?$/.test(src)) return;
    if (_visitorLoad) return _visitorLoad;
    if (document.querySelector('script[data-cui-visitor]')) return;
    return (_visitorLoad = new Promise((done) => {
      const s = document.createElement('script');
      const fin = (ok) => {
        if (!tm) return;
        clearTimeout(tm); tm = 0;
        if (!ok) s.remove();
        _visitorLoad = null;
        done();
      };
      let tm = setTimeout(fin, 5000);
      s.setAttribute('data-cui-visitor', vs.getAttribute('data-cui-visitor') || '');
      s.src = _scriptURL(src);
      s.onload = () => fin(1);
      s.onerror = () => fin();
      document.head.appendChild(s);
    }));
  };

  const shellEl = (d) => (d || document).querySelector('[data-cui-layout-key], [data-cui-screen-group]');
  const swapShell = (newRoot) => {
    const cur = shellEl() || mainEl();
    if (!cur || !newRoot) return null;
    const el = document.importNode(newRoot, true);
    cur.replaceWith(el);
    doc.reattach();
    mergeSeedFromDOM(el);
    _G.scanAndLoadCSS(el.parentNode);
    _focusSwapTarget(mainEl());
    return el;
  };

  const applyDocShell = (root, skipCSRF) => {
    syncPageHead(root, skipCSRF);
    const fresh = root && root.querySelector('template[data-cui-page-head][data-cui-lang]');
    if (fresh) _says = _json(fresh.getAttribute('data-cui-strings')) || {};
    const c = fresh || root && (root.matches('[data-cui-lang],[data-cui-skip-label]')
      ? root : root.querySelector('[data-cui-lang],[data-cui-skip-label]'));
    if (!c) return;
    const lang = c.getAttribute('data-cui-lang');
    if (lang) doc.setHtmlAttr('lang', lang);
    const skip = c.getAttribute('data-cui-skip-label');
    const link = skip && document.querySelector('[data-skip-link]');
    if (link) link.textContent = skip;
  };
  _G._applyDocShell = applyDocShell;

  const finishNav = (path, prevPath, cached, root, ps, skipCSRF, restore) => {
    ps &&= ps();
    _G._navShown++;
    applyDocShell(root, cached || skipCSRF);
    if (!ps && (location.hash || (prevPath || '').split('?')[0] != path.split('?')[0])) scrollToHash();
    if (ps) _restoreKeyed(ps[2]);
    _G._navBase = null;
    dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path, prevPath, cached, root, restored: !!ps } }));
    if (ps) _settleScroll(() => {
      if (!restore?.(ps)) _putScroll(ps);
      else _restoreKeyed(ps[2]);
    });
  };

  const _navFail = (path, err) => {
    _G._cancelPanel?.();
    console.warn('[gofastr] Nav failed:', err);
    _showNavToast(err && /^HTTP \d+$/.test(err.message)
      ? say('runtime.load_failed_status', 'Could not load this page ({{status}})', { path, status: err.message })
      : say('runtime.load_failed', 'Could not load this page: check your connection', { path }));
    const base = _G._navBase;
    _pushPub(base || location.pathname, { replace: true });
    currentPath = base;
  };

  /* gofastr:html-response-check */

  const _swapCommit = async (epoch, from, to, apply, pickSrc, css, title) => {
    await _G._cssReady(css);
    if (!_navLive(epoch)) return;
    document.title = title;
    announceRoute(title);
    const T = _G._navHooks.transition;
    if (T) return T.commit(epoch, from, to, apply, pickSrc, css);
    apply();
  };

  const loadPage = (path, opts) => {
    if (!_G._originOK(path)) return;
    path = resolvePath(path);
    const d = _red(path + location.hash);
    if (d) {
      path = d.pathname + d.search;
      if (crossesDocBoundary(path)) { location.replace(path + d.hash); return; }
      opts = Object.assign({ from: currentPath }, opts);
      _pushPub(path + d.hash, { replace: true });
    }
    if (crossesDocBoundary(path)) { location.assign(path); return; }
    const N = _G._navHooks.envelope?.nav;
    if (_G._navBase === null) _G._navBase = opts?.from || currentPath;
    doc.setHtmlAttr('aria-busy', 'true');
    if (N || document.querySelector('[data-cui-outlet],[data-cui-area],template[data-cui-loading]')) {
      if (N) return N(path, opts);
      opts = { from: currentPath, ...opts };
      currentPath = path;
      const e = ++_G._navEpoch;
      return _G.loadModule('envelope').then(() => _navLive(e) && _G._navHooks.envelope.nav(currentPath, opts),
        () => _navLive(e) && _plainLoadPage(currentPath, { bypassCache: true, forceFull: true, ...opts }));
    }
    return _plainLoadPage(path, opts);
  };

  const _plainLoadPage = async (path, { bypassCache = false, forceFull = false, from, restore } = {}) => {
    if (_pendingNav.get(path) === _G._navEpoch) return;
    const myEpoch = ++_G._navEpoch;
    _pendingNav.set(path, myEpoch);
    _G._navHooks.transition?.take(myEpoch);
    const prevPath = from || currentPath;
    currentPath = path;
    const ps = restore;

    try {
      const layouts = routeEntry(path)?.layouts || [];
      const cached = bypassCache || forceFull ? null : screenCache.get(path);
      if (cached) {
        screenCache.delete(path);
        screenCache.set(path, cached);
        let { html, layer } = cached;
        const sd = sharedDepth(layouts), deep = sd && domChainKeys()[sd - 1];
        if (deep && layer !== deep) {
          const t = document.createElement('template');
          t.innerHTML = _html(html);
          const cell = t.content.querySelector(`[data-cui-layout-slot="${CSS.escape(deep)}"]`);
          if (cell) {
            html = [...t.content.children].filter((e) => e.matches('template[data-cui-page-head],#gofastr-signals-partial')).map((e) => e.outerHTML).join('') + cell.innerHTML;
            layer = deep;
          }
        }
        const slot = layer ? findSlot(layer) : ((!layouts.length && !domChainKeys().length) ? mainEl() : null);
        if (slot) {
          _pendingNav.delete(path);
          await _swapCommit(myEpoch, prevPath, path, () => {
            finishNav(path, prevPath, true, swapAtSlot(slot, html), ps);
          }, cached, html, cached.title);
          return;
        }
      }

      if (!(cached || bypassCache || forceFull) && _G._takePrefetched) {
        const pf = _G._takePrefetched(path);
        const slot = pf && (pf.layer ? findSlot(pf.layer) : ((!layouts.length && !domChainKeys().length) ? mainEl() : null));
        if (slot) {
          _pendingNav.delete(path);
          await _swapCommit(myEpoch, prevPath, path, () => {
            cacheScreen(path, pf.html, pf.title, pf.layer);
            finishNav(path, prevPath, false, swapAtSlot(slot, pf.html), ps, true);
          }, pf, pf.html, pf.title);
          return;
        }
      }

      if (forceFull || ((layouts.length || domChainKeys().length) && sharedDepth(layouts) === 0)) {
        const fr = await _fetch(path);
        if (!_navLive(myEpoch)) return;
        _G._inval(fr);
        const pdoc = parseDoc(await fr.text());
        if (!_navLive(myEpoch)) return;
        const to = _followed(fr, path);
        if (to === null) return;
        htmlOnly(fr);
        const dest = to || path;
        if (to) { _pushPub(dest, { replace: true }); currentPath = dest; }
        const t = pdoc.querySelector('title')?.textContent || document.title;
        _G._viewer(fr, pdoc);
        await adoptVisitor(pdoc);
        if (!_navLive(myEpoch)) return;
        const nm = pdoc.querySelector('main');
        await _swapCommit(myEpoch, prevPath, dest, () => {
          const sourceRoot = shellEl(pdoc) || nm;
          (nm || sourceRoot)?.insertAdjacentHTML("afterbegin", _html(docCarrier(pdoc) + docSeed(pdoc)));
          const el = swapShell(sourceRoot);
          if (!el) {
            const m = mainEl();
            if (m) swapAtSlot(m, nm ? nm.innerHTML : '');
          }
          if (fr.ok) cacheScreen(dest, nm ? nm.innerHTML : '', t, nm?.getAttribute('data-cui-layout-slot') || '');
          finishNav(dest, prevPath, false, el || mainEl(), ps);
        }, null, pdoc, t);
        return;
      }

      const hdrs = { 'X-Gofastr-Navigate': '1', 'X-Gofastr-Markup': '2', ..._G._styleHdr() };
      const fromPath = (prevPath || '').split('?')[0];
      if (fromPath && routeEntry(fromPath)) hdrs['X-Gofastr-From'] = fromPath;
      const resp = await _fetch(path, { headers: hdrs });
      if (!_navLive(myEpoch)) return;
      _G._viewer(resp);
      const notOk = !resp.ok;
      _G._inval(resp);

      const followed = _followed(resp, path);
      if (followed === null) return;
      const redirectTo = resp.headers.get('X-Gofastr-Location') || followed;
      if (redirectTo) {
        _pendingNav.delete(path);
        if (_docRedirect(redirectTo)) return;
        _pushPub(redirectTo, { replace: true });
        currentPath = redirectTo;
        doc.removeHtmlAttr('aria-busy');
        return loadPage(redirectTo, { bypassCache, from: prevPath, restore: ps });
      }

      htmlOnly(resp);
      const rawHtml = await resp.text();
      if (!_navLive(myEpoch)) return;
      const html = _G._adoptPartialCSS(resp, rawHtml, !!hdrs['X-Gofastr-Styles']);

      const partial = resp.headers.get('X-Gofastr-Partial') === 'true';
      let title, body;
      let swapKey = (partial && swapKeyOf(resp)) || '';
      if (partial) {
        title = _G._title(resp);
        body = html;
      } else {
        const pdoc = parseDoc(html);
        await adoptVisitor(pdoc);
        if (!_navLive(myEpoch)) return;
        const nm = pdoc.querySelector('main');
        title = pdoc.querySelector('title')?.textContent || document.title;
        body = docCarrier(pdoc) + docSeed(pdoc) + (nm?.innerHTML ?? '');
        swapKey = nm?.getAttribute('data-cui-layout-slot') || '';
      }
      const slot = swapKey ? findSlot(swapKey) : ((!layouts.length) ? mainEl() : null);
      if (!slot) {
        _pendingNav.delete(path);
        return loadPage(path, { bypassCache: true, forceFull: true, from: prevPath, restore: ps });
      }
      await _swapCommit(myEpoch, prevPath, path, () => {
        const root = swapAtSlot(slot, body);
        if (!notOk) cacheScreen(path, body, title, swapKey);
        finishNav(path, prevPath, false, root, ps);
      }, resp, body, title);
    } catch (err) {
      if (!_navLive(myEpoch)) return;
      _navFail(path, err);
    } finally {
      if (_pendingNav.get(path) === myEpoch) _pendingNav.delete(path);
      if (_navLive(myEpoch)) {
        _G._navBase = null;
        doc.removeHtmlAttr('aria-busy');
      }
    }
  };

  let _announceTimer = 0;
  const announceRoute = (title) => {
    const r = document.getElementById('cui-route-announce');
    if (!r || !title) return;
    clearTimeout(_announceTimer);
    _announceTimer = 0;
    if (r.textContent === title) return;
    r.textContent = '';
    _announceTimer = setTimeout(() => { r.textContent = title; _announceTimer = 0; }, 50);
  };

  // Atomic partial signal seed merge: installs all page keys before notifying; globals keep first-seen value.
  const applyPartialSeed = (data, keep) => {
    const store = _G._signals;
    if (!store) return;
    const page = data.p || {};
    const changed = [];
    for (const k in page) {
      if (!own(page, k) || isReservedSignalKey(k)) continue;
      const v = page[k], cur = own(store, k) && store[k];
      if (cur && cur.value === v) continue;
      if (cur) cur.value = v;
      else store[k] = { value: v, listeners: [] };
      changed.push([k, v]);
    }
    for (const [k, v] of changed) _G.setSignal(k, v);
    _G._onSeed?.(page, keep);
    const glob = data.g || {};
    for (const k in glob) {
      if (!own(glob, k) || isReservedSignalKey(k)) continue;
      if (!own(store, k)) store[k] = { value: glob[k], listeners: [] };
      store[k].global = true;
    }
  };
  const mergeSeedFromDOM = (root) => {
    if (!root?.querySelector) return;
    _G._fedScan();
    const el = root.querySelector('#gofastr-signals-partial');
    if (el) {
      const data = _json(el.textContent);
      el.remove();
      if (!data) return;
      applyPartialSeed(data);
    }
    paintGlobals(root);
  };
  const paintGlobals = (root) => {
    const store = _G._signals;
    root.querySelectorAll('[data-cui-signal]').forEach((node) => {
      const name = node.getAttribute('data-cui-signal');
      const slot = own(store, name) && store[name];
      if (slot?.global) _G._renderSignal(node, slot, slot.value);
    });
  };
  _G._paintGlobals = paintGlobals;
  _G._mergeSeed = mergeSeedFromDOM;

  // Resolve an internal SPA-eligible anchor (shared by click interception and envelope prewarm).
  const _navLink = (target) => {
    const a = _E('closest', target, 'a[href]');
    const h = a && a.getAttribute('href');
    if (!h || /^(http|\/\/|#|mailto:|tel:)/.test(h)) return null;
    if (a.matches('[download],[data-cui-rpc],[data-cui-open],[data-cui-nav="off"]')) return null;
    if (a.target && String(a.target).toLowerCase() !== '_self') return null;
    const p = resolvePath(h), d = _red(p);
    return routeEntry(d ? d.pathname : p) ? a : null;
  };

  document.addEventListener('click', (e) => {
    if (e.defaultPrevented && !e._cuiSig) return;
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const anchor = _navLink(e.target);
    if (!anchor) return;
    const href = anchor.getAttribute('href');
    let navHash = '';
    try { navHash = new URL(href, location.href).hash; } catch (_) {}
    let fullPath = resolvePath(href);
    const d = _red(fullPath + navHash);
    if (d) fullPath = d.pathname + d.search, navHash = d.hash;
    if (crossesDocBoundary(fullPath)) { if (d) e.preventDefault(), location.assign(fullPath + navHash); return; }
    if (fullPath === currentPath) {
      if (!navHash || d) { e._cuiNav = 1; e.preventDefault(); }
      if (navHash && d) { _pushPub(fullPath + navHash); scrollToHash(); }
      return;
    }
    e._cuiNav = 1;
    e.preventDefault();
    if (!anchor.dispatchEvent(new CustomEvent('gofastr:beforenavigate', {
      bubbles: true, cancelable: true,
      detail: { href, path: fullPath, hash: navHash, anchor },
    }))) return;
    _navRing = e.detail < 1;
    _G._navAsk({ to: fullPath + navHash, anchor }, () => {
      if (_G._intercept?.(fullPath, navHash, anchor)) return;
      const origin = currentPath;
      _pushPub(fullPath + navHash);
      loadPage(fullPath, { from: origin });
    });
  });

  const _statefulParams = () => {
    const set = new Set();
    const cat = _G._widgetCatalog || {};
    for (const name in cat) {
      const cfg = cat[name] && cat[name].cfg;
      if (!cfg) continue;
      if (cfg.deepLinkKey) set.add(cfg.deepLinkKey);
      for (const p of cfg.deepLinkParams || []) set.add(p);
    }
    for (const el of document.querySelectorAll('[data-hui-pane-deeplink]')) {
      const p = el.getAttribute('data-hui-pane-deeplink');
      if (p) set.add(p);
    }
    return set;
  };
  const _onlyStatefulDiff = (a, b) => {
    const ap = a.split('?'), bp = b.split('?');
    if (ap[0] !== bp[0]) return false;
    const as = new URLSearchParams(ap[1] || ''), bs = new URLSearchParams(bp[1] || '');
    const keys = new Set([...as.keys(), ...bs.keys()]);
    const stateful = _statefulParams();
    for (const k of keys) {
      const av = as.getAll(k), bv = bs.getAll(k);
      if (av.length === bv.length && av.every((v, i) => v === bv[i])) continue;
      if (!stateful.has(k)) return false;
    }
    return true;
  };

  addEventListener('popstate', () => {
    if ((_G._navPop || _G._interceptPopstate)?.()) return;
    const left = _held || _entryId;
    _scrollStore[left] = _pos();
    _adopt();
    const path = location.pathname + location.search;
    if (path === currentPath) {
      const p = !_held && _scrollStore[_entryId], id = _entryId;
      if (p) _putScroll(p), _settleScroll(() => id === _entryId && _putScroll(p));
    } else if (currentPath !== '') {
      if (_onlyStatefulDiff(currentPath, path)) {
        currentPath = path;
      } else if (crossesDocBoundary(path)) {
        location.replace(path);
      } else {
        _held = left;
        loadPage(path, { restore: () => _scrollStore[_entryId] });
      }
    }
    setTimeout(() => _G._syncDeepLinks?.(), 0);
  });

  Object.assign(_G, {
    registerRoutes,
    _routeSeg,
    _routeMatch,
    _settleScroll,
    _scrollToHash: scrollToHash,
    _restoreKeyed,
    _navLive,
    _navCore: {
      domChainKeys, findSlot, sharedDepth, mainEl, shellEl, adoptVisitor,
      swapKeyOf, applyPartialSeed, announceRoute, swapAtSlot, swapShell, finishNav, _navFail,
    },

    /** Programmatically navigate to a path (force bypasses cache and refetches current page). */
    navigate(path, { replace = false, force = false } = {}) {
      if (!this._originOK(path)) return;
      let u = new URL(path, document.baseURI);
      const d = _red(u.pathname + u.search + u.hash);
      if (d) u = d, path = d.pathname + d.search + d.hash;
      const to = u.pathname + u.search;
      const same = u.href === location.href;
      if (same && !force) return;
      replace ||= same;
      this._navAsk({ to: path, replace }, () => {
        if (crossesDocBoundary(to)) {
          if (replace) { try { location.replace(path); } catch (_) {} }
          else location.assign(path);
          return;
        }
        const origin = currentPath;
        _navRing = void 0;
        _pushPub(path, { replace });
        loadPage(to, { bypassCache: force, from: origin });
      });
    },

    _pushURL,
    _entryTag,

    /** Replace current entry URL without loading; same-origin under app base and same document only. */
    replaceURL(url) {
      const p = resolvePath(url);
      return this._sameOrigin(url) && p.startsWith(_locBase() + '/') && !crossesDocBoundary(p) && !_pushPub(url, { replace: true });
    },

    /** Drop cached screens matching root-relative selectors (or '*'). */
    invalidate(...sels) {
      this._invalPreload?.(sels);
      for (const s of sels) {
        if (s === '*') { screenCache.clear(); return; }
        if (!s || s[0] !== '/') continue;
        for (const k of screenCache.keys()) {
          const u = _unlocalize(k);
          if (s.includes('?') ? u === s : u === s || u.startsWith(s + '?')) screenCache.delete(k);
        }
      }
    },

    _cached: (k) => screenCache.has(k),

    /** Re-fetch and re-render the current screen bypassing the cache. */
    refresh() { _navRing = document.querySelector(':focus') && void 0; loadPage(currentPath, { bypassCache: true }); },

    _viewer(r, d) {
      const h = (k) => r.headers.get('X-Gofastr-' + k), m = sseMeta();
      const u = d ? sseMeta(d)?.content : m?.content.replace(_who, (a, k) => h(k) === null ? a : k + '=' + h(k));
      if (m && u ? u.match(_who) + '' != m.content.match(_who) : h('Session')) this.invalidate('*');
      if (m && u) m.content = u;
    },

    _inval(r) {
      try {
        const a = JSON.parse(r.headers.get('X-Gofastr-Invalidate'));
        if (Array.isArray(a)) this.invalidate(...a);
      } catch (_) {}
    },

    _styleHdr() {
      const ok = typeof CSSStyleSheet === 'function' && 'adoptedStyleSheets' in document &&
        typeof CSSStyleSheet.prototype.replaceSync === 'function';
      const cat = ok && window.__gofastr_catalog;
      if (!cat) return {};
      const s = [...this._pendingLinks].filter((n) => own(cat, n)).join(',');
      return s.length > 4096 ? {} : { 'X-Gofastr-Styles': s || '-' };
    },
    // Sole audited Constructable Stylesheet sink (slices server-framed X-Gofastr-CSS prefix before HTML parse).
    _adoptPartialCSS(r, t, opt) {
      const h = opt && r.headers.get('X-Gofastr-Partial') === 'true' && this._sameOrigin(r.url) && r.headers.get('X-Gofastr-CSS');
      const m = h && /^(\d+);\s*names=([A-Za-z0-9_.:,-]+)$/.exec(h), len = m ? +m[1] : 0;
      if (!len || len > t.length) return t;
      try {
        const s = new CSSStyleSheet();
        s.replaceSync(t.slice(0, len));
        document.adoptedStyleSheets = [...document.adoptedStyleSheets, s];
        for (const n of m[2].split(',')) if (n) this._pendingLinks.add(n);
      } catch (_) {}
      return t.slice(len);
    },
    _loadBundleCSS(names) {
      const cat = window.__gofastr_catalog, b = [];
      let q = '';
      if (!cat || document.__fuiStaticDispatch || !document.getElementById('cui-app-css')) {
        for (const n of names) this.loadComponentCSS(n);
        return;
      }
      for (const n of names) {
        const p = own(cat, n) && cat[n].stylePath;
        if (p && p.startsWith('/__gofastr/comp/')) {
          if (!q) { const m = /[?&](t=[^&]+)/.exec(p); if (m) q = '&' + m[1]; }
          b.push(n);
        } else this.loadComponentCSS(n);
      }
      if (b.length < 2) { for (const n of b) this.loadComponentCSS(n); return; }
      b.sort();
      const l = document.createElement('link');
      l.rel = 'stylesheet';
      l.href = '/__gofastr/comp-bundle.css?names=' + b.join(',') + '&strict=1' + q;
      l.setAttribute('data-cui-bundle', b.join(','));
      for (const n of b) this._pendingLinks.add(n), this._sheetLinks.set(n, l);
      l.onerror = () => {
        if (!l.parentNode) return;
        l.remove();
        for (const n of b) {
          if (this._sheetLinks.get(n) === l) this._sheetLinks.delete(n);
          this._pendingLinks.delete(n);
          this.loadComponentCSS(n);
        }
      };
      l.onload = () => { if (!l.sheet) l.onerror(); };
      this._insertSheet(l);
    },
    _routeModules() {
      const r = window.__gofastr_routes;
      if (Array.isArray(r)) {
        if (r.some((x) => x.intercept)) loadModule('intercept');
        if (r.some((x) => x.preload)) loadModule('preload');
        if (r.some((x) => x.deferred?.length)) loadModule('parts');
      }
      (window.requestIdleCallback || ((f) => setTimeout(f, 150)))(() => loadModule('activelink').catch(() => {}));
    },
  });

  const _warmEnv = (e) => {
    if (!_G._navHooks.envelope && document.querySelector('[data-cui-outlet],[data-cui-area],template[data-cui-loading]') && _navLink(e.target)) {
      _G.loadModule('envelope').catch(() => {});
    }
  };
  document.addEventListener('pointerover', _warmEnv, { capture: true, passive: true });
  document.addEventListener('focusin', _warmEnv, { capture: true });
