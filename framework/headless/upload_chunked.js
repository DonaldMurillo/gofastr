// headless-upload-chunked: demand-loaded async file transfer pipelines
// (direct multipart, presigned PUT, and resumable Upload-Offset chunked
// uploads with DELETE abort via NS.fetch) invoked by headless-upload-transfer.
(function () {
  'use strict';
  const NAME = 'headless-upload-chunked';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;

  const okURL = (u) => { try { const p = new URL(u, document.baseURI).protocol; return p === 'https:' || p === 'http:'; } catch { return false; } };
  const checkOK = (x) => { if (x.status < 200 || x.status >= 300) { const e = new Error('http'); e.status = x.status; throw e; } };
  function track(r, st, f, i, tot, done, l, t, h) {
    const fp = t > 0 ? Math.round((l / t) * 100) : 0, ovL = done + Math.min(l, f.size), ovP = tot > 0 ? Math.round((ovL / tot) * 100) : fp;
    st.percent = ovP;
    h.setProg(r, ovP, h.pctStr(r, ovP), true); h.setItemProg(r, i, fp, h.pctStr(r, fp));
    h.emit(r, 'upload-progress', { file: f, index: i, loaded: l, total: t, percent: fp, overallLoaded: ovL, overallTotal: tot, overallPercent: ovP });
  }

  async function sendDirect(r, st, f, i, tot, done, h) {
    const u = r.dataset.huiUploadUrl, fd = new FormData();
    fd.append(r.dataset.huiUploadField || 'file', f, f.name);
    const x = await h.xhrReq(st, { url: u, sameOrigin: h.sameOrigin(u), body: fd, onProgress: (l, t) => track(r, st, f, i, tot, done, l, t, h) });
    checkOK(x);
    h.setItemProg(r, i, 100, r.dataset.huiUploadDone || '');
    return h.parseJSON(x.responseText) || {};
  }

  async function sendPresigned(r, st, f, i, tot, done, h) {
    const u = r.dataset.huiUploadUrl;
    const init = await h.xhrReq(st, { url: u, sameOrigin: h.sameOrigin(u), headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ filename: f.name, size: f.size, contentType: f.type || 'application/octet-stream' }) });
    checkOK(init);
    const s = h.parseJSON(init.responseText);
    if (!s?.url || !okURL(s.url)) throw new Error('presign');
    const put = await h.xhrReq(st, { method: s.method || 'PUT', url: s.url, sameOrigin: h.sameOrigin(s.url), headers: s.headers || {}, body: f, onProgress: (l, t) => track(r, st, f, i, tot, done, l, t, h) });
    checkOK(put);
    h.setItemProg(r, i, 100, r.dataset.huiUploadDone || '');
    return { key: s.key || '', originalName: f.name, size: f.size, mimeType: f.type };
  }

  async function sendChunked(r, st, f, i, tot, done, h) {
    const base = (r.dataset.huiUploadUrl || '').replace(/\/+$/, ''), so = h.sameOrigin(base);
    let sess = st.chunks.get(i);
    const reqBytes = (+r.dataset.huiUploadChunkKb || 0) * 1024;
    if (!sess) {
      const init = await h.xhrReq(st, { url: base, sameOrigin: so, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ filename: f.name, size: f.size, contentType: f.type || 'application/octet-stream' }) });
      checkOK(init);
      const data = h.parseJSON(init.responseText);
      if (!data?.uploadId) throw new Error('chunk_init');
      let cSize = data.chunkSize || 1048576;
      if (reqBytes > 0 && reqBytes < cSize) cSize = reqBytes;
      sess = { uploadId: data.uploadId, offset: data.offset || 0, chunkSize: cSize };
      st.chunks.set(i, sess);
    } else {
      const head = await h.xhrReq(st, { method: 'HEAD', url: base + '/' + encodeURIComponent(sess.uploadId), sameOrigin: so });
      if (head.status >= 200 && head.status < 300) {
        const off = parseInt(head.getResponseHeader('Upload-Offset') || '', 10);
        if (!Number.isNaN(off) && off >= 0) sess.offset = off;
      }
    }
    const uID = base + '/' + encodeURIComponent(sess.uploadId);
    while (sess.offset < f.size) {
      if (st.paused || st.aborted) throw new Error('aborted');
      const startOff = sess.offset, end = Math.min(startOff + sess.chunkSize, f.size);
      const patch = await h.xhrReq(st, {
        method: 'PATCH', url: uID, sameOrigin: so,
        headers: { 'Content-Type': 'application/offset+octet-stream', 'Upload-Offset': String(startOff) },
        body: f.slice(startOff, end),
        onProgress: (loaded) => track(r, st, f, i, tot, done, Math.min(f.size, startOff + loaded), f.size, h),
      });
      if (patch.status === 409) {
        const off = parseInt(patch.getResponseHeader('Upload-Offset') || '', 10);
        if (!Number.isNaN(off) && off >= 0) { sess.offset = off; continue; }
      }
      checkOK(patch);
      const next = parseInt(patch.getResponseHeader('Upload-Offset') || '', 10);
      sess.offset = !Number.isNaN(next) ? next : end;
      track(r, st, f, i, tot, done, sess.offset, f.size, h);
    }
    const fin = await h.xhrReq(st, { url: uID + '/complete', sameOrigin: so });
    checkOK(fin);
    st.chunks.delete(i);
    h.setItemProg(r, i, 100, r.dataset.huiUploadDone || '');
    return h.parseJSON(fin.responseText) || {};
  }

  async function run(r, inp, from, h) {
    const st = h.stateOf(r), fs = [...(inp.files || [])];
    if (!fs.length) return;
    const mode = r.dataset.huiUploadMode || 'direct', start = from || 0;
    st.active = true; st.paused = st.aborted = false;
    if (!start && !st.chunks.size) { st.results = []; st.keys = []; st.percent = 0; }
    const tot = fs.reduce((a, f) => a + (f.size || 0), 0);
    h.sync(r, 'uploading', true); h.setProg(r, st.percent, h.pctStr(r, st.percent), true);
    if (!from) h.emit(r, 'upload-start', { files: fs, mode, totalBytes: tot });
    let done = 0;
    for (let i = 0; i < start; i++) done += fs[i].size || 0;
    try {
      for (let i = start; i < fs.length; i++) {
        if (!st.results[i]) {
          const fn = mode === 'direct' ? sendDirect : mode === 'presigned' ? sendPresigned : sendChunked;
          const m = await fn(r, st, fs[i], i, tot, done, h);
          st.results[i] = m;
          if (m?.key) st.keys.push(m.key);
        }
        done += fs[i].size || 0;
      }
      st.active = false; st.percent = 100;
      h.writeKeys(r, inp, st.keys);
      h.settle(r, 'done', 100, r.dataset.huiUploadDone || '', true, true, 'upload-complete', { results: [...st.results], keys: [...st.keys] });
    } catch (err) {
      st.active = false;
      if (st.paused) return h.settle(r, 'paused', st.percent, (r.dataset.huiUploadPaused || '').replaceAll('{{percent}}', () => h.fmt(st.percent)), true, true, 'upload-pause', { percent: st.percent });
      if (st.aborted) {
        await abort(r, st, h);
        return h.settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!inp.files.length, 'upload-cancel', {});
      }
      const msg = r.dataset.huiUploadFailed || '';
      h.settle(r, 'error', st.percent, msg, true, !!inp.files.length, 'upload-error', { error: msg, status: err.status || 0, retryable: true });
    }
  }

  async function abort(r, st, h) {
    const base = (r.dataset.huiUploadUrl || '').replace(/\/+$/, '');
    if (!base) return;
    const tok = h.csrf();
    for (const sess of st.chunks.values()) {
      try {
        const headers = {};
        if (tok && h.sameOrigin(base)) headers['X-CSRF-Token'] = tok;
        await NS.fetch(base + '/' + encodeURIComponent(sess.uploadId), { method: 'DELETE', headers, credentials: 'same-origin' });
      } catch {}
    }
    st.chunks.clear();
  }

  NS._uploadAsync = { run, abort };
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = function () {};
})();
