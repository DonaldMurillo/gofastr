// hydrate.js: progressive hydration engine (spec fragment `hydrate`, boot class).
// Owns marker discovery, scanner activation, detach callbacks, and the single MutationObserver.

  let _markers = _registered;
  const _detach = new Set();

  function _runScanners(root) {
    for (const name in _G._moduleScanners) {
      if (_isModuleLoaded(name)) try { _G._moduleScanners[name](root); } catch (_) {}
    }
  }

  function _scanForModules(root) {
    const scope = root?.querySelectorAll ? root : D;
    for (const { name, selector, idle } of _markers) {
      if (_isModuleLoaded(name)) continue;
      if (!(scope.matches?.(selector) || scope.querySelector(selector))) continue;
      const load = () => loadModule(name).catch(() => {});
      idle ? (window.requestIdleCallback || setTimeout)(load) : load();
    }
  }

  function _startHydration(onNode, onAttr, attributeFilter) {
    if (window.MutationObserver) new MutationObserver((mutations) => {
      let rm;
      for (const m of mutations) {
        if (m.attributeName) onAttr(m.target);
        else if (!m.addedNodes.length && m.target.hasAttribute?.('data-cui-signal')) _runScanners(m.target);
        if (m.removedNodes.length) rm = 1;
        for (const node of m.addedNodes) {
          if (node.nodeType !== 1 || !D.contains(node)) continue;
          _scanForModules(node);
          onNode?.(node);
          _runScanners(node);
        }
      }
      if (rm) for (const fn of _detach) fn();
    }).observe(D === document ? D.body : D, { childList: true, subtree: true, attributeFilter });
    _scanForModules(D);
  }
