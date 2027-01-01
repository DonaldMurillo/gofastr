// headless-upload-preview: single object-URL preview engine for both
// [data-hui-drop-preview-for] containers (strip, avatar, cover) and custom
// item-template [data-hui-drop-item-preview] slots, with automatic URL
// revocation, img.decode() loading state, and CurrentPreviewURL restore.
(function () {
  'use strict';
  const NAME = 'headless-upload-preview';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const doc = document;

  const byBox = new WeakMap(), all = new Set();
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
  window.addEventListener('pagehide', () => { for (const u of all) try { URL.revokeObjectURL(u); } catch {} all.clear(); });

  function renderItems(root, input) {
    const list = root?.querySelector('[data-hui-drop-list]');
    if (!list) return;
    revoke(list);
    const files = [...(input.files || [])];
    for (const row of list.querySelectorAll('[data-hui-drop-item-index]')) {
      const pv = row.querySelector('[data-hui-drop-item-preview]');
      if (!pv) continue;
      const f = files[+row.getAttribute('data-hui-drop-item-index')];
      if (f && f.type && f.type.toLowerCase().startsWith('image/')) {
        pv.hidden = false;
        const img = pv.tagName === 'IMG' ? pv : pv.querySelector('img') || pv.appendChild(doc.createElement('img'));
        loadImg(list, f, img);
      } else {
        pv.hidden = true;
      }
    }
  }

  function render(input) {
    if (!input || !input.id) return;
    const boxes = doc.querySelectorAll('[data-hui-drop-preview-for="' + CSS.escape(input.id) + '"]');
    if (!boxes.length) return;
    const imgs = [...(input.files || [])].filter((f) => f.type && f.type.toLowerCase().startsWith('image/'));
    for (const box of boxes) {
      revoke(box);
      box.textContent = '';
      const mode = box.dataset.huiDropPreviewMode || 'strip';
      if (!imgs.length) {
        const cur = box.dataset.huiDropPreviewCurrent || '';
        if (cur) {
          const img = doc.createElement('img');
          img.src = cur;
          img.alt = input.getAttribute('aria-label') || '';
          box.appendChild(img);
          box.setAttribute('data-hui-drop-preview-state', 'ready');
        } else {
          box.setAttribute('data-hui-drop-preview-state', 'empty');
        }
        continue;
      }
      box.setAttribute('data-hui-drop-preview-state', 'loading');
      const pick = mode === 'strip' ? imgs : [imgs[0]];
      let left = pick.length;
      const done = () => { if (--left <= 0 && box.isConnected) box.setAttribute('data-hui-drop-preview-state', 'ready'); };
      for (const f of pick) {
        const img = doc.createElement('img');
        box.appendChild(img);
        loadImg(box, f, img, done);
      }
    }
  }

  doc.addEventListener('hui:upload-change', (e) => {
    const r = e.target?.closest?.('[data-hui-drop]');
    const inp = r && doc.getElementById(r.dataset.huiDropInput);
    if (!inp) return;
    render(inp);
    renderItems(r, inp);
  });
  doc.addEventListener('change', (e) => {
    const t = e.target;
    if (t?.type === 'file' && t.id) render(t);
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
  }
  scan(doc);
  NS._previewItems = renderItems;
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
