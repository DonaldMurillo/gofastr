// headless-upload-transfer: demand-loaded XHR upload controller, progress UI,
// cancel/pause/retry buttons, non-destructive formdata key submission, and
// SPA detach cleanup. All transport runners live in headless-upload-chunked.
(function () {
  'use strict';
  const NAME = 'headless-upload-transfer';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const doc = document, on = (t, ev, fn, o) => t.addEventListener(ev, fn, o);
  const q = (n, s) => n.querySelector(s), qa = (n, s) => n.querySelectorAll(s);
  const clamp = (p) => Math.max(0, Math.min(100, p));
  const inpOf = (r) => r && doc.getElementById(r.dataset.huiDropInput);
  const states = new Map();
  const fmt = (n) => (NS.formatNumber ? NS.formatNumber(n) : String(n));
  const csrf = () => q(doc, 'meta[name="csrf-token"]')?.content || '';
  const sameOrigin = (u) => { try { return new URL(u, doc.baseURI).origin === location.origin; } catch { return false; } };
  const parseJSON = (t) => { try { return JSON.parse(t); } catch { return null; } };
  const emit = (r, ev, detail) => r.dispatchEvent(new CustomEvent('hui:' + ev, { bubbles: true, detail }));
  const pctStr = (r, p) => (r.dataset.huiUploadProgressFmt || '{{percent}}%').replaceAll('{{percent}}', () => fmt(p));

  function stateOf(r) {
    let s = states.get(r);
    if (!s) states.set(r, s = { active: false, paused: false, aborted: false, runID: 0, xhr: null, chunks: new Map(), keys: [], results: [], percent: 0 });
    return s;
  }
  function setProg(r, p, txt, showBar, showTxt) {
    const b = q(r, '[data-hui-upload-progress]'), l = q(r, '[data-hui-upload-progress-text]');
    if (b) { b.hidden = !showBar; b.value = clamp(p); }
    if (l) { l.hidden = !(showTxt ?? showBar); l.textContent = txt || ''; }
  }
  function setItemProg(r, i, p, txt) {
    const row = q(r, '[data-hui-drop-item-index="' + CSS.escape(String(i)) + '"]');
    if (!row) return;
    const b = q(row, '[data-hui-drop-item-progress]'), s = q(row, '[data-hui-drop-item-status]');
    if (b) { b.hidden = false; b.value = clamp(p); }
    if (s && txt !== undefined) s.textContent = txt;
  }
  function sync(r, ph, has) {
    r.setAttribute('data-hui-upload-state', ph);
    const mode = r.dataset.huiUploadMode || 'form', busy = ph === 'uploading' || ph === 'paused';
    const st = q(r, '[data-hui-upload-start]'), cn = q(r, '[data-hui-upload-cancel]'), pa = q(r, '[data-hui-upload-pause]'), rt = q(r, '[data-hui-upload-retry]');
    if (st) st.hidden = mode === 'form' || r.hasAttribute('data-hui-upload-auto') || !has || busy || ph === 'done';
    if (cn) cn.hidden = !busy;
    if (pa) { pa.hidden = mode !== 'chunked' || !busy; const l = ph === 'paused' ? r.dataset.huiUploadResumeLabel : r.dataset.huiUploadPauseLabel; if (l) pa.textContent = l; }
    if (rt) rt.hidden = ph !== 'error';
  }
  function settle(r, ph, p, msg, showBar, has, ev, detail, showTxt) {
    setProg(r, p, msg, showBar, showTxt);
    const s = q(r, '[data-hui-drop-status]'); if (s) s.textContent = msg;
    sync(r, ph, has);
    if (ev) emit(r, ev, detail);
  }
  function writeKeys(r, inp, keys) {
    const h = q(r, '[data-hui-upload-values]'), name = r.dataset.huiUploadValueName || inp?.name;
    if (!h || !name) return;
    h.textContent = '';
    for (const k of keys) { const el = doc.createElement('input'); el.type = 'hidden'; el.name = name; el.value = k; h.appendChild(el); }
  }
  function xhrReq(st, o) {
    return new Promise((res, rej) => {
      const m = (o.method || 'POST').toUpperCase(), x = new XMLHttpRequest(), done = (fn, v) => { if (st.xhr === x) st.xhr = null; fn(v); };
      st.xhr = x;
      x.open(m, o.url, true);
      x.withCredentials = o.sameOrigin !== false;
      if (o.sameOrigin !== false && m !== 'GET' && m !== 'HEAD') { const t = csrf(); if (t) x.setRequestHeader('X-CSRF-Token', t); }
      if (o.headers) for (const [k, v] of Object.entries(o.headers)) x.setRequestHeader(k, v);
      if (o.onProgress && x.upload) x.upload.onprogress = (ev) => { if (ev.lengthComputable) o.onProgress(ev.loaded, ev.total); };
      x.onload = () => done(res, x); x.onerror = () => done(rej, new Error('network')); x.onabort = () => done(rej, new Error('aborted'));
      x.send(o.body ?? null);
    });
  }
  const h = { fmt, csrf, sameOrigin, parseJSON, emit, pctStr, inpOf, stateOf, setProg, setItemProg, sync, settle, writeKeys, xhrReq };

  function resetRoot(r, inp) {
    const st = stateOf(r);
    st.runID++; st.aborted = true; st.paused = false; st.active = false;
    if (st.xhr) { const x = st.xhr; st.xhr = null; x.abort(); }
    if (st.chunks.size) { const snap = new Map(st.chunks); st.chunks.clear(); NS._uploadAsync?.abort(r, { chunks: snap }, h); }
    st.results = []; st.keys = []; st.percent = 0;
    writeKeys(r, inp, []);
  }
  if (NS._detach) NS._detach.add(() => {
    for (const r of [...states.keys()]) { if (!r.isConnected) { resetRoot(r, inpOf(r)); states.delete(r); } }
  });

  async function loadRunners(r, id) {
    if (NS._uploadAsync) return true;
    try { await NS.loadModule?.('headless-upload-chunked'); } catch { return false; }
    return stateOf(r).runID === id && r.isConnected && !!NS._uploadAsync;
  }

  async function runFiles(r, inp, from, resuming) {
    const st = stateOf(r);
    if (st.active || !inp?.files?.length) return;
    const id = ++st.runID;
    st.active = true; st.paused = st.aborted = false;
    sync(r, 'uploading', true);
    if (!await loadRunners(r, id)) {
      if (st.runID !== id) return;
      st.active = false;
      const msg = r.dataset.huiUploadFailed || '';
      return settle(r, 'error', st.percent, msg, true, !!inp.files.length, 'upload-error', { error: msg, status: 0, retryable: true });
    }
    return NS._uploadAsync.run(r, inp, from, resuming, id, h);
  }

  async function startForm(f, roots, sub) {
    const lead = roots[0], st = stateOf(lead);
    if (st.active) return;
    const id = ++st.runID;
    st.active = true; st.paused = st.aborted = false;
    if (!await loadRunners(lead, id)) {
      if (st.runID !== id) return;
      st.active = false;
      for (const r of roots) { const msg = r.dataset.huiUploadFailed || ''; settle(r, 'error', 0, msg, true, !!inpOf(r)?.files.length, 'upload-error', { error: msg, status: 0, retryable: true }); }
      return;
    }
    return NS._uploadAsync.runForm(f, roots, sub, id, h);
  }

  on(doc, 'hui:upload-change', (e) => {
    const r = e.target?.closest?.('[data-hui-upload-mode]'), inp = inpOf(r);
    if (!inp || (e.detail?.rejected && e.detail?.keptUnchanged)) return;
    resetRoot(r, inp);
    const has = !!inp.files.length;
    setProg(r, 0, '', false, false); sync(r, 'idle', has);
    if (has && !e.detail?.rejected && r.hasAttribute('data-hui-upload-auto') && r.dataset.huiUploadMode !== 'form') runFiles(r, inp, 0, false);
  });
  on(doc, 'click', (e) => {
    const btn = e.target?.closest?.('[data-hui-upload-start],[data-hui-upload-cancel],[data-hui-upload-pause],[data-hui-upload-retry]');
    const r = btn?.closest('[data-hui-upload-mode]');
    if (!r) return;
    const st = stateOf(r), inp = inpOf(r);
    if (btn.hasAttribute('data-hui-upload-start')) {
      if (!inp?.files.length) return;
      runFiles(r, inp, 0, false);
      (q(r, '[data-hui-upload-pause]:not([hidden])') || q(r, '[data-hui-upload-cancel]:not([hidden])'))?.focus();
    } else if (btn.hasAttribute('data-hui-upload-cancel')) {
      const wasActive = st.active;
      st.aborted = true; st.paused = false;
      if (st.xhr) st.xhr.abort();
      else if (!wasActive) {
        const snap = new Map(st.chunks); st.chunks.clear(); st.results = []; st.keys = []; st.percent = 0; writeKeys(r, inp, []);
        (NS._uploadAsync && snap.size ? NS._uploadAsync.abort(r, { chunks: snap }, h) : Promise.resolve()).then(() => {
          settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!inp?.files.length, 'upload-cancel', {}, true);
          (q(r, '[data-hui-upload-start]:not([hidden])') || inp)?.focus();
        });
      }
    } else if (btn.hasAttribute('data-hui-upload-pause')) {
      if (st.active && !st.paused) { st.paused = true; if (st.xhr) st.xhr.abort(); }
      else if (st.paused && inp) { st.paused = false; emit(r, 'upload-resume', { percent: st.percent }); runFiles(r, inp, st.results.filter(Boolean).length, true); }
    } else if ((r.dataset.huiUploadMode || 'form') === 'form') {
      const f = r.closest('form'); if (f) startForm(f, [...qa(f, '[data-hui-upload-mode="form"]')], null);
    } else if (inp?.files.length) {
      runFiles(r, inp, st.results.filter(Boolean).length, true);
      (q(r, '[data-hui-upload-pause]:not([hidden])') || q(r, '[data-hui-upload-cancel]:not([hidden])'))?.focus();
    }
  });
  on(doc, 'formdata', (e) => {
    const f = e.target; if (!f) return;
    for (const ar of qa(f, '[data-hui-upload-mode]:not([data-hui-upload-mode="form"])')) {
      if (ar.getAttribute('data-hui-upload-state') !== 'done') continue;
      const inp = inpOf(ar);
      if (!inp?.name || !qa(ar, '[data-hui-upload-values] input[type="hidden"]').length) continue;
      const kept = e.formData.getAll(inp.name).filter((v) => !(v instanceof File));
      e.formData.delete(inp.name);
      for (const v of kept) e.formData.append(inp.name, v);
    }
  });
  on(doc, 'submit', (e) => {
    const f = e.target;
    if (e.defaultPrevented || !(NS._isF ? NS._isF(f) : f instanceof HTMLFormElement) || f.hasAttribute('data-cui-rpc')) return;
    for (const ar of qa(f, '[data-hui-upload-mode]:not([data-hui-upload-mode="form"])')) {
      const ph = ar.getAttribute('data-hui-upload-state');
      if (ph === 'uploading' || ph === 'paused') { e.preventDefault(); q(ar, '[data-hui-upload-cancel]:not([hidden])')?.focus(); return; }
    }
    const frs = [...qa(f, '[data-hui-upload-mode="form"]')];
    if (!frs.length || q(f, '[data-hui-drop-error]')) return;
    const u = frs[0].dataset.huiUploadUrl || e.submitter?.getAttribute('formaction') || f.getAttribute('action') || location.href;
    if (!sameOrigin(u)) return;
    e.preventDefault(); startForm(f, frs, e.submitter || null);
  });

  function scan(scope) {
    const area = scope?.querySelectorAll ? scope : doc;
    for (const r of qa(area, '[data-hui-upload-mode]')) {
      const inp = inpOf(r), has = !!inp?.files?.length;
      if (!r.hasAttribute('data-hui-upload-state')) sync(r, 'idle', has);
      if (has && r.hasAttribute('data-hui-upload-auto') && r.dataset.huiUploadMode !== 'form' && !q(r.closest('[data-hui-field]') || r, '[data-hui-drop-error]')) {
        if (!stateOf(r).active && r.getAttribute('data-hui-upload-state') === 'idle') runFiles(r, inp, 0, false);
      }
    }
  }
  scan(doc);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
