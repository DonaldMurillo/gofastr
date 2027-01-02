// kernel.js: always-present substrate (spec fragment `kernel`, boot class).
// Owns: doc state (DOC_MANIFEST), module loader, same-origin guards, CSS scanner,
// window.__gofastr creation, manifest reads, component-action dispatch helpers.
// Composed FIRST; every other fragment depends on it.

  // Global document state (`__gofastr.doc`). DOC_MANIFEST is mirrored by
  // runtime-contract.md and pinned by doc_manifest_test.go. lockScroll refcounts
  // by owner on <html> (never <body>, which breaks position:sticky). reattach()
  // restores body singletons if a full-shell swap replaced [data-cui-layout].
  const M = Object.freeze({
    htmlAttrs: Object.freeze('aria-busy data-color-scheme data-cui-os data-cui-static lang'.split(' ')),
    bodyClasses: Object.freeze('cui-sse-down cui-sse-up'.split(' ')),
    singletons: Object.freeze('cui-backtotop-sentinel cui-nav-toast cui-toast-fallback'.split(' ')),
  });
  const _dc = (list, n) => {
    if (!list.includes(n)) console.warn('[gofastr] not in doc.MANIFEST: ' + n);
  };
  const _locks = new Set();
  const _single = {};
  const doc = {
    MANIFEST: M,
    setHtmlAttr(n, v) { _dc(M.htmlAttrs, n); docEl.setAttribute(n, v); },
    removeHtmlAttr(n) { _dc(M.htmlAttrs, n); docEl.removeAttribute(n); },
    bodyClass(n, on) { _dc(M.bodyClasses, n); document.body.classList.toggle(n, !!on); },
    lockScroll(owner) { _locks.add(owner); docEl.style.overflow = 'hidden'; },
    unlockScroll(owner) {
      _locks.delete(owner);
      if (!_locks.size) docEl.style.overflow = '';
    },
    scrollLocked: () => _locks.size > 0,
    appendBody: (el) => document.body.appendChild(el),
    singleton(id, make) {
      _dc(M.singletons, id);
      let el = _single[id] || document.getElementById(id);
      if (!el) { el = make(); el.id = id; _single[id] = el; }
      if (!el.isConnected) doc.appendBody(el);
      return el;
    },
    reattach() {
      for (const id in _single) {
        if (!_single[id].isConnected) doc.appendBody(_single[id]);
      }
    },
  };

  // OS hint on <html data-cui-os="mac|other"> for shortcut glyphs.
  if (D === document) try {
    const ua = navigator.userAgentData?.platform || navigator.platform || '';
    doc.setHtmlAttr('data-cui-os', /Mac|iPhone|iPad|iPod/.test(ua) ? 'mac' : 'other');
  } catch (_) {}

  const handlers = {};
  const state = {};
  let currentPath = location.pathname + location.search;

  // Hydrate routes, catalog, locales, and signal seed from CSP-safe inline JSON blocks.
  const _json = (t) => { try { return JSON.parse(t || 'null'); } catch (_) { return null; } };
  const _readInlineJSON = (id) => _json(document.getElementById(id)?.textContent);
  for (const [k, id] of [['routes', 'routes'], ['catalog', 'catalog'], ['locales', 'locales'], ['signals_seed', 'signals']]) {
    const v = !window['__gofastr_' + k] && _readInlineJSON('gofastr-' + id);
    if (v) window['__gofastr_' + k] = v;
  }

  // Locale prefixes: strip prefix for route/cache keys, add current prefix for runtime fetches.
  const _locBase = () => window.__gofastr_locales?.base || '';
  const _splitLocale = (p) => {
    p = String(p ?? '');
    const L = window.__gofastr_locales, b = _locBase();
    const m = L?.prefixes?.length && p.startsWith(b + '/') && /^\/([^/?#]+)(.*)$/.exec(p.slice(b.length));
    return m && L.prefixes.includes(m[1]) ? [m[1], b + (m[2][0] === '/' ? m[2] : '/' + m[2])] : ['', p];
  };
  const _unlocalize = (p) => _splitLocale(p)[1];
  const _localeOf = (p) => _splitLocale(p)[0];
  const _lp = (u) => {
    u = String(u ?? '');
    const t = _localeOf(location.pathname), b = _locBase();
    return t && u[1] !== '/' && u.startsWith(b + '/') && !_localeOf(u) ? b + '/' + t + u.slice(b.length) : u;
  };

  // Own-prop read for {} registries keyed by attribute-borne names.
  const own = (o, k) => Object.prototype.hasOwnProperty.call(o, k);
  let _says = _readInlineJSON('gofastr-strings') || {};
  const say = (k, en, p) => {
    const s = _says[k];
    return (typeof s == 'string' ? s : en).replace(/\{\{(?:[^\S\ufeff]|\x85)*([\s\S]*?)(?:[^\S\ufeff]|\x85)*\}\}/g, (m, n) => (p && own(p, n) ? p[n] : m));
  };
  const closestAttr = (el, a) => _E('getAttribute', _E('closest', el, `[${CSS.escape(a)}]`), a) ?? null;
  const collectParams = (el) => {
    const attrs = typeof Element === 'function'
      ? (el instanceof Element ? Object.getOwnPropertyDescriptor(Element.prototype, 'attributes').get.call(el) : null)
      : el?.attributes;
    const p = {};
    if (attrs) for (const a of attrs) if (a.name.startsWith('data-param-')) p[a.name.slice(11)] = a.value;
    return p;
  };

  // Host transport: delegates every runtime request to window.__gofastr_transport when installed.
  const _fetch = (input, init) => {
    const t = window.__gofastr_transport;
    return typeof t === 'function' ? t(input, init) : fetch(input, init);
  };

  // Shared disclosure restore rule (open when holding active link, else sessionStorage).
  const _restoreDisclosure = (d) => {
    const k = d.getAttribute('data-hui-disclosure-persist');
    let s = null;
    try { s = d.querySelector('a[data-cui-activelink][aria-current="page"]') ? '1' : sessionStorage.getItem('gofastr.disclosure.' + encodeURIComponent(k)); } catch (_) {}
    if (k && (s === '1' || s === '0')) d.toggleAttribute('open', s === '1');
  };

  // Trusted Types pass-through policy (core/middleware.TrustedTypesPolicy) for HTML & script URL sinks.
  let _tp;
  try { _tp = trustedTypes.createPolicy('gofastr', { createHTML: String, createScriptURL: String }); } catch (_) {}
  const _html = (s) => _tp?.createHTML(s ?? '') ?? s;
  const _scriptURL = (u) => _tp?.createScriptURL(u) ?? u;

  // Public API: kernel members only; other fragments and demand modules extend via Object.assign.
  const _G = window.__gofastr = {
    /** Markup generation (matches runtime.MarkupVersion and nav.js X-Gofastr-Markup). */
    _markup: '2',
    _html,
    _scriptURL,
    _restoreDisclosure,
    /** Fetch through the host transport when installed. */
    fetch: _fetch,
    /** Global document state module (DOC_MANIFEST governed). */
    doc,
    say,
    formatNumber(n) {
      try { return n.toLocaleString(closestAttr(docEl, 'lang') || undefined); } catch (_) { return n.toLocaleString(); }
    },
    _lp,
    _unlocalize,
    _localeOf,

    _sameOrigin(u) {
      try { return new URL(String(u ?? ''), location.href).origin === location.origin; }
      catch (_) { return false; }
    },
    _originOK(u) {
      if (this._sameOrigin(u)) return true;
      console.warn('[gofastr] refused cross-origin fetch:', u);
      return false;
    },
    _title(r) {
      const t = r.headers.get('X-Gofastr-Title');
      try { return t ? decodeURIComponent(t) : document.title; } catch (_) { return t; }
    },

    /** Reject dangerous schemes on URL-bearing attributes (href/src/action/xlink:href/formaction).
        Allows http(s), mailto, tel, relative paths, anchors, and data:image/*; rejects
        javascript:, vbscript:, and other data: payloads (stripping all whitespace/C0 controls). */
    _isUnsafeSignalUrl(attr, value) {
      if (!['href', 'src', 'action', 'xlink:href', 'formaction'].includes(String(attr || '').toLowerCase())) return false;
      const trimmed = String(value || '').replace(/[\s\x00-\x1f]+/g, '').toLowerCase();
      if (trimmed.startsWith('javascript:') || trimmed.startsWith('vbscript:')) return true;
      return trimmed.startsWith('data:') && !trimmed.startsWith('data:image/');
    },

    /** Register event handlers for a component */
    register(id, ev) { handlers[id] = ev; },
    /** Trigger an event on a component */
    trigger(id, ev, p) { handlers[id]?.[ev]?.(p); },
    handlers,

    /** Get current path */
    get currentPath() { return currentPath; },
    _setCurrentPath(p) { currentPath = p; },
    _navAsk(o, go) { go(); },

    // State helpers
    getState(k, d) { return (own(state, k) ? state[k] : undefined) ?? d; },
    setState(k, v) { state[k] = v; },

    // DOM helpers
    updateText(s, t) { const e = _one(s); if (e) e.textContent = t; },
    updateHTML(s, h) { const e = _one(s); if (e) e.innerHTML = _html(h); },
    setAttr(s, a, v) { const e = _one(s); if (e) e.setAttribute(a, v); },
    getValue(s) { return _one(s)?.value ?? ''; },
    addClass(s, c) { _one(s)?.classList.add(c); },
    removeClass(s, c) { _one(s)?.classList.remove(c); },
    toggleClass(s, c) { _one(s)?.classList.toggle(c); },

    /** Fetch partial HTML from server and inject into selector (3xx refused). */
    async fetchPage(u, s) {
      if (!this._originOK(u)) return '';
      const r = await _fetch(u, { headers: { 'X-Gofastr-Partial': '1' }, redirect: 'error' }).catch(() => 0);
      if (!r || r.redirected) return '';
      const h = await r.text();
      if (s) { const e = _one(s); if (e) e.innerHTML = _html(h); }
      return h;
    },

    /** Sync all [data-bind] elements from current state */
    syncBindings() {
      _all('[data-bind]').forEach(e => {
        const k = e.getAttribute('data-bind');
        if (k && own(state, k) && state[k] !== undefined) e.value = state[k];
      });
    },

    /** Call a server action (compiled calls are rewritten to _serverActionFor). */
    async serverAction(a, p = {}) {
      console.error('[gofastr] serverAction("' + a + '") was not compiled; write it literally.');
      return this._serverActionFor('', a, p);
    },

    /** Call a server action for a specific component */
    async _serverActionFor(componentId, action, params = {}) {
      if (document.__fuiStaticDispatch) {
        _showNavToast(say('runtime.needs_server', 'Needs the Go server.'));
        return null;
      }
      const r = await _fetch(_lp('/__gofastr/action'), {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        redirect: 'error',
        body: JSON.stringify({ action, params, componentId, page: _unlocalize(location.pathname) }),
      }).catch(() => 0);
      if (r && r.ok && !r.redirected) {
        const res = await r.json();
        if (res.message) _G._toastOrFallback(res.message);
        return res;
      }
      return null;
    },

    loadCSS() {},

    // Component CSS loader (_pendingLinks + data-cui-style dedup; inserted before #cui-app-css).
    _pendingLinks: new Set(),
    _sheetLinks: new Map(),
    _sheetDone: new WeakSet(),
    loadComponentCSS(n) {
      if (!n || this._pendingLinks.has(n) || document.querySelector('link[data-cui-style="' + CSS.escape(n) + '"]')) return;
      const e = window.__gofastr_catalog?.[n];
      if (!e) return;
      this._pendingLinks.add(n);
      const l = document.createElement('link');
      l.rel = 'stylesheet';
      l.href = e.stylePath + (e.version ? (e.stylePath.indexOf('?') >= 0 ? '&' : '?') + 'v=' + e.version : '');
      l.setAttribute('data-cui-style', n);
      l.id = 'cui-css-' + n;
      l.onerror = () => { l.remove(); setTimeout(() => this._pendingLinks.delete(n), 3e3); };
      this._insertSheet(l);
    },
    _insertSheet(l) {
      const a = document.getElementById('cui-app-css');
      a ? a.before(l) : document.head.appendChild(l);
    },
    scanAndLoadCSS(r, ns) {
      const miss = [];
      r?.querySelectorAll?.('[data-cui-comp],[data-cui-scope]').forEach(({ dataset }) => {
        for (const n of [dataset.cuiComp, dataset.cuiScope]) {
          if (!n) continue;
          ns?.push(n);
          if (!this._pendingLinks.has(n) && !document.querySelector('link[data-cui-style="' + CSS.escape(n) + '"]') && window.__gofastr_catalog?.[n] && !miss.includes(n)) miss.push(n);
        }
      });
      if (miss.length > 1 && this._loadBundleCSS) this._loadBundleCSS(miss);
      else for (const n of miss) this.loadComponentCSS(n);
    },
    async _sheetsFor(r, ...ns) {
      if (document.querySelector('[data-cui-bundle-href]')) await new Promise((res) => { this.loadModule('fullbundle').then(res, res); setTimeout(res, 3e3); });
      this.scanAndLoadCSS(r, ns);
      const end = Date.now() + 3e3;
      for (;;) {
        const ls = new Set(), bs = [...document.querySelectorAll('link[data-cui-bundle]')];
        for (const n of ns) {
          const l = this._sheetLinks.get(n) || document.querySelector('link[data-cui-style="' + CSS.escape(n) + '"]') || bs.find((b) => b.dataset.cuiBundle.split(',').includes(n));
          if (l && !l.sheet && !this._sheetDone.has(l)) ls.add(l);
        }
        const rem = end - Date.now();
        if (!ls.size || rem <= 0) return;
        await Promise.all([...ls].map((l) => new Promise((res) => {
          l.addEventListener('load', res);
          l.addEventListener('error', res);
          setTimeout(res, rem);
        }).then(() => this._sheetDone.add(l))));
      }
    },
    _cssReady(s) {
      return this._sheetsFor(typeof s == 'string' ? new DOMParser().parseFromString(_html(s), 'text/html') : s);
    },
    _idleQueue: [],
    _idleFlushing: false,
    scheduleIdleLoads() {
      const c = window.__gofastr_catalog || {};
      for (const n in c) if (c[n].loadMode === 'prewarm') this._idleQueue.push(n);
      this._flushIdle();
    },
    _flushIdle() {
      if (this._idleFlushing || !this._idleQueue.length) return;
      this._idleFlushing = true;
      (window.requestIdleCallback || ((fn) => setTimeout(fn, 200)))(() => {
        try { this.loadComponentCSS(this._idleQueue.shift()); }
        finally { this._idleFlushing = false; this._flushIdle(); }
      });
    },

    formatInt: (n) => String(n),
    formatFloat: (n, d) => Number(n).toFixed(d),

    _widgets: {},
    _modalStack: [],
    loadedModules: {},
    loadModule,

    /** Focus candidates for initial focus and Tab containment (consumers pair with _isTabStop). */
    _focusSel: 'a[href],button:not([disabled]):not([aria-disabled="true"]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),summary,[tabindex]:not([tabindex="-1"])',
    _rendered: e => {
      if (e.closest('[inert]')) return false;
      if (e.checkVisibility) return e.checkVisibility({ visibilityProperty: true });
      if (!e.getClientRects().length || getComputedStyle(e).visibility !== 'visible' || e.closest('details:not([open])>:not(summary:first-of-type)')) return false;
      for (let a = e.parentElement; a; a = a.parentElement) if (getComputedStyle(a).contentVisibility === 'hidden') return false;
      return true;
    },
    _isTabStop: e => e.tabIndex >= 0 && !e.matches(':disabled') && _G._rendered(e),
    _firstStop: r => [...r.querySelectorAll(_G._focusSel)].find(_G._isTabStop),
    /** Show el as a manual popover in the top layer; drops popover attr on refusal. */
    _raise(el) {
      el.setAttribute('popover', 'manual');
      try { el.showPopover(); return true; } catch (_) { el.removeAttribute('popover'); }
    },

    _navHooks: {},
    _navEpoch: 0,
    _navBase: null,
    _navShown: false,

    async openWidget(n, o) {
      await this.loadModule('widgets');
      return this.openWidget(n, o);
    },

    _dispatchToastHeader(h) {
      try { const p = JSON.parse(h); for (const c of Array.isArray(p) ? p : [p]) this._toastOrFallback(c); } catch (_) {}
    },

    _toastOrFallback(c) {
      const fb = () => { try { this._fallbackToast(c); } catch (_) {} };
      const run = () => { try { if (this.toast(c) != null) return; } catch (_) {} fb(); };
      if (this.toast) return Promise.resolve(run());
      if (!document?.createElement) return Promise.resolve();
      return this.loadModule('headless-feedback').then(run, fb);
    },

    // Minimal textContent-only fallback toast when headless-feedback cannot load or has no [data-cui-toast-stack].
    _fallbackToast(c) {
      if (typeof c === 'string') c = { title: c };
      if (!c?.title) return null;
      const mk = (tag, css, txt, a) => {
        const n = document.createElement(tag);
        if (css) n.style.cssText = css;
        if (txt != null) n.textContent = txt;
        for (const k in a) n.setAttribute(k, a[k]);
        return n;
      };
      const box = doc.singleton('cui-toast-fallback', () => mk('div', 'position:fixed;top:1rem;inset-inline-end:1rem;z-index:2147483600;display:grid;gap:.5rem;max-width:min(360px,100vw - 2rem)', null, { 'data-cui-toast-fallback': '', role: 'region', 'aria-label': say('runtime.notifications', 'Notifications') }));
      const el = mk('div', 'background:#1f2937;color:#fff;padding:12px 16px;border-radius:6px;font:.9rem system-ui;display:flex;gap:12px', null, { role: /^(warning|danger|error)$/.test(c.variant) ? 'alert' : 'status' });
      const t = mk('div', 'flex:1');
      t.appendChild(mk('strong', 'display:block', c.title));
      if (c.body) t.appendChild(mk('div', '', c.body));
      const d = mk('button', 'background:none;border:0;color:inherit;cursor:pointer', '×', { 'aria-label': say('runtime.dismiss_notification', 'Dismiss notification') });
      d.type = 'button';
      d.addEventListener('click', () => el.remove());
      el.append(t, d);
      box.appendChild(el);
      return el;
    },
  };
