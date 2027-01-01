// headless-upload-form: form-mode XHR upload runner with in-place 200 HTML swapping.
(function () {
  'use strict';
  const NAME = 'headless-upload-form', NS = window.__gofastr ||= {};
  if (Object.hasOwn(NS.loadedModules ||= {}, NAME)) return;
  NS.loadedModules[NAME] = true;

  const gh = (x, k) => x.getResponseHeader(k) || '';
  const nav = (u) => (NS.navigate ? NS.navigate(u, { force: true }) : location.assign(u));
  const fail = (r, st, status, h) => {
    const msg = r.dataset.huiUploadFailed || '';
    h.settle(r, 'error', st.percent, msg, true, !!h.inpOf(r)?.files.length, 'upload-error', { error: msg, status, retryable: true });
  };

  function swapHTML(html, rU) {
    const p = NS._parseDoc ? NS._parseDoc(html) : (NS._html ? new DOMParser().parseFromString(NS._html(html), 'text/html') : null);
    if (!p) return false;
    const tt = p.querySelector('title')?.textContent;
    if (tt) document.title = tt;
    const tok = p.querySelector('meta[name="csrf-token"]')?.content;
    const curTok = document.querySelector('meta[name="csrf-token"]');
    if (tok && curTok) curTok.content = tok;
    const cur = document.querySelector('main'), nm = p.querySelector('main');
    let root;
    if (cur && nm) {
      root = document.importNode(nm, true);
      cur.replaceWith(root);
    } else if (p.body) {
      document.body.replaceChildren(...document.importNode(p.body, true).childNodes);
      root = document.body;
    } else {
      return false;
    }
    const seed = NS._docSeed?.(p);
    if (seed) {
      const sc = document.createElement('script');
      sc.type = 'application/json';
      sc.id = 'gofastr-signals-partial';
      sc.append(seed.slice(seed.indexOf('>') + 1, seed.lastIndexOf('<')));
      root.prepend(sc);
    }
    NS._mergeSeed?.(root);
    NS.scanAndLoadCSS?.(root);
    const u = rU ? new URL(rU, document.baseURI) : location;
    const prevPath = location.pathname + location.search, path = u.pathname + u.search;
    const inv = (s) => NS.invalidate?.(NS._unlocalize?.(s) ?? s);
    inv(prevPath);
    if (path !== prevPath) inv(path);
    NS._navShown = (NS._navShown || 0) + 1;
    dispatchEvent(new CustomEvent('gofastr:navigate', {
      detail: { path, prevPath, cached: false, root },
    }));
    return true;
  }

  const noH = (x) => { const p = new URL(x, document.baseURI); p.hash = ''; return p.href; };

  async function runForm(f, roots, sub, id, h) {
    const lead = roots[0], sts = roots.map(h.stOf), st = sts[0], ep = NS._navShown;
    const u = lead.dataset.huiUploadUrl || sub?.getAttribute('formaction') || f.getAttribute('action') || location.href;
    if (!h.sameO(u)) { for (const rs of sts) rs.active = false; return; }
    const fid = (f._huiFormRun = (f._huiFormRun || 0) + 1);
    const tH = noH(u), m = (sub?.getAttribute('formmethod') || f.getAttribute('method') || 'POST').toUpperCase();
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
          if (f._huiFormRun !== fid) return;
          const p = t > 0 ? Math.round((l / t) * 100) : 0;
          roots.forEach((r, i) => {
            if (sts[i].runID !== id) return;
            sts[i].percent = p; h.prog(r, p, h.pct(r, p), true);
            h.emit(r, 'upload-progress', { loaded: l, total: t, percent: p, overallLoaded: l, overallTotal: t, overallPercent: p });
          });
        },
      });
      if (f._huiFormRun !== fid || sts.some((s) => s.runID !== id)) {
        roots.forEach((r, i) => {
          if (sts[i].runID !== id) return;
          sts[i].active = false;
          h.settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!h.inpOf(r)?.files.length, 'upload-cancel', {}, true);
        });
        return;
      }
      const isOK = x.status >= 200 && x.status < 300;
      if (!isOK || !ed) f.dispatchEvent(new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok: isOK } }));
      if (isOK) {
        const j = h.pJSON(x.responseText), rU = x.responseURL, isHTML = /text\/html/i.test(gh(x, 'Content-Type'));
        roots.forEach((r, i) => {
          sts[i].active = false; sts[i].percent = 100;
          h.settle(r, 'done', 100, r.dataset.huiUploadDone || '', true, !!h.inpOf(r)?.files.length, 'upload-complete', { results: j ? [j] : [], keys: j?.key ? [j.key] : [], status: x.status });
        });
        if (rU && h.sameO(rU) && noH(rU) !== tH) nav(rU);
        else if (isHTML && x.responseText && !swapHTML(x.responseText, rU) && rU && h.sameO(rU)) nav(rU);
        return;
      }
      const rep = () => NS._formErrors?.report?.(f, x.status, x.responseText, {}, ep);
      if (NS._formErrors?.report) rep(); else NS.loadModule?.('formerrors')?.then(rep).catch(() => {});
      roots.forEach((r, i) => { sts[i].active = false; fail(r, sts[i], x.status, h); });
    } catch {
      const ab = sts.some((s) => s.aborted || s.runID !== id);
      roots.forEach((r, i) => {
        if (sts[i].runID !== id) return;
        sts[i].active = false;
        if (ab) h.settle(r, 'canceled', 0, r.dataset.huiUploadCanceled || '', false, !!h.inpOf(r)?.files.length, 'upload-cancel', {}, true);
        else fail(r, sts[i], 0, h);
      });
    } finally {
      f.removeEventListener('input', mk); f.removeEventListener('change', mk);
      if (f._huiFormRun === fid) f.removeAttribute('aria-busy');
    }
  }

  (NS._uploadMod ||= {}).form = runForm;
  (NS._moduleScanners ||= {})[NAME] = function () {};
})();
