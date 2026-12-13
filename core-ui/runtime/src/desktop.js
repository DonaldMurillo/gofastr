// GoFastr runtime module, desktop bridge
//
// The browser half of battery/desktop's typed bridge. Loaded on
// demand via __gofastr.loadModule('desktop'); like the ws module it
// has no DOM marker; the host injects window.__gofastr_desktop at
// document start, and the generated per-host bridge.js layers typed
// namespaces on top of `call`:
//
//   __gofastr.desktop.clipboard.writeText({text})  // -> Promise
//   __gofastr.desktop.on('menu_file_new', fn)    // native events
//
// In a plain browser __gofastr_desktop is absent, `available` is
// false, and every `call` rejects {code:'unsupported'} without a
// network request.
//
// Nothing here logs payloads. A listener that throws is reported with
// the event NAME only, never the payload.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  // Same anchored name class the server validates; checked before a
  // name can touch the URL (the loadModule name-gate posture in
  // boot.js: a "../../x" token must not normalize onto another route).
  const NAME = /^[a-z][A-Za-z0-9_]*$/;

  const available = () => !!window.__gofastr_desktop;

  function mkErr(code, message) {
    const e = new Error(message);
    e.code = code;
    return e;
  }
  // The id of the window this page lives in: the host marker's window
  // field, "main" when absent (the first window, or a plain browser).
  // Sent on every call so the server can tell which window is asking
  // (windows.broadcast excludes it, windows.self answers it). A claim
  // by the page, not an identity.
  const windowID = () => (window.__gofastr_desktop && window.__gofastr_desktop.window) || 'main';

  // The page's CSRF token, when the app ships one (the _csrf helper
  // shape from rpc.js). The desktop chokepoint defends itself without
  // it; forwarding keeps a BFF-posture app working unchanged.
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
  // WKWebView uses messageHandlers; WebView2 uses chrome.webview. In a
  // plain browser there is no native handler, so startDrag is a no-op.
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
  // windows. Delegated, so runtime-swapped islands keep working. Only a
  // primary press drags, and never one on a control inside the region
  // (or a data-cui-window-no-drag subtree): the native host takes the
  // mouse once the drag starts, so the control would never get its click.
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
  // transparency in WebKit). The shell pushes them through _dispatch
  // and the boot marker; the module mirrors them as documentElement
  // classes the desktop theme keys on.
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
  // dispatches after a swap; boot-embed uses the same event), and once
  // at load for the entry path. A claim like the window header: the
  // server keeps only the main window's report and validates it both
  // ways. Fire-and-forget; a rejected report is never worth a console
  // error.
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
  // frames. A listener that throws must not break the dispatch loop or
  // the caller.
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
  // loads, so the accessor below merges startDrag into whatever
  // arrives: app code sees one namespace before and after bridge.js.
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
