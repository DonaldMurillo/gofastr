// GoFastr embed loader: the only GoFastr code that runs on a customer's page.
(() => {
  'use strict';
  const PROTO = 'gofastr-embed/1';

  // The app origin comes from THIS script's own src, which is the one thing on
  // the page we can trust to point at the app: the customer copied it from us.
  function originOf(src) {
    try { return new URL(src, location.href).origin; } catch (_) { return null; }
  }

  function mount(opts) {
    const origin = opts.origin;
    const surface = opts.surface;
    const token = opts.token;
    const target = opts.target;
    if (!origin || !surface || !token || !target) return null;

    // Mount once per target. A double-mounted loader would create a second
    // frame and exchange the SAME single-use nonce twice; the server makes
    if (target.__gofastrEmbed) return target.__gofastrEmbed;

    const frame = document.createElement('iframe');
    // The customer's brand tokens ride in the URL, not the handshake, so the
    // frame links the right stylesheet in its FIRST response instead of
    let src = origin + '/__gofastr/embed/' + encodeURIComponent(surface);
    // A dynamic surface's app path ("/reports/42") follows its name,
    // each segment encoded (/__gofastr/embed/report/reports/42); the
    if (opts.path) src += opts.path.split('/').map(encodeURIComponent).join('/');
    // customer + theme ride in the URL so the shell's FIRST response is right
    // (the right frame-ancestors list for an OriginSource, the right
    const q = [];
    if (opts.customer) q.push('customer=' + encodeURIComponent((opts.customer + '').slice(0, 256)));
    if (opts.theme) q.push('theme=' + encodeURIComponent(opts.theme));
    if (q.length) src += '?' + q.join('&');
    frame.src = src;
    // The loader runs on the customer's page, where no runtime and so no
    // say() exists; opts.title is how the snippet names the frame in its
    //gofastr:allow(runtimeprose) customer-page loader, no runtime; opts.title localizes
    frame.title = opts.title || ('Embedded ' + surface);
    // Scripts run the handshake/runtime; same-origin keeps app fetches and
    // storage on the app origin. No other capability is needed: in particular,
    frame.setAttribute('sandbox', 'allow-scripts allow-same-origin allow-popups allow-popups-to-escape-sandbox');
    frame.style.cssText = 'display:block;width:100%;border:0;';
    frame.style.height = (opts.height || 150) + 'px';
    // The nonce travels by postMessage, never in the URL, but the frame's URL
    // still names the surface, keep it out of the app's own logs' Referer.
    frame.setAttribute('referrerpolicy', 'no-referrer');
    frame.setAttribute('scrolling', 'no');
    if (opts.className) frame.className = opts.className;

    // Watchdog for the failures the frame cannot report, because in these the
    // frame document never runs script at all:
    //   - the customer's own CSP blocks frame-src
    let ready = false;
    const watchdog = setTimeout(() => {
      if (ready) return;
      const detail = { type: 'error', code: 'no-ready' };
      if (typeof opts.onError === 'function') opts.onError(detail);
      console.warn('[gofastr/embed] surface "' + surface + '" never loaded. ' +
        'Most often the page origin (' + location.origin + ') is not in the ' +
        "surface's allowed origins.");
    }, 20000);

    const onMessage = (e) => {
      if (e.source !== frame.contentWindow) return;
      if (e.origin !== origin) return;
      const d = e.data;
      if (!d || d.proto !== PROTO) return;
      if (d.type === 'ready') {
        ready = true;
        clearTimeout(watchdog);
        // Answer EVERY ready, not just the first.
        frame.contentWindow.postMessage({ proto: PROTO, type: 'token', token: token }, origin);
      } else if (d.type === 'height') {
        // Clamp. The frame is our own origin, but the host page is not ours to
        // break, a bad measurement should shrink an embed, never blow out the
        const h = Number(d.height);
        if (Number.isFinite(h) && h > 0) frame.style.height = Math.min(Math.ceil(h), 20000) + 'px';
      } else if (d.type === 'error' || d.type === 'expired') {
        if (typeof opts.onError === 'function') opts.onError(d);
      }
    };
    window.addEventListener('message', onMessage);


    target.appendChild(frame);
    const handle = {
      frame: frame,
      destroy() {
        // A torn-down embed reports nothing more, its watchdog included.
        clearTimeout(watchdog);
        window.removeEventListener('message', onMessage);
        frame.remove();
        delete target.__gofastrEmbed;
      },
    };
    target.__gofastrEmbed = handle;
    return handle;
  }

  // Auto-mount from the script tag's data-* attributes.
  const self = document.currentScript;
  if (self) try {
    const origin = originOf(self.src);
    const sel = self.getAttribute('data-target');
    let target = null;
    if (sel) {
      target = document.querySelector(sel);
    } else if (self.__gofastrMounted) {
      // Mount once per SCRIPT TAG too, not only per target element. Without a
      // data-target each execution creates a FRESH container, so the
      target = null;
    } else {
      self.__gofastrMounted = true;
      // No target: insert a container where the tag sits. document.currentScript
      // is only meaningful during synchronous execution, so this runs now.
      target = document.createElement('div');
      self.parentNode.insertBefore(target, self);
    }
    if (!target) {
      // A selector that matches nothing is the most common integration
      // mistake, and it is silent otherwise: no frame, no error, no clue.
      console.warn('[gofastr/embed] data-target "' + sel + '" matched no element');
    } else {
      const surface = self.getAttribute('data-surface');
      const token = self.getAttribute('data-token');
      // Name the missing attribute. A snippet whose template rendered an empty
      // data-token, the variable was misspelled, or minting failed server-side,
      if (!surface || !token) {
        console.warn('[gofastr/embed] missing ' +
          (!surface ? 'data-surface' : 'data-token') +
          ' — the snippet needs both, and data-token must be a freshly minted nonce');
      }
      mount({
        origin: origin,
        surface: surface,
        token: token,
        target: target,
        height: Number(self.getAttribute('data-height')) || 0,
        className: self.getAttribute('data-class') || '',
        title: self.getAttribute('data-title') || '',
        theme: self.getAttribute('data-theme') || '',
        customer: self.getAttribute('data-customer') || '',
        path: self.getAttribute('data-path'),
        // The auto-mount path had no error surface at all: onError was reachable
        // only through the programmatic API, so every failure inside the frame
        onError: (d) => {
          console.warn('[gofastr/embed] surface "' + surface + '" ' +
            (d && d.type === 'expired' ? 'credential expired' : 'failed to load') +
            (d && d.code ? ': ' + d.code : ''));
        },
      });
    }
  } catch (e) {
    // This runs on someone else's page. A malformed data-target selector
    // throws from querySelector, and a tag with no parent throws from
    console.warn('[gofastr/embed] loader failed to auto-mount', e);
  }

  // Programmatic mounting, for hosts that render their page after this script
  // loads. Same code path, there is no second implementation to drift.
  window.GoFastrEmbed = {
    mount(opts) {
      const target = typeof opts.target === 'string' ? document.querySelector(opts.target) : opts.target;
      // A copy of the caller's options (mount reads only the keys it
      // knows), with the origin defaulted and the target resolved.
      return mount(Object.assign({}, opts, {
        origin: opts.origin || (self ? originOf(self.src) : null),
        target: target,
      }));
    },
  };
})();
