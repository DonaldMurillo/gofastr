// boot-embed.js: frame side of an embedded surface (ships ONLY in `embed` composition).
// Owns: postMessage nonce handshake, grant exchange/refresh, authenticated content fetch,
// root-extent height reporting, same-origin fetch grant injection, and link/form/history guards.
  (() => {
    const meta = document.querySelector('meta[name="gofastr-embed"]');
    if (!meta) return;

    const cfg = _json(meta.getAttribute('content'));
    if (!cfg || !cfg.surface || !cfg.content || !cfg.exchange) return;

    const root = document.getElementById('gofastr-embed-root');
    const PROTO = 'gofastr-embed/1';
    const REQUEST_TIMEOUT_MS = 15000;

    let parentOrigin = null, grant = null, refreshTimer = null, refreshFailures = 0, started = false;

    const fail = (code, detail) => {
      if (root) {
        root.setAttribute('data-cui-embed-state', 'error');
        root.textContent = say('runtime.embed_failed', 'This panel could not load. Error: {{code}}.', { code });
      }
      post({ type: 'error', code });
      console.warn('[gofastr/embed] ' + code, detail || '');
    };

    // Keep the dead grant so subsequent requests fail closed with 401 rather than running anonymously.
    const expire = () => {
      if (root) root.setAttribute('data-cui-embed-state', 'expired');
      post({ type: 'expired' });
      console.warn('[gofastr/embed] grant expired — reload the host page for a fresh nonce');
    };

    function post(msg) {
      if (window.parent === window) return;
      msg.proto = PROTO;
      const target = parentOrigin || (msg.type === 'ready' ? '*' : null);
      if (!target) return;
      try { window.parent.postMessage(msg, target); } catch (_) {}
    }

    async function withDeadline(fn) {
      const controller = new AbortController();
      const timeout = setTimeout(() => controller.abort(), REQUEST_TIMEOUT_MS);
      try {
        return await fn(controller.signal);
      } finally {
        clearTimeout(timeout);
      }
    }

    // Measure root's own bounding box (never document/viewport, which would feedback-ratchet).
    let heightPending = false, lastHeight = -1;
    function sendHeight() {
      if (!root) return;
      const rect = root.getBoundingClientRect();
      const h = Math.ceil(rect.height + rect.top + scrollY);
      if (h === lastHeight) return;
      lastHeight = h;
      post({ type: 'height', height: h });
    }
    function reportHeight() {
      if (heightPending) return;
      heightPending = true;
      requestAnimationFrame(() => { heightPending = false; sendHeight(); });
    }

    addEventListener('message', (e) => {
      if (e.source !== window.parent) return;
      const d = e.data;
      if (!d || d.proto !== PROTO || d.type !== 'token') return;
      if (started) return;
      started = true;
      parentOrigin = e.origin;
      exchange(String(d.token || ''));
    });

    async function exchange(token) {
      if (!token) return fail('no-token');
      try {
        const { r, body } = await withDeadline(async (signal) => {
          const r = await fetch(cfg.exchange, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            credentials: 'omit',
            redirect: 'error',
            signal: signal,
            body: JSON.stringify({ token, origin: parentOrigin }),
          });
          return { r, body: r.ok ? await r.json() : null };
        });
        if (!r.ok) return fail('exchange-failed', r.status);
        applyGrant(body);
        await loadContent();
      } catch (err) {
        fail('exchange-error', err);
      }
    }

    function applyGrant(body) {
      grant = body?.grant ? String(body.grant) : null;
      refreshFailures = 0;
      clearTimeout(refreshTimer);
      refreshTimer = null;
      if (!grant || !cfg.refresh) return;
      const ms = Number(body.expires_in_ms);
      if (!Number.isFinite(ms) || ms <= 0) return;
      const delay = Math.min(Math.max(Math.floor(ms * 0.8), 5000), 0x7fffffff);
      refreshTimer = setTimeout(refresh, delay);
    }

    async function refresh() {
      if (!grant) return;
      try {
        const { r, body } = await withDeadline(async (signal) => {
          const r = await fetch(cfg.refresh, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json', 'X-Gofastr-Embed': grant },
            credentials: 'omit',
            redirect: 'error',
            signal: signal,
          });
          return { r, body: r.ok ? await r.json() : null };
        });
        if (r.status === 401 || r.status === 403) return expire();
        if (!r.ok) throw new Error('refresh failed: ' + r.status);
        applyGrant(body);
      } catch (_) {
        if (++refreshFailures > 4) return expire();
        refreshTimer = setTimeout(refresh, 15000 * refreshFailures + Math.floor(Math.random() * 5000));
      }
    }

    async function loadContent() {
      if (!root) return fail('no-root');
      try {
        const { r, html } = await withDeadline(async (signal) => {
          const r = await fetch(cfg.content, {
            headers: { 'X-Gofastr-Embed': grant || '' },
            credentials: 'omit',
            redirect: 'error',
            signal: signal,
          });
          return { r, html: r.ok ? await r.text() : '' };
        });
        if (!r.ok) return fail('content-failed', r.status);
        if (_G._cssReady) await _G._cssReady(html);
        root.innerHTML = _html(html);
        root.setAttribute('data-cui-embed-state', 'ready');
        _G.scanAndLoadCSS(root);
        _G.scheduleIdleLoads();
        const surfacePath = cfg.path || location.pathname;
        dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path: surfacePath, prevPath: surfacePath, cached: false } }));
        sendHeight();
      } catch (err) {
        fail('content-error', err);
      }
    }

    // Inject grant on every same-origin fetch, omit cookies, and refuse 3xx (prevents grant leakage).
    const _fetch = window.fetch.bind(window);
    window.fetch = (input, init) => {
      if (!grant) return _fetch(input, init);
      let url;
      try { url = new URL(input?.url || String(input), location.href); } catch (_) { return _fetch(input, init); }
      if (url.origin !== location.origin) return _fetch(input, init);
      const opts = Object.assign({}, init);
      const headers = new Headers(opts.headers || input?.headers || undefined);
      headers.set('X-Gofastr-Embed', grant);
      opts.headers = headers;
      opts.credentials = 'omit';
      opts.redirect = 'error';
      return _fetch(input, opts);
    };

    // Neuter navigate() and history writes so modules cannot break out of or pollute the host frame.
    try {
      _G.navigate = (path) => console.warn('[gofastr/embed] ignored navigation to ' + path + ' — an embedded surface cannot leave its own screen');
    } catch (_) {}
    try {
      for (const name of ['pushState', 'replaceState']) {
        const original = history[name];
        history[name] = function () {
          console.warn('[gofastr/embed] ignored history.' + name + " — an embedded frame shares the host page's history");
        };
        history[name].__gofastrOriginal = original;
      }
    } catch (_) {}

    function showBlockedNavigation(kind, destination) {
      const code = kind + '-navigation-blocked';
      if (root) {
        let notice = document.getElementById('gofastr-embed-navigation-error');
        if (!notice) {
          notice = document.createElement('p');
          notice.id = 'gofastr-embed-navigation-error';
          notice.setAttribute('role', 'alert');
          root.prepend(notice);
        }
        notice.textContent = kind === 'link'
          ? say('runtime.embed_no_links', 'This panel cannot open links.')
          : say('runtime.embed_no_forms', 'This panel cannot submit this form.');
      }
      post({ type: 'error', code });
      console.warn('[gofastr/embed] ' + code + ': ' + destination);
    }

    function blockLinkNavigation(e) {
      const link = e.target?.closest?.('a[href]');
      const href = link?.getAttribute('href');
      if (!href || href[0] === '#') return;
      e.preventDefault();
      if (link.target === '_blank') { window.open(href, '_blank', 'noopener'); return; }
      showBlockedNavigation('link', href);
    }

    function blockFormNavigation(e) {
      const form = e.target;
      if (!form || !_isF(form)) return;
      const enctype = (_E('getAttribute', form, 'enctype') || '').toLowerCase();
      const target = _E('closest', form, '[data-action-type="submit"], [data-action-submit]');
      if (_E('hasAttribute', form, 'data-cui-rpc') ||
          _E('hasAttribute', form, 'data-cui-spa') ||
          (target && (_E('getAttribute', target, 'data-action-submit') || _E('getAttribute', target, 'data-action')) &&
            (closestAttr(form, 'data-component') ?? closestAttr(form, 'data-widget'))) ||
          enctype === 'application/json') return;
      e.preventDefault();
      showBlockedNavigation('form', _E('getAttribute', form, 'action') || '');
    }

    window.addEventListener('click', blockLinkNavigation, true);
    window.addEventListener('submit', blockFormNavigation, true);

    if (window.parent === window) { fail('not-framed'); return; }
    if (typeof ResizeObserver === 'function' && root) new ResizeObserver(reportHeight).observe(root);
    addEventListener('load', reportHeight);
    setTimeout(() => { if (!started) fail('no-token-timeout'); }, REQUEST_TIMEOUT_MS);
    post({ type: 'ready', surface: cfg.surface });
  })();
