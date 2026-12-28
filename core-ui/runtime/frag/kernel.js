// kernel.js: always-present substrate (spec fragment `kernel`, boot class).
// Owns: doc state (DOC_MANIFEST), module loader, same-origin guards, CSS scanner,
// window.__gofastr creation, manifest reads, component-action dispatch helpers.
// Composed FIRST; every other fragment depends on it.

  // Global document state (`__gofastr.doc`). DOC_MANIFEST is mirrored by
  // runtime-contract.md and pinned by doc_manifest_test.go. lockScroll refcounts
  // by owner on <html> (never <body>, which breaks position:sticky). reattach()
  // restores body singletons if a full-shell swap replaced [data-cui-layout].
  const docEl = document.documentElement;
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
  try {
    const ua = navigator.userAgentData?.platform || navigator.platform || '';
    doc.setHtmlAttr('data-cui-os', /Mac|iPhone|iPad|iPod/.test(ua) ? 'mac' : 'other');
  } catch (_) {}

  const handlers = {};
  const state = {};
  let currentPath = location.pathname + location.search;

  // Hydrate routes, catalog, locales, and signal seed from CSP-safe inline JSON blocks.
  const _json = (t) => { try { return JSON.parse(t || 'null'); } catch (_) { return null; } };
  const _readInlineJSON = (id) => _json(document.getElementById(id)?.textContent);
  if (!window.__gofastr_routes) { const r = _readInlineJSON('gofastr-routes'); if (r) window.__gofastr_routes = r; }
  if (!window.__gofastr_catalog) { const c = _readInlineJSON('gofastr-catalog'); if (c) window.__gofastr_catalog = c; }
  if (!window.__gofastr_locales) { const l = _readInlineJSON('gofastr-locales'); if (l) window.__gofastr_locales = l; }
  if (!window.__gofastr_signals_seed) { const sg = _readInlineJSON('gofastr-signals'); if (sg) window.__gofastr_signals_seed = sg; }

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
  const formatNumber = (n) => {
    try { return n.toLocaleString(docEl.lang || undefined); } catch (_) { return n.toLocaleString(); }
  };
  const closestAttr = (el, attr) => {
    const node = _E('closest', el, `[${CSS.escape(attr)}]`);
    return _E('getAttribute', node, attr) ?? null;
  };
  const collectParams = (el) => {
    const attrs = typeof Element === 'function'
      ? (el instanceof Element ? Object.getOwnPropertyDescriptor(Element.prototype, 'attributes').get.call(el) : null)
      : el?.attributes;
    if (!attrs) return {};
    const params = {};
    for (const a of attrs) {
      if (a.name.startsWith('data-param-')) params[a.name.slice(11)] = a.value;
    }
    return params;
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
    formatNumber,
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
    register(id, events) { handlers[id] = events; },
    /** Trigger an event on a component */
    trigger(id, event, params) { handlers[id]?.[event]?.(params); },
    handlers,

    /** Get current path */
    get currentPath() { return currentPath; },
    _setCurrentPath(path) { currentPath = path; },
    _navAsk(o, go) { go(); },

    // State helpers
    getState(k, d) { return (own(state, k) ? state[k] : undefined) ?? d; },
    setState(k, v) { state[k] = v; },

    // DOM helpers
    updateText(s, t) { const e = document.querySelector(s); if (e) e.textContent = t; },
    updateHTML(s, h) { const e = document.querySelector(s); if (e) e.innerHTML = _html(h); },
    setAttr(s, a, v) { const e = document.querySelector(s); if (e) e.setAttribute(a, v); },
    getValue(s) { return document.querySelector(s)?.value ?? ''; },
    addClass(s, c) { document.querySelector(s)?.classList.add(c); },
    removeClass(s, c) { document.querySelector(s)?.classList.remove(c); },
    toggleClass(s, c) { document.querySelector(s)?.classList.toggle(c); },

    /** Fetch partial HTML from server and inject into selector (3xx refused). */
    async fetchPage(url, s) {
      if (!this._originOK(url)) return '';
      const r = await _fetch(url, { headers: { 'X-Gofastr-Partial': '1' }, redirect: 'error' }).catch(() => 0);
      if (!r || r.redirected) return '';
      const html = await r.text();
      if (s) {
        const el = document.querySelector(s);
        if (el) el.innerHTML = _html(html);
      }
      return html;
    },

    /** Sync all [data-bind] elements from current state */
    syncBindings() {
      document.querySelectorAll('[data-bind]').forEach(el => {
        const k = el.getAttribute('data-bind');
        if (k && own(state, k) && state[k] !== undefined) el.value = state[k];
      });
    },

    /** Call a server action (compiled calls are rewritten to _serverActionFor). */
    async serverAction(action, params = {}) {
      console.error('[gofastr] serverAction("' + action + '") was not compiled; write it literally.');
      return this._serverActionFor('', action, params);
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
    loadComponentCSS(name) {
      if (!name || this._pendingLinks.has(name)) return;
      if (document.querySelector('link[data-cui-style="' + CSS.escape(name) + '"]')) return;
      const e = window.__gofastr_catalog?.[name];
      if (!e) return;
      this._pendingLinks.add(name);
      const l = document.createElement('link');
      l.rel = 'stylesheet';
      l.href = e.stylePath + (e.version ? (e.stylePath.indexOf('?') >= 0 ? '&' : '?') + 'v=' + e.version : '');
      l.setAttribute('data-cui-style', name);
      l.id = 'cui-css-' + name;
      l.onerror = () => { l.remove(); setTimeout(() => this._pendingLinks.delete(name), 3e3); };
      this._insertSheet(l);
    },
    _insertSheet(l) {
      const app = document.getElementById('cui-app-css');
      app ? app.before(l) : document.head.appendChild(l);
    },
    scanAndLoadCSS(root, names) {
      const miss = [];
      root?.querySelectorAll?.('[data-cui-comp],[data-cui-scope]').forEach(({ dataset }) => {
        for (const n of [dataset.cuiComp, dataset.cuiScope]) {
          if (!n) continue;
          names?.push(n);
          if (!this._pendingLinks.has(n) &&
              !document.querySelector('link[data-cui-style="' + CSS.escape(n) + '"]') &&
              window.__gofastr_catalog?.[n] && !miss.includes(n)) {
            miss.push(n);
          }
        }
      });
      if (miss.length > 1 && this._loadBundleCSS) this._loadBundleCSS(miss);
      else for (const n of miss) this.loadComponentCSS(n);
    },
    async _sheetsFor(root, ...names) {
      if (document.querySelector('[data-cui-bundle-href]')) await new Promise((r) => { this.loadModule('fullbundle').then(r, r); setTimeout(r, 3000); });
      this.scanAndLoadCSS(root, names);
      const end = Date.now() + 3000;
      for (;;) {
        const links = new Set(), bundles = [...document.querySelectorAll('link[data-cui-bundle]')];
        for (const n of names) {
          const l = this._sheetLinks.get(n) ||
            document.querySelector('link[data-cui-style="' + CSS.escape(n) + '"]') ||
            bundles.find((b) => b.dataset.cuiBundle.split(',').includes(n));
          if (l && !l.sheet && !this._sheetDone.has(l)) links.add(l);
        }
        const rem = end - Date.now();
        if (!links.size || rem <= 0) return;
        await Promise.all([...links].map((l) => new Promise((r) => {
          l.addEventListener('load', r);
          l.addEventListener('error', r);
          setTimeout(r, rem);
        }).then(() => this._sheetDone.add(l))));
      }
    },
    _cssReady(src) {
      return this._sheetsFor(typeof src == 'string' ? new DOMParser().parseFromString(_html(src), 'text/html') : src);
    },
    _idleQueue: [],
    _idleFlushing: false,
    scheduleIdleLoads() {
      const cat = window.__gofastr_catalog || {};
      for (const n in cat) if (cat[n].loadMode === 'prewarm') this._idleQueue.push(n);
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
    _rendered: el => {
      if (el.closest('[inert]')) return false;
      if (el.checkVisibility) return el.checkVisibility({ visibilityProperty: true });
      if (!el.getClientRects().length || getComputedStyle(el).visibility !== 'visible' || el.closest('details:not([open])>:not(summary:first-of-type)')) return false;
      for (let a = el.parentElement; a; a = a.parentElement) if (getComputedStyle(a).contentVisibility === 'hidden') return false;
      return true;
    },
    _isTabStop: el => el.tabIndex >= 0 && !el.matches(':disabled') && _G._rendered(el),
    _firstStop: root => [...root.querySelectorAll(_G._focusSel)].find(_G._isTabStop),
    /** Show el as a manual popover in the top layer; drops popover attr on refusal. */
    _raise(el) {
      el.setAttribute('popover', 'manual');
      try { el.showPopover(); return true; } catch (_) { el.removeAttribute('popover'); }
    },

    _navHooks: {},
    _navEpoch: 0,
    _navBase: null,
    _navShown: false,

    async openWidget(name, opts) {
      await this.loadModule('widgets');
      return this.openWidget(name, opts);
    },

    _dispatchToastHeader(h) {
      let arr;
      try { const p = JSON.parse(h); arr = Array.isArray(p) ? p : [p]; } catch (_) { return; }
      for (const c of arr) this._toastOrFallback(c);
    },

    _toastOrFallback(cfg) {
      const fb = () => { try { this._fallbackToast(cfg); } catch (_) {} };
      const run = () => { try { if (this.toast(cfg) != null) return; } catch (_) {} fb(); };
      if (this.toast) return Promise.resolve(run());
      if (!document?.createElement) return Promise.resolve();
      return this.loadModule('headless-feedback').then(run, fb);
    },

    // Minimal textContent-only fallback toast when headless-feedback cannot load or has no [data-cui-toast-stack].
    _fallbackToast(cfg) {
      if (typeof cfg === 'string') cfg = { title: cfg };
      if (!cfg?.title) return null;
      const box = doc.singleton('cui-toast-fallback', () => {
        const c = document.createElement('div');
        c.setAttribute('data-cui-toast-fallback', '');
        c.setAttribute('role', 'region');
        c.setAttribute('aria-label', say('runtime.notifications', 'Notifications'));
        c.style.cssText = 'position:fixed;top:1rem;inset-inline-end:1rem;z-index:2147483600;display:grid;gap:.5rem;max-width:min(360px,100vw - 2rem)';
        return c;
      });
      const mk = (tag, css, txt) => {
        const n = document.createElement(tag);
        n.style.cssText = css;
        if (txt != null) n.textContent = txt;
        return n;
      };
      const el = mk('div', 'background:#1f2937;color:#fff;padding:12px 16px;border-radius:6px;font:.9rem system-ui;display:flex;gap:12px');
      el.setAttribute('role', /^(warning|danger|error)$/.test(cfg.variant) ? 'alert' : 'status');
      const t = mk('div', 'flex:1');
      t.appendChild(mk('strong', 'display:block', cfg.title));
      if (cfg.body) t.appendChild(mk('div', '', cfg.body));
      const d = mk('button', 'background:none;border:0;color:inherit;cursor:pointer', '×');
      d.type = 'button';
      d.setAttribute('aria-label', say('runtime.dismiss_notification', 'Dismiss notification'));
      d.addEventListener('click', () => el.remove());
      el.append(t, d);
      box.appendChild(el);
      return el;
    },
  };
