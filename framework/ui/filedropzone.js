// The FileDropzone preview module: renders picked images using
// URL.createObjectURL() (revoking previous URLs on replace, clear, reset, or
// pagehide so large images and multi-photo batches never bloat JS heap memory),
// tracks img.decode() loading state via data-state="loading|ready", and
// supports strip, cover, and avatar preview targets.
//
// Drag-and-drop forwarding, queue management, validation, and announcements
// remain in the headless drop modules on data-hui-drop* hooks.
(function () {
  'use strict';
  const NAME = 'filedropzone';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const urlsByContainer = new WeakMap();
  const allURLs = new Set();

  function revoke(container) {
    const urls = urlsByContainer.get(container);
    if (!urls) return;
    for (const u of urls) {
      try { URL.revokeObjectURL(u); } catch {}
      allURLs.delete(u);
    }
    urlsByContainer.delete(container);
  }

  function createTrackedURL(container, file) {
    const u = URL.createObjectURL(file);
    let urls = urlsByContainer.get(container);
    if (!urls) urlsByContainer.set(container, urls = []);
    urls.push(u);
    allURLs.add(u);
    return u;
  }

  window.addEventListener('pagehide', function () {
    for (const u of allURLs) {
      try { URL.revokeObjectURL(u); } catch {}
    }
    allURLs.clear();
  });

  function renderPreviews(input) {
    if (!input.id) return;
    const container = document.querySelector(
      '[data-fui-dropzone-preview-for="' + CSS.escape(input.id) + '"]'
    );
    if (!container) return;
    revoke(container);
    container.textContent = '';
    const files = input.files || [];
    const images = [];
    for (let i = 0; i < files.length; i++) {
      const f = files[i];
      if (f.type && f.type.toLowerCase().startsWith('image/')) images.push(f);
    }
    if (!images.length) {
      const current = container.getAttribute('data-fui-dropzone-preview-current') || '';
      if (current) {
        const img = document.createElement('img');
        img.className = 'fui-drop__preview';
        img.alt = input.getAttribute('aria-label') || '';
        img.src = current;
        img.setAttribute('data-state', 'ready');
        container.appendChild(img);
        container.setAttribute('data-state', 'ready');
      } else {
        container.setAttribute('data-state', 'empty');
      }
      return;
    }
    const mode = container.getAttribute('data-fui-dropzone-preview-mode') || 'strip';
    const picked = mode === 'strip' ? images : [images[0]];
    container.setAttribute('data-state', 'loading');
    let pending = picked.length;
    const finish = function () {
      pending--;
      if (pending <= 0 && container.isConnected) container.setAttribute('data-state', 'ready');
    };
    for (let i = 0; i < picked.length; i++) {
      const f = picked[i];
      const img = document.createElement('img');
      img.className = 'fui-drop__preview';
      img.alt = f.name;
      img.decoding = 'async';
      img.setAttribute('data-state', 'loading');
      img.src = createTrackedURL(container, f);
      container.appendChild(img);
      const onReady = function () {
        if (img.isConnected) img.setAttribute('data-state', 'ready');
        finish();
      };
      if (typeof img.decode === 'function') {
        img.decode().then(onReady, onReady);
      } else {
        img.addEventListener('load', onReady, { once: true });
        img.addEventListener('error', onReady, { once: true });
      }
    }
  }

  document.addEventListener('change', function (e) {
    const t = e.target;
    if (t && t.tagName === 'INPUT' && t.type === 'file' && t.hasAttribute('data-fui-dropzone-preview')) {
      renderPreviews(t);
    }
  });

  document.addEventListener('reset', function (e) {
    setTimeout(function () {
      for (const input of document.querySelectorAll('input[data-fui-dropzone-preview]')) {
        if (input.form === e.target) renderPreviews(input);
      }
    });
  });

  function within(root, sel) {
    const out = [];
    if (root.matches && root.matches(sel)) out.push(root);
    if (root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    for (const input of within(scope, 'input[data-fui-dropzone-preview]')) {
      if (input.files && input.files.length) renderPreviews(input);
    }
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
