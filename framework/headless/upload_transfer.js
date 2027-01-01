// headless-upload-transfer: demand-loaded XHR upload progress, cancel/abort,
// retry, and form-submit progress controller. Async file pipelines (direct,
// presigned PUT, resumable chunked) live in headless-upload-chunked.
(function () {
  'use strict';
  const NAME = 'headless-upload-transfer';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const doc = document, on = (t, ev, fn, o) => t.addEventListener(ev, fn, o);
  const q = (n, s) => n.querySelector(s), clamp = (p) => Math.max(0, Math.min(100, p));
  const inpOf = (r) => r && doc.getElementById(r.dataset.huiDropInput);
  const states = new WeakMap();
  const fmt = (n) => (NS.formatNumber ? NS.formatNumber(n) : String(n));
  const csrf = () => q(doc, 'meta[name="csrf-token"]')?.content || '';
  const sameOrigin = (u) => { try { return new URL(u, doc.baseURI).origin === location.origin; } catch { return false; } };
  const parseJSON = (t) => { try { return JSON.parse(t); } catch { return null; } };
  const emit = (r, ev, detail) => r.dispatchEvent(new CustomEvent('hui:' + ev, { bubbles: true, detail }));
  const pctStr = (r, p) => (r.dataset.huiUploadProgressFmt || '{{percent}}%').replaceAll('{{percent}}', () => fmt(p));

  function stateOf(r) {
    let s = states.get(r);
    if (!s) states.set(r, s = { active: false, paused: false, aborted: false, xhr: null, chunks: new Map(), keys: [], results: [], percent: 0 });
    return s;
  }
  function setProg(r, p, txt, show) {
    const b = q(r, '[data-hui-upload-progress]'), l = q(r, '[data-hui-upload-progress-text]');
    if (b) { b.hidden = !show; b.value = clamp(p); }
    if (l) { l.hidden = !show; l.textContent = txt || ''; }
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
  function settle(r, ph, p, msg, show, has, ev, detail) {
    setProg(r, p, msg, show);
    const s = q(r, '[data-hui-drop-status]'); if (s) s.textContent = msg;
    sync(r, ph, has);
    if (ev) emit(r, ev, detail);
  }
  function writeKeys(r, inp, keys) {
    const h = q(r, '[data-hui-upload-values]'), name = r.dataset.huiUploadValueName || inp.name;
    if (!h || !name) return;
    h.textContent = '';
    for (const k of keys) { const el = doc.createElement('input'); el.type = 'hidden'; el.name = name; el.value = k; h.appendChild(el); }
  }
  function xhrReq(st, o) {
    return new Promise((res, rej) => {
      const x = new XMLHttpRequest(), done = (fn, v) => { if (st.xhr === x) st.xhr = null; fn(v); };
      st.xhr = x;
      x.open(o.method || 'POST', o.url, true);
      x.withCredentials = o.sameOrigin !== false;
      if (o.sameOrigin !== false && o.method !== 'GET' && o.method !== 'HEAD') { const t = csrf(); if (t) x.setRequestHeader('X-CSRF-Token', t); }
      if (o.headers) for (const [k, v] of Object.entries(o.headers)) x.setRequestHeader(k, v);
      if (o.onProgress && x.upload) x.upload.onprogress = (ev) => { if (ev.lengthComputable) o.onProgress(ev.loaded, ev.total); };
      x.onload = () => done(res, x); x.onerror = () => done(rej, new Error('network')); x.onabort = () => done(rej, new Error('aborted'));
      x.send(o.body ?? null);
    });
  }
  const h = { fmt, csrf, sameOrigin, parseJSON, emit, pctStr, stateOf, setProg, setItemProg, sync, settle, writeKeys, xhrReq };

  async function runFiles(r, inp, from) {
    if (!NS._uploadAsync && NS.loadModule) await NS.loadModule('headless-upload-chunked');
    if (NS._uploadAsync) return NS._uploadAsync.run(r, inp, from, h);
  }

  async function runForm(f, r) {
    const st = stateOf(r), u = r.dataset.huiUploadUrl || f.getAttribute('action') || location.href;
    if (!sameOrigin(u)) return;
    const inp = inpOf(r), fs = inp ? [...(inp.files || [])] : [], has = !!fs.length;
    st.active = true; st.paused = st.aborted = false; st.percent = 0;
    f.setAttribute('aria-busy', 'true'); sync(r, 'uploading', has); setProg(r, 0, pctStr(r, 0), true);
    emit(r, 'upload-start', { files: fs, mode: 'form', totalBytes: fs.reduce((a, x) => a + (x.size || 0), 0) });
    try {
      const x = await xhrReq(st, {
        method: (f.getAttribute('method') || 'POST').toUpperCase(), url: u, sameOrigin: true, body: new FormData(f),
        onProgress: (l, t) => { const p = t > 0 ? Math.round((l / t) * 100) : 0; st.percent = p; setProg(r, p, pctStr(r, p), true); emit(r, 'upload-progress', { loaded: l, total: t, percent: p, overallLoaded: l, overallTotal: t, overallPercent: p }); },
      });
      st.active = false; f.removeAttribute('aria-busy');
      const ok = x.status >= 200 && x.status < 300;
      f.dispatchEvent(new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok } }));
      if (ok) {
        st.percent = 100; const j = parseJSON(x.responseText);
        return settle(r, 'done', 100, r.dataset.huiUploadDone || '', true, has, 'upload-complete', { results: j ? [j] : [], keys: j?.key ? [j.key] : [], status: x.status });
      }
      if (NS._formErrors?.report) NS._formErrors.report(f, x.status, x.responseText, {}, NS._navShown);
      const msg = r.dataset.huiUploadFailed || '';
      settle(r, 'error', st.percent, msg, true, has, 'upload-error', { error: msg, status: x.status, retryable: true });
    } catch {
      st.active = false; f.removeAttribute('aria-busy');
      if (st.aborted) return settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, has, 'upload-cancel', {});
      const msg = r.dataset.huiUploadFailed || '';
      settle(r, 'error', st.percent, msg, true, has, 'upload-error', { error: msg, status: 0, retryable: true });
    }
  }

  on(doc, 'hui:upload-change', (e) => {
    const r = e.target?.closest?.('[data-hui-upload-mode]'), inp = inpOf(r);
    if (!inp) return;
    const st = stateOf(r);
    if (st.active && st.xhr) { st.aborted = true; st.xhr.abort(); }
    st.chunks.clear(); st.results = []; st.keys = []; st.percent = 0;
    writeKeys(r, inp, []);
    const has = !!inp.files.length;
    setProg(r, 0, '', false); sync(r, 'idle', has);
    if (has && !e.detail?.rejected && r.hasAttribute('data-hui-upload-auto') && r.dataset.huiUploadMode !== 'form') runFiles(r, inp, 0);
  });
  on(doc, 'click', (e) => {
    const btn = e.target?.closest?.('[data-hui-upload-start],[data-hui-upload-cancel],[data-hui-upload-pause],[data-hui-upload-retry]');
    const r = btn?.closest('[data-hui-upload-mode]');
    if (!r) return;
    const st = stateOf(r), inp = inpOf(r);
    if (btn.hasAttribute('data-hui-upload-start')) { if (inp?.files.length) runFiles(r, inp, 0); }
    else if (btn.hasAttribute('data-hui-upload-cancel')) {
      st.aborted = true; st.paused = false;
      if (st.xhr) st.xhr.abort();
      else (NS._uploadAsync ? NS._uploadAsync.abort(r, st, h) : Promise.resolve()).then(() => settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!inp?.files.length, 'upload-cancel', {}));
    } else if (btn.hasAttribute('data-hui-upload-pause')) {
      if (st.active && !st.paused) { st.paused = true; if (st.xhr) st.xhr.abort(); }
      else if (st.paused && inp) { st.paused = false; emit(r, 'upload-resume', { percent: st.percent }); runFiles(r, inp, st.results.filter(Boolean).length); }
    } else if ((r.dataset.huiUploadMode || 'form') === 'form') { const f = r.closest('form'); if (f) runForm(f, r); }
    else if (inp?.files.length) runFiles(r, inp, st.results.filter(Boolean).length);
  });
  on(doc, 'submit', (e) => {
    const f = e.target; if (f?.tagName !== 'FORM') return;
    for (const ar of f.querySelectorAll('[data-hui-upload-mode]:not([data-hui-upload-mode="form"])')) {
      const inp = inpOf(ar); if (inp && stateOf(ar).keys.length) inp.value = '';
    }
    const fr = q(f, '[data-hui-upload-mode="form"]');
    if (!fr || q(f, '[data-hui-drop-error]')) return;
    e.preventDefault(); e.stopImmediatePropagation(); runForm(f, fr);
  }, true);

  function scan(scope) {
    const area = scope?.querySelectorAll ? scope : doc;
    for (const r of area.querySelectorAll('[data-hui-upload-mode]')) {
      if (!r.hasAttribute('data-hui-upload-state')) sync(r, 'idle', !!inpOf(r)?.files?.length);
    }
  }
  scan(doc);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
