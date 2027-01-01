// The FileDropzone preview adapter: binds [data-fui-dropzone-preview] inputs
// and delegates object-URL rendering, img.decode() tracking, and SPA/pagehide
// revocation to the single headless-upload-preview engine (NS._renderPreviewBox).
(function () {
  'use strict';
  const NAME = 'filedropzone';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;

  function draw(input) {
    if (!input?.id) return;
    const box = document.querySelector('[data-fui-dropzone-preview-for="' + CSS.escape(input.id) + '"]');
    if (!box) return;
    const run = () => {
      if (!box.isConnected) return;
      NS._renderPreviewBox?.(
        box,
        input,
        box.getAttribute('data-fui-dropzone-preview-mode') || 'strip',
        box.getAttribute('data-fui-dropzone-preview-current') || '',
        'fui-drop__preview',
        'data-state'
      );
    };
    if (NS._renderPreviewBox) run();
    else NS.loadModule?.('headless-upload-preview')?.then(run).catch(() => {});
  }

  document.addEventListener('change', (e) => {
    const t = e.target;
    if (t?.tagName === 'INPUT' && t.type === 'file' && t.hasAttribute('data-fui-dropzone-preview')) draw(t);
  });
  document.addEventListener('reset', (e) => setTimeout(() => {
    for (const i of document.querySelectorAll('input[data-fui-dropzone-preview]')) {
      if (i.form === e.target) draw(i);
    }
  }));

  function within(root, sel) {
    const out = [];
    if (root.matches?.(sel)) out.push(root);
    if (root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }
  function scan(root) {
    const scope = root?.querySelectorAll ? root : document;
    for (const i of within(scope, 'input[data-fui-dropzone-preview]')) {
      if (i.files?.length) draw(i);
    }
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
