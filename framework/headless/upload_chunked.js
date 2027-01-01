// headless-upload-chunked: direct, presigned, chunked, and form XHR transport runners.
(function () {
  'use strict';
  const NAME = 'headless-upload-chunked', NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;

  const okURL = (u) => { try { const p = new URL(u, document.baseURI).protocol; return p === 'https:' || p === 'http:'; } catch { return false; } };
  const ok = (x, want) => {
    if (x.status < 200 || x.status >= 300) throw { status: x.status };
    if (want && x.responseURL && x.responseURL !== new URL(want, document.baseURI).href) throw 0;
  };
  const okJ = (x, want, h) => { ok(x, want); const d = h.pJSON(x.responseText); if (!d || typeof d !== 'object') throw 0; return d; };
  const pMeta = (st, u, f, h) => h.req(st, { url: u, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ filename: f.name, size: f.size, contentType: f.type || 'application/octet-stream' }) });
  const fail = (r, st, status, h) => { const msg = r.dataset.huiUploadFailed || ''; h.settle(r, 'error', st.percent, msg, true, !!h.inpOf(r)?.files.length, 'upload-error', { error: msg, status, retryable: true }); return msg; };
  const stop = (st, id) => { if (st.paused || st.aborted || st.runID !== id) throw 0; };
  function trk(r, st, id, f, i, tot, done, l, t, h) {
    if (st.runID !== id) return;
    const fp = t > 0 ? Math.round((l / t) * 100) : 0, ovL = done + Math.min(l, f.size), ovP = tot > 0 ? Math.round((ovL / tot) * 100) : fp;
    st.percent = ovP;
    h.prog(r, ovP, h.pct(r, ovP), true); h.itemP(r, i, fp, h.pct(r, fp));
    h.emit(r, 'upload-progress', { file: f, index: i, loaded: l, total: t, percent: fp, overallLoaded: ovL, overallTotal: tot, overallPercent: ovP });
  }

  async function sDir(r, st, id, f, i, tot, done, h) {
    const u = r.dataset.huiUploadUrl; if (!u || !h.sameO(u)) throw 0;
    const fd = new FormData(); fd.append(r.dataset.huiUploadField || 'file', f, f.name);
    const x = await h.req(st, { url: u, body: fd, onP: (l, t) => trk(r, st, id, f, i, tot, done, l, t, h) });
    const d = okJ(x, u, h); h.itemP(r, i, 100, r.dataset.huiUploadDone || ''); return d;
  }

  async function sPre(r, st, id, f, i, tot, done, h) {
    const u = r.dataset.huiUploadUrl; if (!u || !h.sameO(u)) throw 0;
    const s = okJ(await pMeta(st, u, f, h), u, h); stop(st, id);
    const meth = (s.method || 'PUT').toUpperCase();
    if (!s.url || !okURL(s.url) || (meth !== 'PUT' && meth !== 'POST')) throw 0;
    ok(await h.req(st, { method: meth, url: s.url, sameO: h.sameO(s.url), headers: s.headers || {}, body: f, onP: (l, t) => trk(r, st, id, f, i, tot, done, l, t, h) }));
    h.itemP(r, i, 100, r.dataset.huiUploadDone || '');
    return { key: s.key || '', originalName: f.name, size: f.size, mimeType: f.type };
  }

  async function sChk(r, st, id, f, i, tot, done, h) {
    const base = (r.dataset.huiUploadUrl || '').replace(/\/+$/, ''); if (!base || !h.sameO(base)) throw 0;
    let sess = st.chunks.get(i);
    const reqB = (+r.dataset.huiUploadChunkKb || 0) * 1024;
    if (sess) {
      const hu = base + '/' + encodeURIComponent(sess.uploadId);
      const hd = await h.req(st, { method: 'HEAD', url: hu }); stop(st, id);
      if (hd.status === 404 || hd.status === 410) { st.chunks.delete(i); sess = null; }
      else { ok(hd, hu); const off = parseInt(hd.getResponseHeader('Upload-Offset') || '', 10); if (!Number.isNaN(off) && off >= 0) sess.offset = off; }
    }
    if (!sess) {
      stop(st, id);
      const data = okJ(await pMeta(st, base, f, h), base, h);
      if (!data.uploadId) throw 0;
      let cs = data.chunkSize || 1048576; if (reqB > 0 && reqB < cs) cs = reqB;
      st.chunks.set(i, sess = { uploadId: data.uploadId, offset: data.offset || 0, chunkSize: cs });
    }
    const uID = base + '/' + encodeURIComponent(sess.uploadId);
    while (sess.offset < f.size) {
      stop(st, id);
      const so = sess.offset, end = Math.min(so + sess.chunkSize, f.size);
      const pt = await h.req(st, {
        method: 'PATCH', url: uID,
        headers: { 'Content-Type': 'application/offset+octet-stream', 'Upload-Offset': String(so) },
        body: f.slice(so, end),
        onP: (l) => trk(r, st, id, f, i, tot, done, Math.min(f.size, so + l), f.size, h),
      });
      const off = parseInt(pt.getResponseHeader('Upload-Offset') || '', 10);
      if (pt.status === 409 && !Number.isNaN(off) && off >= 0) { sess.offset = off; continue; }
      if (pt.status === 404 || pt.status === 410) st.chunks.delete(i);
      ok(pt, uID);
      sess.offset = !Number.isNaN(off) ? off : end;
      trk(r, st, id, f, i, tot, done, sess.offset, f.size, h);
    }
    stop(st, id);
    const fin = await h.req(st, { url: uID + '/complete' });
    if (fin.status === 404 || fin.status === 410) st.chunks.delete(i);
    const meta = okJ(fin, uID + '/complete', h);
    st.chunks.delete(i); h.itemP(r, i, 100, r.dataset.huiUploadDone || '');
    return meta;
  }

  async function run(r, inp, from, res, id, h) {
    const st = h.stOf(r), fs = [...(inp.files || [])];
    if (!fs.length || st.runID !== id) { st.active = false; return; }
    const mode = r.dataset.huiUploadMode || 'direct', start = from || 0;
    if (!start && !st.chunks.size) { st.results = []; st.keys = []; st.percent = 0; }
    const tot = fs.reduce((a, f) => a + (f.size || 0), 0);
    h.prog(r, st.percent, h.pct(r, st.percent), true);
    if (!res) h.emit(r, 'upload-start', { files: fs, mode, totalBytes: tot });
    let done = 0, cur = start;
    for (let i = 0; i < start; i++) done += fs[i].size || 0;
    try {
      for (let i = start; i < fs.length; i++) {
        cur = i; stop(st, id);
        if (!st.results[i]) {
          const m = await (mode === 'direct' ? sDir : mode === 'presigned' ? sPre : sChk)(r, st, id, fs[i], i, tot, done, h);
          if (st.runID !== id) return;
          st.results[i] = m; if (m?.key) st.keys.push(m.key);
        }
        done += fs[i].size || 0;
      }
      if (st.runID !== id) return;
      st.active = false; st.percent = 100; h.keys(r, inp, st.keys);
      h.settle(r, 'done', 100, r.dataset.huiUploadDone || '', true, true, 'upload-complete', { results: [...st.results], keys: [...st.keys] });
    } catch (err) {
      if (st.runID !== id) return;
      st.active = false;
      if (st.paused) return h.settle(r, 'paused', st.percent, (r.dataset.huiUploadPaused || '').replaceAll('{{percent}}', () => h.fmt(st.percent)), true, true, 'upload-pause', { percent: st.percent });
      if (st.aborted) {
        await abort(r, st, h); if (st.runID !== id) return;
        st.results = []; st.keys = []; st.percent = 0; h.keys(r, inp, []);
        h.settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!inp.files.length, 'upload-cancel', {}, true);
        (r.querySelector('[data-hui-upload-start]:not([hidden])') || inp)?.focus(); return;
      }
      h.itemP(r, cur, st.percent, fail(r, st, err?.status || 0, h));
    }
  }

  async function runForm(f, roots, sub, id, h) {
    const lead = roots[0], sts = roots.map(h.stOf), st = sts[0], ep = NS._navShown;
    const u = lead.dataset.huiUploadUrl || sub?.getAttribute('formaction') || f.getAttribute('action') || location.href;
    if (!h.sameO(u)) { st.active = false; return; }
    const targetHref = new URL(u, document.baseURI).href, m = (sub?.getAttribute('formmethod') || f.getAttribute('method') || 'POST').toUpperCase();
    f.setAttribute('aria-busy', 'true');
    roots.forEach((r, i) => {
      const rs = sts[i], fs = [...(h.inpOf(r)?.files || [])];
      rs.active = true; rs.paused = rs.aborted = false; rs.runID = id; rs.percent = 0;
      h.sync(r, 'uploading', !!fs.length); h.prog(r, 0, h.pct(r, 0), true);
      h.emit(r, 'upload-start', { files: fs, mode: 'form', totalBytes: fs.reduce((a, x) => a + (x.size || 0), 0) });
    });
    let ed = false; const mk = (ev) => { if (ev.target?.type !== 'file') ed = true; };
    f.addEventListener('input', mk); f.addEventListener('change', mk);
    try {
      const x = await h.req(st, {
        method: m, url: u, states: sts, body: sub ? new FormData(f, sub) : new FormData(f),
        onP: (l, t) => {
          if (st.runID !== id) return;
          const p = t > 0 ? Math.round((l / t) * 100) : 0;
          roots.forEach((r, i) => { sts[i].percent = p; h.prog(r, p, h.pct(r, p), true); h.emit(r, 'upload-progress', { loaded: l, total: t, percent: p, overallLoaded: l, overallTotal: t, overallPercent: p }); });
        },
      });
      if (st.runID !== id) return;
      const isOK = x.status >= 200 && x.status < 300;
      if (!isOK || !ed) f.dispatchEvent(new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok: isOK } }));
      if (isOK) {
        const j = h.pJSON(x.responseText);
        roots.forEach((r, i) => { sts[i].active = false; sts[i].percent = 100; h.settle(r, 'done', 100, r.dataset.huiUploadDone || '', true, !!h.inpOf(r)?.files.length, 'upload-complete', { results: j ? [j] : [], keys: j?.key ? [j.key] : [], status: x.status }); });
        if (x.responseURL && x.responseURL !== targetHref && h.sameO(x.responseURL)) { if (NS.navigate) NS.navigate(x.responseURL); else location.assign(x.responseURL); }
        return;
      }
      if (NS._formErrors?.report) NS._formErrors.report(f, x.status, x.responseText, {}, ep);
      else NS.loadModule?.('formerrors')?.then(() => NS._formErrors?.report?.(f, x.status, x.responseText, {}, ep)).catch(() => {});
      roots.forEach((r, i) => { sts[i].active = false; fail(r, sts[i], x.status, h); });
    } catch {
      if (st.runID !== id) return;
      const ab = sts.some((s) => s.aborted);
      roots.forEach((r, i) => {
        sts[i].active = false;
        if (ab) h.settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!h.inpOf(r)?.files.length, 'upload-cancel', {}, true);
        else fail(r, sts[i], 0, h);
      });
    } finally {
      f.removeEventListener('input', mk); f.removeEventListener('change', mk);
      if (st.runID === id) f.removeAttribute('aria-busy');
    }
  }

  async function abort(r, st, h) {
    const base = (r.dataset.huiUploadUrl || '').replace(/\/+$/, '');
    if (!base || !h.sameO(base)) { st.chunks.clear(); return; }
    const tok = h.csrf(), headers = tok ? { 'X-CSRF-Token': tok } : {};
    for (const sess of st.chunks.values()) try { await NS.fetch(base + '/' + encodeURIComponent(sess.uploadId), { method: 'DELETE', headers, credentials: 'same-origin' }); } catch {}
    st.chunks.clear();
  }

  NS._uploadAsync = { run, runForm, abort };
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = function () {};
})();
