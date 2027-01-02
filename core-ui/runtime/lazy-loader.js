// GoFastr lazy runtime loader: defers runtime/hydration scripts until a trigger fires,
// capturing and replaying pre-hydration interactions in FIFO order (jsaction-inspired).
(() => {
  'use strict';
  const D = document, W = window, el = D.currentScript;
  if (!el) return;
  const mode = el.getAttribute('data-cui-lazy') || '';
  if (!/^(interaction|hover|visible|idle)$/.test(mode)) return;

  const rootID = el.getAttribute('data-cui-hydration-root') || '';
  // Fail-closed: only same-origin /__gofastr/*.js paths with no traversal segments.
  const OK = /^\/__gofastr\/[A-Za-z0-9_-]+(?:\/[A-Za-z0-9_-]+)*\.js(?:\?[^"'<>#\s]*)?$/;
  const srcs = (el.getAttribute('data-cui-lazy-scripts') || '').trim().split(/\s+/).filter((u) => {
    if (!OK.test(u)) return false;
    try { return new URL(u, location.href).origin === location.origin; } catch (_) { return false; }
  });
  if (!srcs.length) return;

  let _tp = W.__gofastr_tp;
  if (!_tp?.createHTML || !_tp?.createScriptURL) {
    try { _tp = W.__gofastr_tp = trustedTypes.createPolicy('gofastr', { createHTML: String, createScriptURL: String }); } catch (_) {}
  }
  const _scriptURL = (u) => _tp?.createScriptURL(u) ?? u;

  const EP = Element.prototype;
  const isEl = (n) => typeof Element === 'function' && n instanceof Element;
  const asEl = (n) => (isEl(n) ? n : n?.parentElement || null);
  const cl = (n, s) => { const e = asEl(n); return e && s ? EP.closest.call(e, s) : null; };
  const conn = (n) => { try { return Object.getOwnPropertyDescriptor(Node.prototype, 'isConnected').get.call(n); } catch (_) { return !!n?.isConnected; } };
  const json = (id) => { try { return JSON.parse(D.getElementById(id)?.textContent || 'null'); } catch (_) { return null; } };
  const behs = () => (rootID ? json('gofastr-root-behaviors') : (W.__gofastr_behaviors || json('gofastr-behaviors'))) || {};
  const inSc = (sc, n) => !!n && (sc === D || sc === n || sc.contains(n));
  const hasHUI = (n, sc) => {
    for (; n && inSc(sc, n); n = n.parentElement) {
      if (n.attributes) for (const a of n.attributes) if (a.name.startsWith('data-hui-')) return n;
    }
    return null;
  };

  const at = (p, s) => s.split(' ').map((k) => '[' + p + k + ']').join(',');
  const ACT = '[data-cui-rpc],[data-kiln-tool],[data-action]';
  const ROLES = '[role="tab"],[role="menuitem"],[role="option"]';
  const CSEL = ACT + ',' + at('data-cui-', 'signal-set signal-inc signal-toggle open toast confirm dropdown popover-trigger') + ',[data-fui-lightbox]';
  const CTL = ROLES + ',button,summary,[role="button"],[role="switch"],[role="checkbox"],[role="radio"],[data-hui-table-row-click]';
  const KSEL = ROLES + ',[role="combobox"],[data-hui-multiselect]';
  const KEYS = 'ArrowLeft ArrowRight ArrowUp ArrowDown Home End Enter Escape'.split(' ').concat(' ');
  const SSEL = ACT + ',[data-cui-spa],[data-cui-confirm],[data-action-submit],[data-action-type="submit"],[data-fui-local-form]';
  const ISEL = '[data-bind],[data-action-input],[data-action-change],[data-action-type="input"],[data-action-type="change"],[data-cui-rpc][data-cui-rpc-trigger="input"],' +
    at('data-hui-', 'when combobox-input field choice otp');
  const MODS = [['dropdown', '[data-cui-dropdown-wrap]'], ['popover', '[data-cui-popover-anchor]'], ['widgets', '[data-cui-widget],[data-cui-open]']];
  const BASE = { bubbles: true, cancelable: true, composed: true };
  const KM = ' ctrlKey altKey shiftKey metaKey';
  const mkInit = (evt, ks) => {
    const init = { ...BASE };
    if (evt.type === 'click') init.view = W;
    for (const k of (ks + KM).split(' ')) init[k] = evt[k];
    return init;
  };

  function start() {
    let sc = D;
    if (rootID) {
      const els = D.querySelectorAll('#' + CSS.escape(rootID));
      if (els.length !== 1) return;
      sc = els[0];
    } else if (W.__gofastr) return;

    const ex = Object.values(behs()).flatMap((v) => (Array.isArray(v?.s) ? v.s : [])).join(',');
    const wSel = [CSEL, SSEL, ISEL, ex].filter(Boolean).join(',');
    const q = [], got = new Set(), off = [];
    let busy = null, done = false, tid = 0, raf = false, io = null;

    const on = (t, fn, o) => { sc.addEventListener(t, fn, o); off.push(() => sc.removeEventListener(t, fn, o)); };
    const stop = () => {
      if (tid) { (raf && typeof cancelIdleCallback === 'function' ? cancelIdleCallback : clearTimeout)(tid); tid = 0; }
      if (io) { io.disconnect(); io = null; }
    };
    const hit = (t) => {
      const m = cl(t, CSEL);
      if (inSc(sc, m)) { const a = cl(t, 'a[href]'); return a && a !== m && !EP.matches.call(a, CSEL) ? null : m; }
      const c = cl(t, CTL);
      if (c && inSc(sc, c) && (hasHUI(c, sc) || inSc(sc, cl(c, ex)))) return c;
      return null;
    };
    const addJS = (u) => got.has(u) ? Promise.resolve() : new Promise((ok, bad) => {
      const s = D.createElement('script');
      s.async = false;
      if (rootID) s.setAttribute('data-cui-hydration-root', rootID);
      s.src = _scriptURL(u);
      s.onload = () => { got.add(u); ok(); };
      s.onerror = () => bad(new Error('lazy script failed: ' + u));
      D.head.appendChild(s);
    });
    const load = () => {
      if (done) return Promise.resolve();
      if (busy) return busy;
      stop();
      return (busy = (async () => {
        for (const u of srcs) await addJS(u);
        const G = W.__gofastr;
        if (G?.loadModule && q.length) {
          const ns = new Set(), b = behs();
          for (const it of q) {
            if (!conn(it.t)) continue;
            for (const [n, v] of Object.entries(b)) if (Array.isArray(v?.s) && inSc(sc, cl(it.t, v.s.join(',')))) ns.add(n);
            if (!rootID) for (const [n, s] of MODS) if (cl(it.t, s)) ns.add(n);
          }
          await Promise.all([...ns].map((n) => G.loadModule(n).catch(() => {})));
        }
        done = true;
        stop();
        while (off.length) off.pop()();
        for (const it of q.splice(0)) {
          if (!conn(it.t)) continue;
          if (it.k === 'submit') {
            const sub = it.s && conn(it.s) && it.s.form === it.t ? it.s : undefined;
            try { HTMLFormElement.prototype.requestSubmit.call(it.t, sub); } catch (_) {}
            continue;
          }
          let ev;
          try { ev = it.k === 'click' ? new MouseEvent('click', it.i) : it.k === 'keydown' ? new KeyboardEvent('keydown', it.i) : new Event(it.k, BASE); }
          catch (_) { ev = new Event(it.k, BASE); }
          it.t.dispatchEvent(ev);
        }
      })().catch((e) => { busy = null; console.warn('[gofastr/lazy]', e); }));
    };

    const cap = (e, item) => { e.preventDefault(); e.stopImmediatePropagation(); q.push(item); load(); };
    on('click', (e) => {
      if (e.defaultPrevented) return;
      const m = hit(e.target);
      if (m) cap(e, { k: 'click', t: asEl(e.target) || m, i: mkInit(e, 'detail button buttons clientX clientY') });
    }, true);
    on('keydown', (e) => {
      if (e.defaultPrevented || !KEYS.includes(e.key)) return;
      const m = cl(e.target, KSEL);
      if (inSc(sc, m) && (hasHUI(m, sc) || inSc(sc, cl(m, ex)))) cap(e, { k: 'keydown', t: asEl(e.target) || m, i: mkInit(e, 'key code location repeat') });
    }, true);
    on('submit', (e) => {
      if (e.defaultPrevented) return;
      const f = e.target instanceof HTMLFormElement ? e.target : cl(e.target, 'form');
      if (inSc(sc, f) && ((isEl(e.submitter) && e.submitter.hasAttribute('data-cui-confirm')) || EP.matches.call(f, SSEL))) {
        cap(e, { k: 'submit', t: f, s: e.submitter || null });
      }
    }, true);
    for (const k of ['input', 'change']) {
      on(k, (e) => { if (inSc(sc, cl(e.target, ISEL))) { q.push({ k, t: asEl(e.target) || e.target }); load(); } }, true);
    }

    if (mode === 'hover') {
      const warm = (e) => { if (rootID || hit(e.target) || inSc(sc, cl(e.target, wSel))) load(); };
      on('pointerover', warm, { capture: true, passive: true });
      on('focusin', warm, true);
    } else if (mode === 'visible') {
      if (typeof IntersectionObserver === 'function') {
        io = new IntersectionObserver((es) => { if (es.some((x) => x.isIntersecting)) load(); }, { rootMargin: '200px' });
        if (rootID) io.observe(sc);
        else {
          const ts = [...D.querySelectorAll(wSel)];
          for (const n of D.querySelectorAll('*')) {
            if (n.attributes && [...n.attributes].some((a) => a.name.startsWith('data-hui-'))) ts.push(n);
          }
          for (const n of new Set(ts)) io.observe(n);
        }
      } else tid = setTimeout(load, 200);
    } else if (mode === 'idle') {
      if (typeof requestIdleCallback === 'function') { raf = true; tid = requestIdleCallback(() => load(), { timeout: 2000 }); }
      else tid = setTimeout(load, 200);
    }
  }

  if (D.readyState === 'loading') D.addEventListener('DOMContentLoaded', start, { once: true });
  else start();
})();
