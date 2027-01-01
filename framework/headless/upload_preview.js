// headless-upload-preview: CSP-safe data-URL image preview & custom
// item-template card renderer for [data-hui-drop-preview-for],
// [data-hui-drop-item-template], and ui.FileDropzone adapters. Uses
// FileReader.readAsDataURL so previews render under strict `img-src 'self' data:`
// CSP without requiring `blob:`, with generation guards against stale loads.
(function () {
  'use strict';
  const NAME = 'headless-upload-preview';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const doc = document, q = (n, s) => n.querySelector(s);
  const fmt = (n) => (NS.formatNumber ? NS.formatNumber(n) : String(n));
  const MAX_PREVIEW = 16 << 20;
  const gens = new WeakMap();
  const bump = (box) => { const g = (gens.get(box) || 0) + 1; gens.set(box, g); return g; };
  const isPreviewImg = (f) => !!f?.type && /^image\/(?!svg)/i.test(f.type) && f.size <= MAX_PREVIEW;

  function fmtSize(b) {
    if (b < 1024) return fmt(b) + ' B';
    const u = b < 1048576 ? 'kilobyte' : 'megabyte';
    const v = b < 1048576 ? Math.round(b / 102.4) / 10 : Math.round(b / 104857.6) / 10;
    try { return new Intl.NumberFormat(doc.documentElement.lang || undefined, { style: 'unit', unit: u, unitDisplay: 'short' }).format(v); } catch { return fmt(v); }
  }

  function loadImg(box, gen, file, img, onDone) {
    img.alt = file.name;
    img.decoding = 'async';
    img.setAttribute('data-state', 'loading');
    const ready = () => {
      if (gens.get(box) !== gen) return;
      if (img.isConnected) img.setAttribute('data-state', 'ready');
      if (onDone) onDone();
    };
    const rd = new FileReader();
    rd.onload = () => {
      if (gens.get(box) !== gen || !img.isConnected) return;
      img.src = rd.result;
      if (img.decode) img.decode().then(ready, ready);
      else { img.onload = img.onerror = ready; }
    };
    rd.onerror = ready;
    rd.readAsDataURL(file);
  }

  function renderBox(box, input, mode, cur, imgCls, stateAttr) {
    const gen = bump(box);
    box.textContent = '';
    const files = [...(input.files || [])], imgs = files.filter(isPreviewImg);
    if (!imgs.length) {
      if (!files.length && cur) {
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
    const done = () => { if (--left <= 0 && gens.get(box) === gen && box.isConnected) box.setAttribute(stateAttr, 'ready'); };
    for (const f of pick) {
      const img = doc.createElement('img');
      if (imgCls) img.className = imgCls;
      box.appendChild(img);
      loadImg(box, gen, f, img, done);
    }
  }

  const seen = new WeakMap();
  const sameF = (el, fs) => {
    const p = seen.get(el);
    return !!(p && p.length === fs.length && p.every((f, k) => f === fs[k]));
  };

  function renderItems(root, input) {
    const list = root && q(root, '[data-hui-drop-list]');
    const tpl = root && q(root, 'template[data-hui-drop-item-template]');
    if (!list || (!tpl && !root.hasAttribute('data-hui-drop-removable'))) return;
    const fs = [...(input.files || [])];
    seen.set(root, fs);
    const gen = bump(list);
    list.textContent = '';
    const rmFmt = root.dataset.huiDropRemoveLabel || '';
    fs.forEach((f, i) => {
      if (!tpl) {
        const li = doc.createElement('li'), sp = doc.createElement('span'), b = doc.createElement('button');
        li.setAttribute('data-hui-drop-item-index', String(i));
        sp.setAttribute('data-hui-drop-item-name', ''); sp.textContent = f.name;
        b.type = 'button'; b.setAttribute('data-hui-drop-item-remove', '');
        b.setAttribute('data-hui-drop-item-index', String(i));
        b.setAttribute('aria-label', rmFmt ? rmFmt.replaceAll('{{name}}', () => f.name) : f.name);
        b.textContent = '×';
        li.append(sp, b); list.appendChild(li);
        return;
      }
      const frag = tpl.content.cloneNode(true), el = frag.firstElementChild;
      if (el) el.setAttribute('data-hui-drop-item-index', String(i));
      const n = q(frag, '[data-hui-drop-item-name]'); if (n) n.textContent = f.name;
      const s = q(frag, '[data-hui-drop-item-size]'); if (s) s.textContent = fmtSize(f.size);
      const pv = q(frag, '[data-hui-drop-item-preview]');
      if (pv) {
        if (isPreviewImg(f)) {
          pv.hidden = false;
          loadImg(list, gen, f, pv.tagName === 'IMG' ? pv : pv.appendChild(doc.createElement('img')));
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
    const fs = [...(input.files || [])];
    const r = input.closest('[data-hui-drop]') || doc.querySelector('[data-hui-drop][data-hui-drop-input="' + CSS.escape(input.id) + '"]');
    const tpl = r && q(r, 'template[data-hui-drop-item-template]');
    const hasCardPrev = !!(tpl && q(tpl.content, '[data-hui-drop-item-preview]'));
    for (const box of doc.querySelectorAll('[data-hui-drop-preview-for="' + CSS.escape(input.id) + '"]')) {
      seen.set(box, fs);
      const mode = box.dataset.huiDropPreviewMode || 'strip';
      if (mode === 'strip' && hasCardPrev && fs.length) {
        bump(box);
        box.hidden = true;
        box.textContent = '';
        box.setAttribute('data-hui-drop-preview-state', 'empty');
        continue;
      }
      box.hidden = false;
      renderBox(box, input, mode, box.dataset.huiDropPreviewCurrent || '', '', 'data-hui-drop-preview-state');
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
      if (!inp) continue;
      const fs = [...(inp.files || [])];
      if (!sameF(box, fs) && (fs.length || (box.dataset.huiDropPreviewCurrent && !q(box, 'img')))) render(inp);
    }
    for (const r of area.querySelectorAll('[data-hui-drop]')) {
      const inp = doc.getElementById(r.dataset.huiDropInput);
      const fs = inp?.files?.length ? [...inp.files] : null;
      if (fs && !sameF(r, fs) && (q(r, 'template[data-hui-drop-item-template]') || r.hasAttribute('data-hui-drop-removable'))) renderItems(r, inp);
    }
  }
  scan(doc);
  NS._renderItems = renderItems;
  NS._renderPreviewBox = renderBox;
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
