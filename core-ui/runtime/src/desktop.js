// GoFastr runtime module, desktop bridge
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  // Same anchored name class the server validates; checked before a
  // name can touch the URL (the loadModule name-gate posture in
  const NAME = /^[a-z][A-Za-z0-9_]*$/;

  const available = () => !!window.__gofastr_desktop;

  function mkErr(code, message) {
    const e = new Error(message);
    e.code = code;
    return e;
  }
  // The id of the window this page lives in: the host marker's window
  // field, "main" when absent (the first window, or a plain browser).
  const windowID = () => (window.__gofastr_desktop && window.__gofastr_desktop.window) || 'main';

  // The page's CSRF token, when the app ships one (the _csrf helper
  // shape from rpc.js). The desktop chokepoint defends itself without
  function csrf(headers) {
    const token = document.querySelector('meta[name="csrf-token"]')?.content;
    if (token) headers['X-CSRF-Token'] = token;
    headers['X-Gofastr-Window'] = windowID();
    return headers;
  }

  function call(cap, method, input) {
    return new Promise((resolve, reject) => {
      if (!available()) return reject(mkErr('unsupported', 'desktop host is not available'));
      if (!NAME.test(cap) || !NAME.test(method)) {
        return reject(mkErr('invalid_input', 'invalid capability or method name'));
      }
      NS.fetch('/__gofastr/desktop/call/' + cap + '/' + method, {
        method: 'POST',
        headers: csrf({ 'Content-Type': 'application/json' }),
        body: JSON.stringify(input ?? {}),
        credentials: 'same-origin',
        redirect: 'error'
      }).then((res) =>
        res.text().then((text) => {
          let body = null;
          try { body = text ? JSON.parse(text) : null; } catch (_) { body = null; }
          // A followed 3xx answered for another URL: neither its result
          // nor its error is this call's.
          if (res.redirected) body = null;
          if (res.ok && body && body.ok) return resolve(body.result);
          const err = body && body.error;
          reject(mkErr(err?.code || 'internal', err?.message || 'internal error'));
        })
      ).catch(() => reject(mkErr('internal', 'internal error')));
    });
  }

  // A borderless or unified-title window drags through the page. The
  // request rides a WebView script message channel, not the HTTP bridge.
  const DRAG_MSG = '{"type":"drag"}';
  function startDrag() {
    const w = window.webkit;
    const h = w && w.messageHandlers && w.messageHandlers.gofastr;
    if (h) try { h.postMessage(DRAG_MSG); } catch (_) { /* handler gone */ }
    else {
      const webview = window.chrome && window.chrome.webview;
      if (webview && webview.postMessage) try { webview.postMessage(DRAG_MSG); } catch (_) { /* handler gone */ }
    }
  }

  // Mousedown on an element carrying data-cui-window-drag, or inside
  // one, starts a window drag: the drag-handle pattern for borderless
  // Attributes: data-cui-window-no-drag.
  const NO_DRAG = 'button,input,select,textarea,a[href],[contenteditable]:not([contenteditable="false"]),[data-cui-window-no-drag]';
  if (typeof document !== 'undefined' && document.addEventListener) {
    document.addEventListener('mousedown', (e) => {
      const t = e.target;
      const r = e.button === 0 && t && t.closest && t.closest('[data-cui-window-drag]');
      const c = r && t.closest(NO_DRAG);
      if (r && !(c && r.contains(c))) startDrag();
    });
  }

  // Window activity and Reduce Transparency, the two signals CSS
  // cannot see (no window-activity query, no prefers-reduced-
  const html = () => document.documentElement;
  function setClass(name, on) {
    const el = html();
    if (el) el.classList.toggle(name, on);
  }
  if (available() && window.__gofastr_desktop.reduceTransparency) {
    setClass('desktop-reduce-transparency', true);
  }
  function chromeEvent(name, payload) {
    const p = payload || {};
    if (name === 'reduce_transparency') setClass('desktop-reduce-transparency', !!p.on);
    else if (p.id === windowID()) {
      if (name === 'window_focus') setClass('desktop-inactive', false);
      else if (name === 'window_blur') setClass('desktop-inactive', true);
    }
  }

  // The relaunch redirect: report where the page is after every
  // client-side navigation (the gofastr:navigate event the router
  function reportPath(p) {
    if (available() && typeof p === 'string' && p.charAt(0) === '/') {
      call('window', 'setPath', { path: p }).catch(() => {});
    }
  }
  reportPath(location.pathname + location.search);
  window.addEventListener('gofastr:navigate', (e) => {
    reportPath((e.detail && e.detail.path) || location.pathname + location.search);
  });

  // Native events arrive through _dispatch (Window.Eval from the Go
  // side), never through the SSE bus: sse.js only carries island
  const listeners = new Map();
  function on(name, fn) {
    if (typeof fn !== 'function') return;
    let set = listeners.get(name);
    if (!set) { set = new Set(); listeners.set(name, set); }
    set.add(fn);
  }
  function off(name, fn) {
    const set = listeners.get(name);
    if (set) set.delete(fn);
  }
  function _dispatch(name, payload) {
    chromeEvent(name, payload);
    const set = listeners.get(name);
    if (!set) return;
    for (const fn of Array.from(set)) {
      try { fn(payload); } catch (_) { console.error('desktop listener failed', name); }
    }
  }

  NS.desktop = {
    // A boolean, read on each access: a function here would pass every
    // `if (desktop.available)` guard in a plain browser.
    get available() { return available(); },
    // The id of the window this page lives in ("main" when the marker
    // carries none).
    windowID: windowID(),
    call,
    on,
    off,
    _dispatch,
    // Set by the generated bridge.js once it loads.
    manifest: null
  };

  // The window namespace. The generated bridge.js REPLACES
  // NS.desktop['window'] with the typed capability methods once it
  let winNS = { startDrag };
  Object.defineProperty(NS.desktop, 'window', {
    configurable: true,
    enumerable: true,
    get() { return winNS; },
    set(v) {
      winNS = (v && typeof v === 'object') ? Object.assign(v, { startDrag }) : { startDrag };
    }
  });
  (NS.loadedModules ||= {}).desktop = true;
})();
