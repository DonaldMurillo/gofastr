// headless-upload: validation (size, type, count, total), append queue,
// per-file removal, clipboard paste, custom item templates, trigger sync,
// and hui:upload-change events. Image previews live in headless-upload-preview.
(function () {
  'use strict';
  const NAME = 'headless-upload';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const doc = document, on = (t, ev, fn, o) => t.addEventListener(ev, fn, o);
  const q = (n, s) => n.querySelector(s), qa = (n, s) => n.querySelectorAll(s);
  const inpOf = (r) => r && doc.getElementById(r.dataset.huiDropInput);
  const fireChange = (i) => i.dispatchEvent(new Event('change', { bubbles: true }));
  const fmt = (n) => (NS.formatNumber ? NS.formatNumber(n) : String(n));
  const kept = new WeakMap();

  const fmtSize = (b) => b < 1024 ? fmt(b) + ' B' : b < 1048576 ? fmt(Math.round(b / 102.4) / 10) + ' KB' : fmt(Math.round(b / 104857.6) / 10) + ' MB';
  const accepts = (f, types) => {
    const m = (f.type || '').toLowerCase();
    return types.some((t) => t.startsWith('.') ? f.name.toLowerCase().endsWith(t) : !m || t === '*/*' || (t.endsWith('/*') ? m.startsWith(t.slice(0, -1)) : m === t));
  };
  const setFiles = (i, fs) => { const dt = new DataTransfer(); for (const f of fs) dt.items.add(f); i.files = dt.files; };
  const fkey = (f) => f.name + '\x00' + f.size + '\x00' + f.lastModified;
  const sub = (s, k, v) => (s || '').replaceAll(k, () => v);

  function clearErr(box, i) {
    const err = doc.getElementById(i.id + '-error');
    if (!err || !box.contains(err) || !err.hasAttribute('data-hui-field-error')) return;
    const refs = (i.getAttribute('aria-describedby') || '').split(/\s+/).filter((id) => id && id !== err.id);
    if (refs.length) i.setAttribute('aria-describedby', refs.join(' '));
    else i.removeAttribute('aria-describedby');
    i.removeAttribute('aria-invalid');
    err.remove();
  }
  function showErr(box, i, msg) {
    const p = doc.createElement('p');
    p.setAttribute('data-hui-field-error', 'live');
    p.setAttribute('data-hui-drop-error', '');
    p.setAttribute('role', 'alert');
    p.textContent = msg; p.id = i.id + '-error';
    i.setAttribute('aria-invalid', 'true');
    i.setAttribute('aria-describedby', (p.id + ' ' + (i.getAttribute('aria-describedby') || '')).trim());
    box.append(p);
  }
  function renderList(r, inp) {
    const list = q(r, '[data-hui-drop-list]'), tpl = q(r, 'template[data-hui-drop-item-template]');
    r._list = !!(tpl || r.hasAttribute('data-hui-drop-removable'));
    if (!list || !r._list) return;
    list.textContent = '';
    const rmFmt = r.dataset.huiDropRemoveLabel || '';
    let hasItemPreview = false;
    [...(inp.files || [])].forEach((f, i) => {
      if (tpl) {
        const frag = tpl.content.cloneNode(true), el = frag.firstElementChild;
        if (el) el.setAttribute('data-hui-drop-item-index', String(i));
        const n = q(frag, '[data-hui-drop-item-name]'); if (n) n.textContent = f.name;
        const s = q(frag, '[data-hui-drop-item-size]'); if (s) s.textContent = fmtSize(f.size);
        if (q(frag, '[data-hui-drop-item-preview]')) hasItemPreview = true;
        const b = q(frag, '[data-hui-drop-item-remove]');
        if (b) { b.setAttribute('data-hui-drop-item-index', String(i)); if (rmFmt) b.setAttribute('aria-label', sub(rmFmt, '{{name}}', f.name)); }
        const pr = q(frag, '[data-hui-drop-item-progress]'); if (pr) pr.hidden = true;
        const st = q(frag, '[data-hui-drop-item-status]'); if (st) st.textContent = '';
        list.appendChild(frag);
        return;
      }
      const li = doc.createElement('li'), sp = doc.createElement('span'), b = doc.createElement('button');
      li.setAttribute('data-hui-drop-item-index', String(i));
      sp.setAttribute('data-hui-drop-item-name', ''); sp.textContent = f.name;
      b.type = 'button'; b.setAttribute('data-hui-drop-item-remove', '');
      b.setAttribute('data-hui-drop-item-index', String(i));
      b.setAttribute('aria-label', rmFmt ? sub(rmFmt, '{{name}}', f.name) : f.name);
      b.textContent = '×';
      li.append(sp, b); list.appendChild(li);
    });
    if (hasItemPreview && !NS._previewItems && NS.loadModule) {
      NS.loadModule('headless-upload-preview').then(() => NS._previewItems?.(r, inp)).catch(() => {});
    }
  }
  const emitChange = (r, fs, rej) => r.dispatchEvent(new CustomEvent('hui:upload-change', {
    bubbles: true, detail: { files: [...fs], rejected: rej || null, count: fs.length, totalBytes: fs.reduce((a, f) => a + (f.size || 0), 0) },
  }));

  let telling, explicit;
  function validate(i) {
    const r = i.type === 'file' && i.closest('[data-hui-drop]');
    if (!r) return;
    const box = r.closest('[data-hui-field]') || r;
    const max = +r.dataset.huiDropMax || 0, maxF = +r.dataset.huiDropMaxFiles || 0, maxT = +r.dataset.huiDropMaxTotal || 0;
    const app = r.hasAttribute('data-hui-drop-append') && i.multiple;
    const inc = [...(i.files || [])], prev = kept.get(i) || [];
    let cand = inc;
    if (app && !explicit && inc.length && prev.length) {
      const seen = new Set(prev.map(fkey));
      cand = [...prev, ...inc.filter((f) => !seen.has(fkey(f)))];
    }
    const big = max > 0 && cand.find((f) => f.size > max * 1048576);
    const types = !r.dataset.huiDropType ? [] : i.accept.toLowerCase().split(',').map((t) => t.trim()).filter((t) => /^\.|\//.test(t));
    const badT = !big && types.length && cand.find((f) => !accepts(f, types));
    const many = !big && !badT && maxF > 0 && cand.length > maxF;
    const sum = cand.reduce((a, f) => a + (f.size || 0), 0);
    const overT = !big && !badT && !many && maxT > 0 && sum > maxT * 1048576;

    clearErr(box, i);
    let rej = null, msg = '';
    if (big) { rej = { reason: 'size', file: big }; msg = sub(sub(r.dataset.huiDropBig, '{{size}}', fmt(Math.ceil(big.size / 1048576))), '{{name}}', big.name); }
    else if (badT) { rej = { reason: 'type', file: badT }; msg = sub(sub(r.dataset.huiDropType, '{{accept}}', i.accept), '{{name}}', badT.name); }
    else if (many) { rej = { reason: 'count', max: maxF }; msg = sub(r.dataset.huiDropManyErr, '{{max}}', fmt(maxF)); }
    else if (overT) { rej = { reason: 'total_size', max: maxT }; msg = sub(sub(r.dataset.huiDropTotalErr, '{{size}}', fmt(Math.ceil(sum / 1048576))), '{{max}}', fmt(maxT)); }
    if (rej) {
      if (app && prev.length && !explicit) setFiles(i, prev);
      else { i.value = ''; kept.set(i, []); }
      showErr(box, i, msg);
    } else {
      if (app && cand.length !== inc.length) setFiles(i, cand);
      kept.set(i, [...(i.files || [])]);
    }
    const final = [...(i.files || [])], clr = q(r, '[data-hui-drop-clear]');
    if (clr) clr.hidden = !rej && !final.length;
    renderList(r, i);
    emitChange(r, final, rej);
  }

  on(doc, 'change', (e) => { if (!telling) validate(e.target); }, true);
  on(doc, 'paste', (e) => {
    const r = e.target?.closest?.('[data-hui-drop][data-hui-drop-paste]') || doc.activeElement?.closest?.('[data-hui-drop][data-hui-drop-paste]');
    const fs = r && e.clipboardData?.files, i = fs?.length && inpOf(r);
    if (!i || i.disabled) return;
    e.preventDefault();
    setFiles(i, i.multiple ? [...fs] : [fs[0]]);
    fireChange(i);
  });
  on(doc, 'reset', (e) => setTimeout(() => {
    for (const r of qa(doc, '[data-hui-drop]')) {
      const i = inpOf(r);
      if (i?.form !== e.target || i.files.length) continue;
      kept.set(i, []);
      const box = r.closest('[data-hui-field]') || r;
      if (q(box, '[data-hui-drop-error]')) clearErr(box, i);
      q(r, '[data-hui-drop-clear]')?.setAttribute('hidden', '');
      for (const s of qa(r, '[data-hui-drop-list],[data-hui-drop-status]')) s.textContent = '';
      emitChange(r, [], null);
    }
  }));
  on(doc, 'submit', (e) => {
    let box, clr;
    for (const no of qa(doc, '[data-hui-drop-error]')) {
      if (doc.getElementById(no.id.slice(0, -6))?.form !== e.target) continue;
      box = no.closest('[data-hui-field],[data-hui-drop]');
      clr = box && q(box, '[data-hui-drop-clear]:not([hidden])');
      if (clr) break;
    }
    if (!clr) return;
    e.preventDefault(); e.stopImmediatePropagation();
    clr.focus(); box.scrollIntoView({ block: 'nearest' });
  }, true);
  on(doc, 'click', (e) => {
    const rm = e.target?.closest?.('[data-hui-drop-item-remove]');
    const r = (rm || e.target?.closest?.('[data-hui-drop-clear]'))?.closest('[data-hui-drop]');
    const i = inpOf(r);
    if (!i) return;
    explicit = true;
    if (rm) {
      const idx = +rm.getAttribute('data-hui-drop-item-index'), cur = [...(i.files || [])];
      if (idx >= 0 && idx < cur.length) { cur.splice(idx, 1); setFiles(i, cur); kept.set(i, cur); }
    } else { i.value = ''; kept.set(i, []); }
    fireChange(i); explicit = false; i.focus();
  });

  function scan(scope) {
    const area = scope?.querySelectorAll ? scope : doc;
    for (const t of qa(area, '[data-hui-drop-trigger]')) {
      const i = doc.getElementById(t.getAttribute('for') || '');
      if (!i) continue;
      if (i.disabled) t.setAttribute('aria-disabled', 'true'); else t.removeAttribute('aria-disabled');
    }
    for (const i of qa(area, '[data-hui-drop] input[type="file"]')) {
      if (!i.files.length) continue;
      validate(i);
      if (!i.files.length) { telling = true; fireChange(i); telling = false; }
    }
  }
  scan(doc);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
