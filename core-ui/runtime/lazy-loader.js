// GoFastr lazy runtime loader.
(() => {
  'use strict';
  const D = document, W = window, el = D.currentScript;
  if (!el) return;
  const mode = el.getAttribute('data-cui-lazy') || '';
  if (!/^(interaction|hover|visible|idle)$/.test(mode)) return;

  const rootID = el.getAttribute('data-cui-hydration-root') || '';
  const sameOrigin = (u) => { try { return new URL(u, location.href).origin === location.origin; } catch (_) { return false; } };
  const ownPath = (() => { try { return new URL(el.src, location.href).pathname; } catch (_) { return ''; } })();
  const pfx = ownPath.endsWith('/__gofastr/lazy.js') ? ownPath.slice(0, -7) : '/__gofastr/';
  const SEG = /^[A-Za-z0-9_.-]+(?:\/[A-Za-z0-9_.-]+)*\.js(?:\?[^"'<>#\s]*)?$/;
  const DOT = /(?:^|\/)\.\.?(?:\/|$)/;
  const srcs = (el.getAttribute('data-cui-lazy-scripts') || '').trim().split(/\s+/).filter((u) => {
    if (!u.startsWith(pfx)) return false;
    const rel = u.slice(pfx.length);
    return SEG.test(rel) && !DOT.test(rel.split('?')[0]) && sameOrigin(u);
  });
  if (!srcs.length) return;

  let _tp = W.__gofastr_tp;
  if (!_tp?.createHTML || !_tp?.createScriptURL) {
    try { _tp = W.__gofastr_tp = trustedTypes.createPolicy('gofastr', { createHTML: String, createScriptURL: String }); } catch (_) {}
  }
  const _scriptURL = (u) => _tp?.createScriptURL(u) ?? u;

  const EP = Element.prototype, FP = HTMLFormElement.prototype;
  const isEl = (n) => typeof Element === 'function' && n instanceof Element;
  const asEl = (n) => (isEl(n) ? n : n?.parentElement || null);
  const cl = (n, s) => { const e = asEl(n); return e && s ? EP.closest.call(e, s) : null; };
  const mt = (n, s) => EP.matches.call(n, s);
  const ga = (n, k) => EP.getAttribute.call(n, k);
  const gp = (P, k, n) => Object.getOwnPropertyDescriptor(P, k).get.call(n);
  const conn = (n) => { try { return gp(Node.prototype, 'isConnected', n); } catch (_) { return !!n?.isConnected; } };
  const json = (id) => { try { return JSON.parse(D.getElementById(id)?.textContent || 'null'); } catch (_) { return null; } };
  const behs = () => (rootID ? json('gofastr-root-behaviors') : (W.__gofastr_behaviors || json('gofastr-behaviors'))) || {};
  const inSc = (sc, n) => !!n && (sc === D || sc === n || sc.contains(n));
  const hasHUI = (n, sc) => {
    for (; n && inSc(sc, n); n = n.parentElement) if (n.attributes) for (const a of n.attributes) if (a.name.startsWith('data-hui-')) return n;
    return null;
  };
  const fAttr = (f, sub, k) => (isEl(sub) && sub.hasAttribute('form' + k) ? ga(sub, 'form' + k) : ga(f, k)) || '';
  const isJSONForm = (f, sub) => {
    const tgt = (fAttr(f, sub, 'target') || D.querySelector('base[target]')?.getAttribute('target') || '').toLowerCase();
    return (!tgt || tgt === '_self') && fAttr(f, sub, 'method').toLowerCase() !== 'dialog' && sub?.type !== 'image' &&
      fAttr(f, sub, 'enctype').toLowerCase() === 'application/json' && sameOrigin(fAttr(f, sub, 'action') || location.href);
  };
  const isMSel = (t) => !!(t?.multiple && t.selectedOptions && t.options);
  const fSig = (f) => [...gp(FP, 'elements', f)].map((c) => mt(c, 'input,select,textarea') && !/^(button|submit|reset|image)$/.test(c.type) ? c.name + '\0' + c.checked + '\0' + (isMSel(c) ? [...c.selectedOptions].map((o) => o.value).join('\x02') : c.value) : '').join('\x01');
  const snap = (t) => (isMSel(t) ? [...t.options].map((o) => o.selected) : [t.value, t.checked]);
  const rest = (t, s) => {
    if (isMSel(t)) [...t.options].forEach((o, j) => { o.selected = !!s[j]; });
    else { if (t.type !== 'file' && t.value !== s[0]) t.value = s[0]; if (t.checked !== s[1]) t.checked = s[1]; }
  };
  const sameSnap = (t, s) => (isMSel(t) ? [...t.options].every((o, j) => o.selected === !!s[j]) : (t.type === 'file' || t.value === s[0]) && t.checked === s[1]);
  const getSel = (t) => {
    try { return typeof t.selectionStart === 'number' && typeof t.selectionEnd === 'number' ? [t.selectionStart, t.selectionEnd, t.selectionDirection || 'none'] : null; }
    catch (_) { return null; }
  };
  const submitForm = (it) => {
    const sub = it.s && conn(it.s) && it.s.form === it.t ? it.s : undefined;
    try { FP.requestSubmit.call(it.t, sub); } catch (_) {}
  };

  const at = (p, s) => s.split(' ').map((k) => '[' + p + k + ']').join(',');
  const ACT = '[data-cui-rpc],[data-kiln-tool],[data-action]';
  const ROLES = '[role="tab"],[role="menuitem"],[role="option"],[role="treeitem"]';
  const CSEL = ACT + ',' + at('data-cui-', 'signal-set signal-inc signal-toggle open toast confirm dropdown popover-trigger fill-input intercept-close action') + ',[data-fui-lightbox]';
  const CTL = ROLES + ',button,summary,[role="button"],[role="switch"],[role="checkbox"],[role="radio"],[data-hui-table-row-click]';
  const HKEY = '[data-cui-clear-on-esc],form[data-cui-submit-on-enter]';
  const KSEL = ROLES + ',[role="combobox"],[role="separator"],[role="radio"],[data-hui-multiselect],[data-hui-carousel-track],[data-hui-datepicker-grid],[data-hui-sortable-handle],[data-hui-sortable-item],' + HKEY;
  const KEYS = 'ArrowLeft ArrowRight ArrowUp ArrowDown Home End Enter Escape'.split(' ').concat(' ');
  const SSEL = ACT + ',[data-cui-spa],[data-cui-confirm],[data-action-submit],[data-action-type="submit"],[data-fui-local-form]';
  const ISEL = '[data-bind],[data-action-input],[data-action-change],[data-action-type="input"],[data-action-type="change"],[data-cui-rpc][data-cui-rpc-trigger="input"],' +
    at('data-hui-', 'when combobox-input field choice otp slider range-slider');
  const MODS = [
    ['dropdown', '[data-cui-dropdown-wrap]'],
    ['popover', '[data-cui-popover-anchor]'],
    ['widgets', '[data-cui-widget],[data-cui-open],[data-cui-action]'],
    ['widgethelpers', '[data-cui-fill-input],' + HKEY],
    ['intercept', '[data-cui-intercept-close]'],
  ];
  const BASE = { bubbles: true, cancelable: true, composed: true };
  const isIC = (k) => k === 'input' || k === 'change';
  const mkInit = (evt, ks) => {
    const init = { ...BASE };
    if (evt.type === 'click') init.view = W;
    for (const k of (ks + ' ctrlKey altKey shiftKey metaKey').split(' ')) init[k] = evt[k];
    return init;
  };

  function start() {
    let sc = D;
    if (rootID) {
      const els = D.querySelectorAll('#' + CSS.escape(rootID));
      if (els.length !== 1) return;
      sc = els[0];
    } else if (W.__gofastr) return;

    const exL = [], dirL = [CSEL];
    for (const v of Object.values(behs())) {
      for (const s of v?.s || []) { exL.push(s); if (!s.includes('data-hui-')) dirL.push(s); }
      for (const x of v?.x || []) if (x?.event === 'click' && x.selector) dirL.push(x.selector);
    }
    const ex = exL.join(','), dir = dirL.join(','), wSel = [dir, SSEL, ISEL, ex].filter(Boolean).join(',');
    const q = [], got = new Set(), off = [];
    let busy = null, done = false, tid = 0, raf = false, io = null;

    const on = (t, fn, o) => { sc.addEventListener(t, fn, o); off.push(() => sc.removeEventListener(t, fn, o)); };
    const stop = () => {
      if (tid) { (raf && typeof cancelIdleCallback === 'function' ? cancelIdleCallback : clearTimeout)(tid); tid = 0; }
      if (io) { io.disconnect(); io = null; }
    };
    const hit = (t) => {
      const m = cl(t, dir);
      if (inSc(sc, m)) { const a = cl(t, 'a[href]'); return a && a !== m && !mt(a, dir) ? null : m; }
      const c = cl(t, CTL);
      return c && inSc(sc, c) && (hasHUI(c, sc) || inSc(sc, cl(c, ex))) ? c : null;
    };
    const addJS = (u) => got.has(u) ? Promise.resolve() : new Promise((ok, bad) => {
      const s = D.createElement('script');
      s.async = false;
      s._cuiLazyPending = true;
      if (rootID) s.setAttribute('data-cui-hydration-root', rootID);
      s.src = _scriptURL(u);
      s.onload = () => { delete s._cuiLazyPending; got.add(u); ok(); };
      s.onerror = () => { delete s._cuiLazyPending; s.remove(); bad(new Error('lazy script failed: ' + u)); };
      D.head.appendChild(s);
    });
    const NKEYS = new Set([' ', 'ArrowLeft', 'ArrowRight', 'Home', 'End']);
    const CBOX = '[role="tree"],[role="tablist"],[role="menu"],[role="menubar"],[role="listbox"]';
    const sameCtl = (a, b) => {
      const ca = cl(a, CBOX), cb = cl(b, CBOX);
      return !!(ca && cb && (ca === cb || ca.contains(cb) || cb.contains(ca)));
    };
    const replayAll = () => {
      const items = q.splice(0), fin = new Map(), sel = new Map();
      for (const it of items) if (isIC(it.k) && !fin.has(it.t)) {
        fin.set(it.t, snap(it.t));
        const sr = getSel(it.t);
        if (sr) sel.set(it.t, sr);
      }
      for (let i = 0; i < items.length; i++) {
        const it = items[i], t = it.t;
        if (!conn(t)) continue;
        try {
          if (it.k === 'submit') { if (fSig(t) === it.sig) submitForm(it); continue; }
          const ic = isIC(it.k);
          if (ic) rest(t, it.s);
          let ev;
          try { ev = it.k === 'click' ? new MouseEvent('click', it.i) : it.k === 'keydown' ? new KeyboardEvent('keydown', it.i) : new Event(it.k, BASE); }
          catch (_) { ev = new Event(it.k, BASE); }
          const act = D.activeElement;
          const dt = it.k === 'keydown' && mt(t, ROLES) && isEl(act) && conn(act) && inSc(sc, act) && mt(act, ROLES) && sameCtl(t, act) ? act : t;
          dt.dispatchEvent(ev);
          if (ic && !items.slice(i + 1).some((n) => n.t === t && isIC(n.k))) {
            const f = fin.get(t);
            if (f && sameSnap(t, it.s)) {
              rest(t, f);
              const sr = sel.get(t);
              if (sr && D.activeElement === t) try { t.setSelectionRange(sr[0], sr[1], sr[2]); } catch (_) {}
            }
          }
        } catch (err) { console.warn('[gofastr/lazy]', err); }
      }
    };
    const finish = () => { done = true; stop(); while (off.length) off.pop()(); replayAll(); };
    const booted = () => (rootID ? W.__gofastr?.root === sc : !!W.__gofastr);
    const load = () => {
      if (done) return Promise.resolve();
      if (busy) return busy;
      stop();
      return (busy = (async () => {
        const res = await Promise.allSettled(srcs.map(addJS));
        const errs = res.filter((r) => r.status === 'rejected').map((r) => r.reason);
        for (const err of errs) console.warn('[gofastr/lazy]', err);
        if (errs.length && !booted()) throw errs[0];
        const G = W.__gofastr;
        if (!rootID && !D.__fuiStaticDispatch && G?.trigger && srcs.some((u) => got.has(u) && /\/(widget\/|actions\.js)/.test(u))) {
          for (const m of D.querySelectorAll('[data-action-mount]')) {
            const act = ga(m, 'data-action-mount'), own = cl(m, '[data-component],[data-widget]');
            const id = own && (ga(own, 'data-component') || ga(own, 'data-widget'));
            if (!act || !id || !Object.hasOwn(G.handlers || {}, id)) continue;
            m._cuiM = 1;
            const p = {};
            for (const a of m.attributes) if (a.name.startsWith('data-param-')) p[a.name.slice(11)] = a.value;
            G.trigger(id, act, p);
          }
        }
        const tried = new Set();
        for (; G?.loadModule && q.length;) {
          const ns = new Set(), b = behs();
          for (const it of q) {
            if (!conn(it.t)) continue;
            const h = hasHUI(it.t, sc);
            for (const [n, v] of Object.entries(b)) {
              const sel = Array.isArray(v?.s) ? v.s.join(',') : '';
              if (sel && (inSc(sc, cl(it.t, sel)) || !!(h && h.querySelector(sel)))) ns.add(n);
            }
            if (!rootID) for (const [n, s] of MODS) if (cl(it.t, s)) ns.add(n);
          }
          const next = [...ns].filter((n) => !tried.has(n));
          if (!next.length) break;
          for (const n of next) tried.add(n);
          await Promise.all(next.map((n) => G.loadModule(n).catch(() => {})));
        }
        finish();
      })().catch((e) => {
        busy = null;
        if (booted()) { console.warn('[gofastr/lazy]', e); finish(); return; }
        for (const it of q.splice(0)) {
          if (it.k !== 'submit' || !conn(it.t) || fSig(it.t) !== it.sig || mt(it.t, '[data-cui-rpc],[data-kiln-tool],[data-cui-confirm]') ||
              (isEl(it.s) && it.s.hasAttribute('data-cui-confirm')) || isJSONForm(it.t, it.s)) continue;
          it.t._cuiLazyNative = true;
          try { submitForm(it); } finally { delete it.t._cuiLazyNative; }
        }
      }));
    };

    const cap = (e, item) => { e.preventDefault(); e.stopImmediatePropagation(); q.push(item); load(); };
    on('click', (e) => {
      if (e.defaultPrevented) return;
      const m = hit(e.target);
      if (m) cap(e, { k: 'click', t: asEl(e.target) || m, i: mkInit(e, 'detail button buttons clientX clientY') });
    }, true);
    on('keydown', (e) => {
      if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
      const m = cl(e.target, KSEL), tgt = asEl(e.target) || m;
      if (!inSc(sc, m)) return;
      const ta = e.key.length === 1 && e.key !== ' ' && !(e.ctrlKey || e.metaKey || e.altKey) && mt(tgt, '[role="treeitem"],[role="menuitem"]');
      if (!ta && !KEYS.includes(e.key)) return;
      if ((e.key === 'Enter' && mt(tgt, 'a[href],button')) || (e.key === ' ' && mt(tgt, 'button'))) return;
      if (mt(tgt, 'input,textarea') && (NKEYS.has(e.key) || (e.shiftKey && (e.key.startsWith('Arrow') || (e.key === 'Enter' && mt(tgt, 'textarea')))))) {
        if (hasHUI(m, sc) || inSc(sc, cl(m, ex))) load();
        return;
      }
      const want = mt(m, HKEY)
        ? (e.key === 'Escape' && mt(tgt, '[data-cui-clear-on-esc]')) || (e.key === 'Enter' && !e.shiftKey && mt(tgt, 'textarea') && inSc(sc, cl(tgt, 'form[data-cui-submit-on-enter]')))
        : (hasHUI(m, sc) || inSc(sc, cl(m, ex)));
      if (want) cap(e, { k: 'keydown', t: tgt, i: mkInit(e, 'key code location repeat') });
    }, true);
    on('submit', (e) => {
      if (e.defaultPrevented) return;
      const f = e.target instanceof HTMLFormElement ? e.target : cl(e.target, 'form');
      if (!inSc(sc, f) || f._cuiLazyNative) return;
      if ((isEl(e.submitter) && e.submitter.hasAttribute('data-cui-confirm')) || mt(f, SSEL) || isJSONForm(f, e.submitter)) {
        cap(e, { k: 'submit', t: f, s: e.submitter || null, sig: fSig(f) });
      }
    }, true);
    for (const k of ['input', 'change']) {
      on(k, (e) => {
        if (!inSc(sc, cl(e.target, ISEL))) return;
        e.stopImmediatePropagation();
        const t = asEl(e.target) || e.target;
        q.push({ k, t, s: snap(t) });
        load();
      }, true);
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
          for (const n of D.querySelectorAll('*')) if (n.attributes && [...n.attributes].some((a) => a.name.startsWith('data-hui-'))) ts.push(n);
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
