// headless-upload-transfer: XHR upload controller, progress UI, controls, and formdata/submit guards.
(function () {
  'use strict';
  const NAME = 'headless-upload-transfer', NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const doc = document, on = (t, ev, fn, o) => t.addEventListener(ev, fn, o);
  const q = (n, s) => n.querySelector(s), qa = (n, s) => n.querySelectorAll(s);
  const clamp = (p) => Math.max(0, Math.min(100, p));
  const inpOf = (r) => r && doc.getElementById(r.dataset.huiDropInput);
  const isF = (f) => (NS._isF ? NS._isF(f) : f instanceof HTMLFormElement);
  const states = new Map();
  const fmt = (n) => (NS.formatNumber ? NS.formatNumber(n) : String(n));
  const csrf = () => q(doc, 'meta[name="csrf-token"]')?.content || '';
  const sameO = (u) => { try { return new URL(u, doc.baseURI).origin === location.origin; } catch { return false; } };
  const pJSON = (t) => { try { return JSON.parse(t); } catch { return null; } };
  const emit = (r, ev, d) => r.dispatchEvent(new CustomEvent('hui:' + ev, { bubbles: true, detail: d }));
  const pct = (r, p) => (r.dataset.huiUploadProgressFmt || '{{percent}}%').replaceAll('{{percent}}', () => fmt(p));

  function stOf(r) {
    let s = states.get(r);
    if (!s) states.set(r, s = { active: false, paused: false, aborted: false, runID: 0, xhr: null, chunks: new Map(), keys: [], results: [], percent: 0 });
    return s;
  }
  function prog(r, p, txt, bar, st) {
    const b = q(r, '[data-hui-upload-progress]'), l = q(r, '[data-hui-upload-progress-text]');
    if (b) { b.hidden = !bar; b.value = clamp(p); }
    if (l) { l.hidden = !(st ?? bar); l.textContent = txt || ''; }
  }
  function itemP(r, i, p, txt) {
    const row = q(r, '[data-hui-drop-item-index="' + CSS.escape(String(i)) + '"]');
    if (!row) return;
    const b = q(row, '[data-hui-drop-item-progress]'), s = q(row, '[data-hui-drop-item-status]');
    if (b) { b.hidden = false; b.value = clamp(p); }
    if (s && txt !== undefined) s.textContent = txt;
  }
  function sync(r, ph, has) {
    r.setAttribute('data-hui-upload-state', ph);
    const m = r.dataset.huiUploadMode || 'form', busy = ph === 'uploading' || ph === 'paused';
    const st = q(r, '[data-hui-upload-start]'), cn = q(r, '[data-hui-upload-cancel]'), pa = q(r, '[data-hui-upload-pause]'), rt = q(r, '[data-hui-upload-retry]');
    if (st) st.hidden = m === 'form' || r.hasAttribute('data-hui-upload-auto') || !has || busy || ph === 'done';
    if (cn) cn.hidden = !busy;
    if (pa) { pa.hidden = m !== 'chunked' || !busy; const l = ph === 'paused' ? r.dataset.huiUploadResumeLabel : r.dataset.huiUploadPauseLabel; if (l) pa.textContent = l; }
    if (rt) rt.hidden = ph !== 'error';
  }
  function settle(r, ph, p, msg, bar, has, ev, d, st) {
    prog(r, p, msg, bar, st);
    const s = q(r, '[data-hui-drop-status]'); if (s) s.textContent = msg;
    sync(r, ph, has);
    if (ev) emit(r, ev, d);
  }
  function keys(r, inp, ks) {
    const h = q(r, '[data-hui-upload-values]'), n = r.dataset.huiUploadValueName || inp?.name;
    if (!h || !n) return;
    h.textContent = '';
    for (const k of ks) { const el = doc.createElement('input'); el.type = 'hidden'; el.name = n; el.value = k; h.appendChild(el); }
  }
  function req(st, o) {
    return new Promise((res, rej) => {
      const m = (o.method || 'POST').toUpperCase(), x = new XMLHttpRequest(), all = o.states || [st];
      const done = (fn, v) => { for (const s of all) if (s.xhr === x) s.xhr = null; fn(v); };
      for (const s of all) s.xhr = x;
      x.open(m, o.url, true); x.withCredentials = o.sameO !== false;
      if (o.sameO !== false && m !== 'GET' && m !== 'HEAD') { const t = csrf(); if (t) x.setRequestHeader('X-CSRF-Token', t); }
      if (o.headers) for (const [k, v] of Object.entries(o.headers)) x.setRequestHeader(k, v);
      if (o.onP && x.upload) x.upload.onprogress = (ev) => { if (ev.lengthComputable) o.onP(ev.loaded, ev.total); };
      x.onload = () => done(res, x); x.onerror = x.onabort = () => done(rej, 0);
      x.send(o.body ?? null);
    });
  }
  const h = { fmt, csrf, sameO, pJSON, emit, pct, inpOf, stOf, prog, itemP, sync, settle, keys, req };

  function wipe(r, st, inp) {
    const sn = new Map(st.chunks); st.chunks.clear();
    st.results = []; st.keys = []; st.percent = 0; keys(r, inp, []);
    return sn;
  }
  function reset(r, inp) {
    const st = stOf(r);
    st.runID++; st.aborted = true; st.paused = st.active = false;
    if (st.xhr) { const x = st.xhr; st.xhr = null; x.abort(); }
    const sn = wipe(r, st, inp);
    if (sn.size) NS._uploadAsync?.abort(r, { chunks: sn }, h);
  }
  if (NS._detach) NS._detach.add(() => { for (const r of [...states.keys()]) if (!r.isConnected) { reset(r, inpOf(r)); states.delete(r); } });

  async function boot(lead, roots, fn) {
    const st = stOf(lead); if (st.active) return;
    const id = ++st.runID; st.active = true; st.paused = st.aborted = false;
    if (!NS._uploadAsync) try { await NS.loadModule?.('headless-upload-chunked'); } catch {}
    if (st.runID !== id || !lead.isConnected || !NS._uploadAsync) {
      if (st.runID === id) {
        st.active = false;
        for (const r of roots) { const msg = r.dataset.huiUploadFailed || ''; settle(r, 'error', stOf(r).percent, msg, true, !!inpOf(r)?.files.length, 'upload-error', { error: msg, status: 0, retryable: true }); }
      }
      return;
    }
    return fn(id);
  }
  const go = (r, inp, from, res) => inp?.files?.length && boot(r, [r], (id) => { sync(r, 'uploading', true); return NS._uploadAsync.run(r, inp, from, res, id, h); });

  on(doc, 'hui:upload-change', (e) => {
    const r = e.target?.closest?.('[data-hui-upload-mode]'), inp = inpOf(r);
    if (!inp || (e.detail?.rejected && e.detail?.keptUnchanged)) return;
    reset(r, inp);
    const has = !!inp.files.length; prog(r, 0, '', false, false); sync(r, 'idle', has);
    if (has && !e.detail?.rejected && r.hasAttribute('data-hui-upload-auto') && r.dataset.huiUploadMode !== 'form') go(r, inp, 0, false);
  });
  on(doc, 'click', (e) => {
    const btn = e.target?.closest?.('[data-hui-upload-start],[data-hui-upload-cancel],[data-hui-upload-pause],[data-hui-upload-retry]');
    const r = btn?.closest('[data-hui-upload-mode]'); if (!r) return;
    const st = stOf(r), inp = inpOf(r);
    if (btn.hasAttribute('data-hui-upload-start')) {
      if (inp?.files.length) { go(r, inp, 0, false); (q(r, '[data-hui-upload-pause]:not([hidden])') || q(r, '[data-hui-upload-cancel]:not([hidden])'))?.focus(); }
    } else if (btn.hasAttribute('data-hui-upload-cancel')) {
      const was = st.active; st.aborted = true; st.paused = false;
      if (st.xhr) st.xhr.abort();
      else if (!was) {
        const cid = ++st.runID, sn = wipe(r, st, inp);
        (NS._uploadAsync && sn.size ? NS._uploadAsync.abort(r, { chunks: sn }, h) : Promise.resolve()).then(() => {
          if (st.runID !== cid) return;
          settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!inp?.files.length, 'upload-cancel', {}, true);
          (q(r, '[data-hui-upload-start]:not([hidden])') || inp)?.focus();
        });
      }
    } else if (btn.hasAttribute('data-hui-upload-pause')) {
      if (st.active && !st.paused) { st.paused = true; if (st.xhr) st.xhr.abort(); }
      else if (st.paused && inp) { st.paused = false; emit(r, 'upload-resume', { percent: st.percent }); go(r, inp, st.results.filter(Boolean).length, true); }
    } else if ((r.dataset.huiUploadMode || 'form') === 'form') {
      const f = r.closest('form'), frs = f && [...qa(f, '[data-hui-upload-mode="form"]')];
      if (frs?.length) boot(frs[0], frs, (id) => NS._uploadAsync.runForm(f, frs, null, id, h));
    } else if (inp?.files.length) {
      go(r, inp, st.results.filter(Boolean).length, true);
      (q(r, '[data-hui-upload-pause]:not([hidden])') || q(r, '[data-hui-upload-cancel]:not([hidden])'))?.focus();
    }
  });
  on(doc, 'formdata', (e) => {
    const f = e.target; if (!f) return;
    const dr = new Map();
    for (const ar of qa(f, '[data-hui-upload-mode]:not([data-hui-upload-mode="form"])')) {
      const inp = inpOf(ar);
      if (ar.getAttribute('data-hui-upload-state') !== 'done' || !inp?.name || !qa(ar, '[data-hui-upload-values] input[type="hidden"]').length) continue;
      let s = dr.get(inp.name); if (!s) dr.set(inp.name, s = new Set());
      for (const fl of inp.files || []) s.add(fl);
    }
    for (const [n, fs] of dr) {
      const kept = e.formData.getAll(n).filter((v) => !fs.has(v));
      e.formData.delete(n); for (const v of kept) e.formData.append(n, v);
    }
  });
  on(doc, 'submit', (e) => {
    const f = e.target; if (!isF(f)) return;
    for (const ar of qa(f, '[data-hui-upload-mode]:not([data-hui-upload-mode="form"])')) {
      const ph = ar.getAttribute('data-hui-upload-state');
      if (ph === 'uploading' || ph === 'paused') { e.preventDefault(); e.stopImmediatePropagation(); q(ar, '[data-hui-upload-cancel]:not([hidden])')?.focus(); return; }
    }
  }, true);
  on(doc, 'submit', (e) => {
    const f = e.target;
    if (e.defaultPrevented || !isF(f) || f.hasAttribute('data-cui-rpc')) return;
    const frs = [...qa(f, '[data-hui-upload-mode="form"]')];
    if (!frs.length || q(f, '[data-hui-drop-error]')) return;
    const u = frs[0].dataset.huiUploadUrl || e.submitter?.getAttribute('formaction') || f.getAttribute('action') || location.href;
    if (!sameO(u)) return;
    e.preventDefault(); boot(frs[0], frs, (id) => NS._uploadAsync.runForm(f, frs, e.submitter || null, id, h));
  });

  function scan(sc) {
    for (const r of qa(sc?.querySelectorAll ? sc : doc, '[data-hui-upload-mode]')) {
      const inp = inpOf(r), has = !!inp?.files?.length;
      if (!r.hasAttribute('data-hui-upload-state')) sync(r, 'idle', has);
      if (has && r.hasAttribute('data-hui-upload-auto') && r.dataset.huiUploadMode !== 'form' && !q(r.closest('[data-hui-field]') || r, '[data-hui-drop-error]')) {
        if (!stOf(r).active && r.getAttribute('data-hui-upload-state') === 'idle') go(r, inp, 0, false);
      }
    }
  }
  scan(doc);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
