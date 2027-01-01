// headless-upload-preview: single object-URL preview & custom item-template
// card renderer for [data-hui-drop-preview-for], [data-hui-drop-item-template],
// and ui.FileDropzone adapters. Automatically revokes URLs on replace, clear,
// reset, SPA detach, and pagehide.
(function () {
  'use strict';
  const NAME = 'headless-upload-preview';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const doc = document, q = (n, s) => n.querySelector(s);
  const fmt = (n) => (NS.formatNumber ? NS.formatNumber(n) : String(n));

  function fmtSize(b) {
    const u = b < 1024 ? 'byte' : b < 1048576 ? 'kilobyte' : 'megabyte';
    const v = b < 1024 ? b : b < 1048576 ? Math.round(b / 102.4) / 10 : Math.round(b / 104857.6) / 10;
    try { return new Intl.NumberFormat(doc.documentElement.lang || undefined, { style: 'unit', unit: u, unitDisplay: 'short' }).format(v); } catch { return fmt(v); }
  }

  const byBox = new Map(), all = new Set();
  function revoke(box) {
    const list = byBox.get(box);
    if (!list) return;
    for (const u of list) { try { URL.revokeObjectURL(u); } catch {} all.delete(u); }
    byBox.delete(box);
  }
  function makeURL(box, file) {
    const u = URL.createObjectURL(file);
    let list = byBox.get(box);
    if (!list) byBox.set(box, list = []);
    list.push(u);
    all.add(u);
    return u;
  }
  function loadImg(box, file, img, onDone) {
    img.alt = file.name;
    img.decoding = 'async';
    img.setAttribute('data-state', 'loading');
    img.src = makeURL(box, file);
    const ready = () => { if (img.isConnected) img.setAttribute('data-state', 'ready'); if (onDone) onDone(); };
    if (img.decode) img.decode().then(ready, ready);
    else { img.onload = img.onerror = ready; }
  }
  window.addEventListener('pagehide', () => { for (const u of all) try { URL.revokeObjectURL(u); } catch {} all.clear(); byBox.clear(); });
  if (NS._detach) NS._detach.add(() => { for (const box of [...byBox.keys()]) if (!box.isConnected) revoke(box); });

  function renderBox(box, input, mode, cur, imgCls, stateAttr) {
    revoke(box);
    box.textContent = '';
    const imgs = [...(input.files || [])].filter((f) => f.type && f.type.toLowerCase().startsWith('image/'));
    if (!imgs.length) {
      if (cur) {
        const img = doc.createElement('img');
        if (imgCls) img.className = imgCls;
        img.src = cur;
        img.alt = input.getAttribute('aria-label') || '';
        img.setAttribute('data-state', 'ready');
        box.appendChild(img);
        box.setAttribute(stateAttr, 'ready');
      } else {
        box.setAttribute(stateAttr, 'empty');
      }
      return;
    }
    box.setAttribute(stateAttr, 'loading');
    const pick = mode === 'strip' ? imgs : [imgs[0]];
    let left = pick.length;
    const done = () => { if (--left <= 0 && box.isConnected) box.setAttribute(stateAttr, 'ready'); };
    for (const f of pick) {
      const img = doc.createElement('img');
      if (imgCls) img.className = imgCls;
      box.appendChild(img);
      loadImg(box, f, img, done);
    }
  }

  function renderItems(root, input) {
    const list = root && q(root, '[data-hui-drop-list]');
    const tpl = root && q(root, 'template[data-hui-drop-item-template]');
    if (!list || !tpl) return;
    revoke(list);
    list.textContent = '';
    const rmFmt = root.dataset.huiDropRemoveLabel || '';
    [...(input.files || [])].forEach((f, i) => {
      const frag = tpl.content.cloneNode(true), el = frag.firstElementChild;
      if (el) el.setAttribute('data-hui-drop-item-index', String(i));
      const n = q(frag, '[data-hui-drop-item-name]'); if (n) n.textContent = f.name;
      const s = q(frag, '[data-hui-drop-item-size]'); if (s) s.textContent = fmtSize(f.size);
      const pv = q(frag, '[data-hui-drop-item-preview]');
      if (pv) {
        if (f.type && f.type.toLowerCase().startsWith('image/')) {
          pv.hidden = false;
          loadImg(list, f, pv.tagName === 'IMG' ? pv : pv.appendChild(doc.createElement('img')));
        } else {
          pv.hidden = true;
        }
      }
      const b = q(frag, '[data-hui-drop-item-remove]');
      if (b) {
        b.setAttribute('data-hui-drop-item-index', String(i));
        if (rmFmt) b.setAttribute('aria-label', rmFmt.replaceAll('{{name}}', () => f.name));
      }
      const pr = q(frag, '[data-hui-drop-item-progress]'); if (pr) pr.hidden = true;
      const st = q(frag, '[data-hui-drop-item-status]'); if (st) st.textContent = '';
      list.appendChild(frag);
    });
  }

  function render(input) {
    if (!input || !input.id) return;
    for (const box of doc.querySelectorAll('[data-hui-drop-preview-for="' + CSS.escape(input.id) + '"]')) {
      renderBox(box, input, box.dataset.huiDropPreviewMode || 'strip', box.dataset.huiDropPreviewCurrent || '', '', 'data-hui-drop-preview-state');
    }
  }

  doc.addEventListener('hui:upload-change', (e) => {
    const r = e.target?.closest?.('[data-hui-drop]');
    const inp = r && doc.getElementById(r.dataset.huiDropInput);
    if (inp) render(inp);
  });
  doc.addEventListener('change', (e) => {
    const t = e.target;
    if (t?.type !== 'file' || !t.id) return;
    if (t.closest('[data-hui-drop]') || doc.querySelector('[data-hui-drop][data-hui-drop-input="' + CSS.escape(t.id) + '"]')) return;
    render(t);
  });
  doc.addEventListener('reset', (e) => setTimeout(() => {
    for (const box of doc.querySelectorAll('[data-hui-drop-preview-for]')) {
      const inp = doc.getElementById(box.dataset.huiDropPreviewFor || '');
      if (inp && inp.form === e.target) render(inp);
    }
  }));

  function scan(scope) {
    const area = scope?.querySelectorAll ? scope : doc;
    for (const box of area.querySelectorAll('[data-hui-drop-preview-for]')) {
      const inp = doc.getElementById(box.dataset.huiDropPreviewFor || '');
      if (inp && inp.files.length) render(inp);
    }
    for (const r of area.querySelectorAll('[data-hui-drop]')) {
      const inp = doc.getElementById(r.dataset.huiDropInput);
      if (inp && inp.files.length && q(r, 'template[data-hui-drop-item-template]')) renderItems(r, inp);
    }
  }
  scan(doc);
  NS._renderItems = renderItems;
  NS._renderPreviewBox = renderBox;
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
