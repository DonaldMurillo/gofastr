// A shared page is one copy for every visitor, so it carries no session, no
// CSRF token and no stream address. This script, ahead of the runtime, asks
// /__gofastr/visitor for them once, the first time the page needs one:
// before the runtime's first request, before a native form posts, or at
// once on a page that takes pushes (data-cui-visitor="stream").
(() => {
  'use strict';
  const own = (name) => document.currentScript?.getAttribute(name) || '';
  const needs = own('data-cui-visitor').split(' ');
  const widgets = own('data-cui-visitor-widgets') || '[]';
  const host = window.__gofastr_transport;
  const hostFetch = (u, i) => ((window.__gofastr && window.__gofastr.fetch) || fetch)(u, i);
  // Sends below hold. The slot is as it was before hold for the length of the
  // call, or the runtime's fetch would hand the request back to hold.
  const send = (input, init) => {
    if (typeof host == 'function') return host(input, init);
    const slot = window.__gofastr_transport;
    window.__gofastr_transport = host;
    try { return hostFetch(input, init); } finally { window.__gofastr_transport = slot; }
  };
  const meta = (name) => document.querySelector('meta[name="' + CSS.escape(name) + '"]');

  let asked = null;
  const visitor = () => asked ||= send('/__gofastr/visitor', { cache: 'no-store', credentials: 'same-origin' })
    .then((r) => {
      if (!r.ok || r.redirected) throw new Error('visitor: ' + r.status);
      return r.json();
    })
    .then((v) => {
      if (v.csrf && !meta('csrf-token')) {
        const m = document.createElement('meta');
        m.name = 'csrf-token';
        m.content = v.csrf;
        document.head.append(m);
      }
      const sse = meta('gofastr-sse');
      if (v.sse && sse && !sse.content) {
        sse.content = v.sse;
        // The stream module may have looked already and found no address.
        window.__gofastr?._moduleScanners?.sse?.(document);
      }
      if (window.__gofastr_transport === hold) window.__gofastr_transport = host;
      return v;
    })
    // The request that asked still goes out, and the next one asks again.
    .catch(() => { asked = null; return {}; });

  const hold = async (input, init) => {
    const url = new URL(input?.url || input, location.href);
    if (url.origin !== location.origin) return send(input, init);
    const headers = new Headers(init?.headers || input?.headers);
    if (needs.includes('no-widgets') && headers.has('X-Gofastr-Widget-Discovery')) {
      return new Response(widgets, { headers: { 'Content-Type': 'application/json', 'X-Gofastr-Widgets-Global': '1' } });
    }
    const { csrf } = await visitor();
    const method = (init?.method || input?.method || 'GET').toUpperCase();
    if (csrf && method != 'GET' && method != 'HEAD' && !headers.has('X-CSRF-Token')) headers.set('X-CSRF-Token', csrf);
    // A Headers object marks a write the live module has already dressed.
    return send(input, { ...init, headers });
  };
  window.__gofastr_transport = hold;

  // A native form was rendered without its hidden token. It posts once more
  // with one, after every other submit listener has had its say.
  const cleared = new WeakSet();
  window.addEventListener('submit', (e) => {
    const form = e.target;
    const by = e.submitter;
    const attr = (name) => by?.getAttribute('form' + name) || form.getAttribute(name) || '';
    if (e.defaultPrevented || cleared.delete(form) || attr('method').toLowerCase() != 'post' ||
      form.querySelector('input[name="_csrf"]') ||
      new URL(attr('action') || location.href, location.href).origin != location.origin) return;
    e.preventDefault();
    visitor().then(({ csrf }) => {
      if (csrf) {
        const field = document.createElement('input');
        field.type = 'hidden';
        field.name = '_csrf';
        field.value = csrf;
        form.append(field);
      }
      cleared.add(form);
      HTMLFormElement.prototype.requestSubmit.call(form, by);
    });
  });

  if (needs.includes('stream')) visitor();
})();
