// headless-overlay: the behaviour module for headless.Overlay — inline
// top-layer <dialog> overlays (center modals, start/end edge drawers, and
// bottom sheets). Delegates Tab containment and focus handoff to the shared
// runtime overlay primitive (Requires("overlay")), locks viewport scroll via
// NS.doc.lockScroll, supports backdrop/Escape/close-button/drag dismissal,
// and restores focus to the opening trigger on close.
(function () {
  'use strict';
  const NAME = 'headless-overlay';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const owners = new WeakMap();
  const triggers = new WeakMap();
  const wired = new WeakSet();
  const lockers = new Set();
  let detachWatcher = null;
  let seq = 0;

  function lockOwner(root) {
    let id = owners.get(root);
    if (!id) { id = 'overlay:' + (++seq); owners.set(root, id); }
    return id;
  }

  function lock(root) {
    lockers.add(root);
    if (NS.doc) NS.doc.lockScroll(lockOwner(root));
    syncDetachWatcher();
  }

  function unlock(root) {
    lockers.delete(root);
    if (NS.doc) NS.doc.unlockScroll(lockOwner(root));
    syncDetachWatcher();
  }

  function releaseDetached() {
    for (const root of Array.from(lockers)) {
      if (!root.isConnected) {
        triggers.delete(root);
        const dlg = dialogOf(root);
        if (dlg && dlg.open) {
          if (typeof dlg.close === 'function') dlg.close();
          else dlg.removeAttribute('open');
        }
        unlock(root);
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

  function dialogOf(root) {
    return root ? root.querySelector(':scope > dialog[data-hui-overlay-dialog]') : null;
  }

  function panelOf(root) {
    return root ? root.querySelector(':scope > dialog[data-hui-overlay-dialog] > [data-hui-overlay-panel]') : null;
  }

  function triggerOf(root) {
    return root ? root.querySelector(':scope > [data-hui-overlay-trigger]') : null;
  }

  function resolveOverlay(id) {
    if (!id) return null;
    const el = document.getElementById(id);
    if (!el) return null;
    return el.hasAttribute('data-hui-overlay') ? el : el.closest('[data-hui-overlay]');
  }

  function wireDialog(root) {
    const dlg = dialogOf(root);
    if (!dlg || wired.has(dlg)) return;
    wired.add(dlg);

    dlg.addEventListener('cancel', function (e) {
      // Defer Escape to any nested open drawer or dropdown inside this dialog.
      if (dlg.querySelector('[data-hui-pane-mode="overlay"],[data-cui-dropdown-open]')) {
        e.preventDefault();
      }
    });

    dlg.addEventListener('click', function (e) {
      if (root.hasAttribute('data-hui-overlay-no-backdrop-close')) return;
      if (e.target === dlg) closeOverlay(root);
    });

    dlg.addEventListener('keydown', function (e) {
      if (e.key !== 'Tab' || !dlg.open) return;
      const panel = panelOf(root) || dlg;
      NS._overlay?.trapTab(e, panel);
    });

    dlg.addEventListener('close', function () {
      // Native close events are queued. A later open owns the scroll lock and focus.
      if (!dlg.open && triggers.has(root)) finishClose(root);
      root.dispatchEvent(new CustomEvent('overlay:close', { bubbles: true }));
    });
  }

  function finishClose(root) {
    unlock(root);
    const inlineTrig = triggerOf(root);
    if (inlineTrig) inlineTrig.setAttribute('aria-expanded', 'false');
    const trig = triggers.get(root) || inlineTrig;
    triggers.delete(root);
    if (trig && trig.isConnected) {
      try { trig.focus({ preventScroll: true }); } catch (_) {}
    }
  }

  function openOverlay(root, trig) {
    if (!root) return;
    wireDialog(root);
    const dlg = dialogOf(root);
    if (!dlg || dlg.open) return;
    triggers.set(root, trig || document.activeElement);
    const inlineTrig = triggerOf(root);
    if (inlineTrig) inlineTrig.setAttribute('aria-expanded', 'true');
    if (typeof dlg.showModal === 'function') dlg.showModal();
    else dlg.setAttribute('open', '');
    lock(root);
    NS._overlay?.focusFirst(panelOf(root) || dlg, false);
    const placement = root.getAttribute('data-hui-overlay-placement') || 'center';
    root.dispatchEvent(new CustomEvent('overlay:open', { bubbles: true, detail: { placement } }));
  }

  function closeOverlay(root) {
    if (!root) return;
    const dlg = dialogOf(root);
    if (!dlg || !dlg.open) return;
    if (typeof dlg.close === 'function') dlg.close();
    else dlg.removeAttribute('open');
  }

  document.addEventListener('click', function (e) {
    const t = e.target && e.target.closest;
    if (!t) return;
    const openTrig = e.target.closest('[data-hui-overlay-trigger]');
    if (openTrig) {
      const root = openTrig.closest('[data-hui-overlay]');
      if (root) { e.preventDefault(); openOverlay(root, openTrig); }
      return;
    }
    const extOpen = e.target.closest('[data-hui-overlay-open]');
    if (extOpen) {
      const root = resolveOverlay(extOpen.getAttribute('data-hui-overlay-open'));
      if (root) { e.preventDefault(); openOverlay(root, extOpen); }
      return;
    }
    const closeTrig = e.target.closest('[data-hui-overlay-close]');
    if (closeTrig) {
      const targetId = closeTrig.getAttribute('data-hui-overlay-close');
      const root = targetId ? resolveOverlay(targetId) : closeTrig.closest('[data-hui-overlay]');
      if (root) { e.preventDefault(); closeOverlay(root); }
    }
  });

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    if (scope.matches && scope.matches('[data-hui-overlay]')) wireDialog(scope);
    for (const el of scope.querySelectorAll('[data-hui-overlay]')) wireDialog(el);
  }

  NS.openOverlay = function (id) { openOverlay(resolveOverlay(id), null); };
  NS.closeOverlay = function (id) { closeOverlay(resolveOverlay(id)); };
  NS._closeOverlay = function (el) {
    if (!el || !el.closest) return;
    closeOverlay(el.closest('[data-hui-overlay]'));
  };

  window.addEventListener('gofastr:navigate', releaseDetached);

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
