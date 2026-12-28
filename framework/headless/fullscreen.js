// Headless fullscreen panel: promotes the single live content node into a
// native top-layer <dialog> (showModal) so full-screen shells work edge-to-edge
// on both desktop and iOS Safari without duplicate IDs or lost state, and moves
// the node straight back inline on close or Escape.
(function () {
  'use strict';
  const NAME = 'headless-fullscreen';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const armed = new WeakSet();
  const owners = new WeakMap();
  const cleanups = new WeakMap();
  const lockers = new Set();
  let detachWatcher = null;
  let seq = 0;

  function lockOwner(root) {
    let id = owners.get(root);
    if (!id) { id = 'fullscreen:' + (++seq); owners.set(root, id); }
    return id;
  }

  function lock(root) {
    lockers.add(root);
    NS.doc?.lockScroll(lockOwner(root));
    syncDetachWatcher();
  }

  function unlock(root) {
    lockers.delete(root);
    NS.doc?.unlockScroll(lockOwner(root));
    syncDetachWatcher();
  }

  function releaseDetached() {
    for (const root of Array.from(lockers)) {
      if (!root.isConnected) {
        const cleanup = cleanups.get(root);
        if (cleanup) cleanup();
        else unlock(root);
      }
    }
  }

  function syncDetachWatcher() {
    if (lockers.size > 0 && !detachWatcher && typeof MutationObserver === 'function' && document.body) {
      detachWatcher = new MutationObserver(releaseDetached);
      detachWatcher.observe(document.body, { childList: true, subtree: true });
    } else if (lockers.size === 0 && detachWatcher) {
      detachWatcher.disconnect();
      detachWatcher = null;
    }
  }

  function within(root, sel) {
    const out = [];
    if (root && root.matches && root.matches(sel)) out.push(root);
    if (root && root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }

  function arm(root) {
    if (armed.has(root)) return;
    const trigger = root.querySelector('[data-hui-fullscreen-trigger]');
    const slot = root.querySelector('[data-hui-fullscreen-slot]');
    const content = root.querySelector('[data-hui-fullscreen-content]');
    const dialog = root.querySelector('[data-hui-fullscreen-dialog]');
    const body = root.querySelector('[data-hui-fullscreen-body]');
    const closeBtn = root.querySelector('[data-hui-fullscreen-close]');
    if (!trigger || !slot || !content || !dialog || !body || !closeBtn) return;
    armed.add(root);

    const triggerOnly = slot.hasAttribute('hidden');

    function open() {
      if (dialog.open) return;
      if (content.parentNode !== body) body.appendChild(content);
      root.setAttribute('data-hui-fullscreen-open', '');
      content.setAttribute('data-hui-fullscreen-open', '');
      trigger.setAttribute('aria-expanded', 'true');
      lock(root);
      dialog.returnValue = '';
      try {
        dialog.showModal();
      } catch {
        dialog.setAttribute('open', '');
      }
      window.dispatchEvent(new Event('resize'));
    }

    function teardownState() {
      if (!triggerOnly && content.parentNode !== slot) slot.appendChild(content);
      root.removeAttribute('data-hui-fullscreen-open');
      content.removeAttribute('data-hui-fullscreen-open');
      trigger.setAttribute('aria-expanded', 'false');
      unlock(root);
    }

    function restore() {
      if (dialog.open) return;
      teardownState();
      window.dispatchEvent(new Event('resize'));
      try { trigger.focus({ preventScroll: true }); } catch {}
    }

    cleanups.set(root, () => {
      if (dialog.open) {
        if (typeof dialog.close === 'function') dialog.close();
        else dialog.removeAttribute('open');
      }
      teardownState();
    });

    function close() {
      if (!dialog.open) return;
      dialog.close();
    }

    // History copies the open attribute, but cannot restore the top layer.
    // The value tells a nested pane host that no reader closed this.
    if (dialog.open && !dialog.matches(':modal')) dialog.close('restored');

    trigger.addEventListener('click', open);
    closeBtn.addEventListener('click', close);

    // Let nested overlays (e.g. a PaneHost mobile drawer, Menu, or inner dialog)
    // consume Escape first before closing the outer fullscreen dialog.
    dialog.addEventListener('cancel', (e) => {
      if (dialog.querySelector('[data-hui-pane-mode="overlay"][data-hui-pane-open], dialog[open], [popover]:popover-open')) {
        e.preventDefault();
      }
    });

    dialog.addEventListener('close', restore);
  }

  function scan(scope) {
    for (const r of within(scope || document, '[data-hui-fullscreen]')) arm(r);
  }

  window.addEventListener('gofastr:navigate', releaseDetached);

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
