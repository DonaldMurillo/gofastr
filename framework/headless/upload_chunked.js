// headless-upload-chunked: demand-loaded upload transport runners (direct
// multipart, presigned PUT, resumable Upload-Offset chunked with DELETE abort
// via NS.fetch, and multipart form XHR progress) invoked by headless-upload-transfer.
(function () {
  'use strict';
  const NAME = 'headless-upload-chunked';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;

  const okURL = (u) => { try { const p = new URL(u, document.baseURI).protocol; return p === 'https:' || p === 'http:'; } catch { return false; } };
  const checkOK = (x) => { if (x.status < 200 || x.status >= 300) { const e = new Error('http'); e.status = x.status; throw e; } };
  function track(r, st, id, f, i, tot, done, l, t, h) {
    if (st.runID !== id) return;
    const fp = t > 0 ? Math.round((l / t) * 100) : 0, ovL = done + Math.min(l, f.size), ovP = tot > 0 ? Math.round((ovL / tot) * 100) : fp;
    st.percent = ovP;
    h.setProg(r, ovP, h.pctStr(r, ovP), true); h.setItemProg(r, i, fp, h.pctStr(r, fp));
    h.emit(r, 'upload-progress', { file: f, index: i, loaded: l, total: t, percent: fp, overallLoaded: ovL, overallTotal: tot, overallPercent: ovP });
  }
  const guardStop = (st, id) => { if (st.paused || st.aborted || st.runID !== id) throw new Error('aborted'); };

  async function sendDirect(r, st, id, f, i, tot, done, h) {
    const u = r.dataset.huiUploadUrl;
    if (!u || !h.sameOrigin(u)) throw new Error('url');
    const fd = new FormData();
    fd.append(r.dataset.huiUploadField || 'file', f, f.name);
    const x = await h.xhrReq(st, { url: u, sameOrigin: true, body: fd, onProgress: (l, t) => track(r, st, id, f, i, tot, done, l, t, h) });
    checkOK(x); h.setItemProg(r, i, 100, r.dataset.huiUploadDone || '');
    return h.parseJSON(x.responseText) || {};
  }

  async function sendPresigned(r, st, id, f, i, tot, done, h) {
    const u = r.dataset.huiUploadUrl;
    if (!u || !h.sameOrigin(u)) throw new Error('url');
    const init = await h.xhrReq(st, { url: u, sameOrigin: true, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ filename: f.name, size: f.size, contentType: f.type || 'application/octet-stream' }) });
    checkOK(init); guardStop(st, id);
    const s = h.parseJSON(init.responseText), meth = (s?.method || 'PUT').toUpperCase();
    if (!s?.url || !okURL(s.url) || (meth !== 'PUT' && meth !== 'POST')) throw new Error('presign');
    const put = await h.xhrReq(st, { method: meth, url: s.url, sameOrigin: h.sameOrigin(s.url), headers: s.headers || {}, body: f, onProgress: (l, t) => track(r, st, id, f, i, tot, done, l, t, h) });
    checkOK(put); h.setItemProg(r, i, 100, r.dataset.huiUploadDone || '');
    return { key: s.key || '', originalName: f.name, size: f.size, mimeType: f.type };
  }

  async function sendChunked(r, st, id, f, i, tot, done, h) {
    const base = (r.dataset.huiUploadUrl || '').replace(/\/+$/, '');
    if (!base || !h.sameOrigin(base)) throw new Error('url');
    let sess = st.chunks.get(i);
    const reqBytes = (+r.dataset.huiUploadChunkKb || 0) * 1024;
    if (sess) {
      const head = await h.xhrReq(st, { method: 'HEAD', url: base + '/' + encodeURIComponent(sess.uploadId), sameOrigin: true });
      guardStop(st, id);
      if (head.status === 404 || head.status === 410) { st.chunks.delete(i); sess = null; }
      else { checkOK(head); const off = parseInt(head.getResponseHeader('Upload-Offset') || '', 10); if (!Number.isNaN(off) && off >= 0) sess.offset = off; }
    }
    if (!sess) {
      guardStop(st, id);
      const init = await h.xhrReq(st, { url: base, sameOrigin: true, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ filename: f.name, size: f.size, contentType: f.type || 'application/octet-stream' }) });
      checkOK(init);
      const data = h.parseJSON(init.responseText);
      if (!data?.uploadId) throw new Error('chunk_init');
      let cSize = data.chunkSize || 1048576;
      if (reqBytes > 0 && reqBytes < cSize) cSize = reqBytes;
      sess = { uploadId: data.uploadId, offset: data.offset || 0, chunkSize: cSize };
      st.chunks.set(i, sess);
    }
    const uID = base + '/' + encodeURIComponent(sess.uploadId);
    while (sess.offset < f.size) {
      guardStop(st, id);
      const startOff = sess.offset, end = Math.min(startOff + sess.chunkSize, f.size);
      const patch = await h.xhrReq(st, {
        method: 'PATCH', url: uID, sameOrigin: true,
        headers: { 'Content-Type': 'application/offset+octet-stream', 'Upload-Offset': String(startOff) },
        body: f.slice(startOff, end),
        onProgress: (loaded) => track(r, st, id, f, i, tot, done, Math.min(f.size, startOff + loaded), f.size, h),
      });
      if (patch.status === 409) { const off = parseInt(patch.getResponseHeader('Upload-Offset') || '', 10); if (!Number.isNaN(off) && off >= 0) { sess.offset = off; continue; } }
      if (patch.status === 404 || patch.status === 410) st.chunks.delete(i);
      checkOK(patch);
      const next = parseInt(patch.getResponseHeader('Upload-Offset') || '', 10);
      sess.offset = !Number.isNaN(next) ? next : end;
      track(r, st, id, f, i, tot, done, sess.offset, f.size, h);
    }
    guardStop(st, id);
    const fin = await h.xhrReq(st, { url: uID + '/complete', sameOrigin: true });
    if (fin.status === 404 || fin.status === 410) st.chunks.delete(i);
    checkOK(fin); st.chunks.delete(i); h.setItemProg(r, i, 100, r.dataset.huiUploadDone || '');
    return h.parseJSON(fin.responseText) || {};
  }

  async function run(r, inp, from, resuming, id, h) {
    const st = h.stateOf(r), fs = [...(inp.files || [])];
    if (!fs.length || st.runID !== id) { st.active = false; return; }
    const mode = r.dataset.huiUploadMode || 'direct', start = from || 0;
    if (!start && !st.chunks.size) { st.results = []; st.keys = []; st.percent = 0; }
    const tot = fs.reduce((a, f) => a + (f.size || 0), 0);
    h.setProg(r, st.percent, h.pctStr(r, st.percent), true);
    if (!resuming) h.emit(r, 'upload-start', { files: fs, mode, totalBytes: tot });
    let done = 0, curIdx = start;
    for (let i = 0; i < start; i++) done += fs[i].size || 0;
    try {
      for (let i = start; i < fs.length; i++) {
        curIdx = i; guardStop(st, id);
        if (!st.results[i]) {
          const fn = mode === 'direct' ? sendDirect : mode === 'presigned' ? sendPresigned : sendChunked;
          const m = await fn(r, st, id, fs[i], i, tot, done, h);
          if (st.runID !== id) return;
          st.results[i] = m; if (m?.key) st.keys.push(m.key);
        }
        done += fs[i].size || 0;
      }
      if (st.runID !== id) return;
      st.active = false; st.percent = 100; h.writeKeys(r, inp, st.keys);
      h.settle(r, 'done', 100, r.dataset.huiUploadDone || '', true, true, 'upload-complete', { results: [...st.results], keys: [...st.keys] });
    } catch (err) {
      if (st.runID !== id) return;
      st.active = false;
      if (st.paused) return h.settle(r, 'paused', st.percent, (r.dataset.huiUploadPaused || '').replaceAll('{{percent}}', () => h.fmt(st.percent)), true, true, 'upload-pause', { percent: st.percent });
      if (st.aborted) {
        await abort(r, st, h); st.results = []; st.keys = []; st.percent = 0; h.writeKeys(r, inp, []);
        h.settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!inp.files.length, 'upload-cancel', {}, true);
        (r.querySelector('[data-hui-upload-start]:not([hidden])') || inp)?.focus();
        return;
      }
      const msg = r.dataset.huiUploadFailed || '';
      h.setItemProg(r, curIdx, st.percent, msg);
      h.settle(r, 'error', st.percent, msg, true, !!inp.files.length, 'upload-error', { error: msg, status: err.status || 0, retryable: true });
    }
  }

  async function runForm(f, roots, sub, id, h) {
    const lead = roots[0], st = h.stateOf(lead), ep = NS._navShown;
    const u = lead.dataset.huiUploadUrl || sub?.getAttribute('formaction') || f.getAttribute('action') || location.href;
    if (!h.sameOrigin(u)) { st.active = false; return; }
    const targetHref = new URL(u, document.baseURI).href;
    const m = (sub?.getAttribute('formmethod') || f.getAttribute('method') || 'POST').toUpperCase();
    f.setAttribute('aria-busy', 'true');
    for (const r of roots) {
      const rs = h.stateOf(r), inp = h.inpOf(r), fs = inp ? [...(inp.files || [])] : [];
      rs.active = true; rs.paused = rs.aborted = false; rs.runID = id; rs.percent = 0;
      h.sync(r, 'uploading', !!fs.length); h.setProg(r, 0, h.pctStr(r, 0), true);
      h.emit(r, 'upload-start', { files: fs, mode: 'form', totalBytes: fs.reduce((a, x) => a + (x.size || 0), 0) });
    }
    try {
      const x = await h.xhrReq(st, {
        method: m, url: u, sameOrigin: true, body: sub ? new FormData(f, sub) : new FormData(f),
        onProgress: (l, t) => {
          if (st.runID !== id) return;
          const p = t > 0 ? Math.round((l / t) * 100) : 0;
          for (const r of roots) { h.stateOf(r).percent = p; h.setProg(r, p, h.pctStr(r, p), true); h.emit(r, 'upload-progress', { loaded: l, total: t, percent: p, overallLoaded: l, overallTotal: t, overallPercent: p }); }
        },
      });
      if (st.runID !== id) return;
      f.removeAttribute('aria-busy');
      const ok = x.status >= 200 && x.status < 300;
      f.dispatchEvent(new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok } }));
      if (ok) {
        const j = h.parseJSON(x.responseText);
        for (const r of roots) { h.stateOf(r).active = false; h.stateOf(r).percent = 100; h.settle(r, 'done', 100, r.dataset.huiUploadDone || '', true, !!h.inpOf(r)?.files.length, 'upload-complete', { results: j ? [j] : [], keys: j?.key ? [j.key] : [], status: x.status }); }
        if (x.responseURL && x.responseURL !== targetHref && h.sameOrigin(x.responseURL)) { if (NS.navigate) NS.navigate(x.responseURL); else location.assign(x.responseURL); }
        return;
      }
      if (NS._formErrors?.report) NS._formErrors.report(f, x.status, x.responseText, {}, ep);
      else NS.loadModule?.('formerrors')?.then(() => NS._formErrors?.report?.(f, x.status, x.responseText, {}, ep)).catch(() => {});
      for (const r of roots) { const rs = h.stateOf(r); rs.active = false; const msg = r.dataset.huiUploadFailed || ''; h.settle(r, 'error', rs.percent, msg, true, !!h.inpOf(r)?.files.length, 'upload-error', { error: msg, status: x.status, retryable: true }); }
    } catch {
      if (st.runID !== id) return;
      f.removeAttribute('aria-busy');
      for (const r of roots) {
        const rs = h.stateOf(r); rs.active = false;
        if (st.aborted) h.settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!h.inpOf(r)?.files.length, 'upload-cancel', {}, true);
        else { const msg = r.dataset.huiUploadFailed || ''; h.settle(r, 'error', rs.percent, msg, true, !!h.inpOf(r)?.files.length, 'upload-error', { error: msg, status: 0, retryable: true }); }
      }
    }
  }

  async function abort(r, st, h) {
    const base = (r.dataset.huiUploadUrl || '').replace(/\/+$/, '');
    if (!base || !h.sameOrigin(base)) { st.chunks.clear(); return; }
    const tok = h.csrf();
    for (const sess of st.chunks.values()) {
      try {
        const headers = {};
        if (tok) headers['X-CSRF-Token'] = tok;
        await NS.fetch(base + '/' + encodeURIComponent(sess.uploadId), { method: 'DELETE', headers, credentials: 'same-origin' });
      } catch {}
    }
    st.chunks.clear();
  }

  NS._uploadAsync = { run, runForm, abort };
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = function () {};
})();
