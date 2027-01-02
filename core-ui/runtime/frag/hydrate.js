// hydrate.js: progressive hydration engine (spec fragment `hydrate`, boot class).
// Owns marker discovery, scanner activation, detach callbacks, and the single MutationObserver.

  let _markers = _registered, _mC, _mS;
  const _detach = new Set();

  function _runScanners(r) {
    for (const n in _G._moduleScanners) if (_isModuleLoaded(n)) try { _G._moduleScanners[n](r); } catch (_) {}
  }

  function _scanForModules(r) {
    const k = _markers.length + '|' + Object.keys(_G.loadedModules).filter(_isModuleLoaded);
    if (_mC !== k) _mC = k, _mS = _markers.filter((m) => m.selector && !_isModuleLoaded(m.name)).map((m) => m.selector).join(',');
    const s = r?.querySelectorAll ? r : D, has = (q) => s.matches?.(q) || s.querySelector(q);
    if (!_mS) return;
    try { if (!has(_mS)) return; } catch (_) {}
    for (const { name, selector, idle } of _markers) {
      if (!selector || _isModuleLoaded(name)) continue;
      let ok;
      try { ok = has(selector); } catch (_) { continue; }
      if (!ok) continue;
      const f = () => loadModule(name).catch(() => {});
      idle ? (window.requestIdleCallback || setTimeout)(f) : f();
    }
  }

  function _startHydration(onNode, onAttr, af) {
    if (window.MutationObserver) new MutationObserver((ms) => {
      let rm;
      const add = new Set();
      for (const m of ms) {
        if (m.attributeName) onAttr?.(m.target);
        else if (!m.addedNodes.length && m.target.hasAttribute?.('data-cui-signal')) _runScanners(m.target);
        if (m.removedNodes.length) rm = 1;
        for (const n of m.addedNodes) if (n.nodeType === 1 && D.contains(n)) add.add(n);
      }
      if (rm) for (const fn of _detach) fn();
      for (const n of add) {
        if (!D.contains(n)) continue;
        let p = n;
        while ((p = p.parentNode) && !add.has(p));
        p || (_scanForModules(n), onNode?.(n), _runScanners(n));
      }
    }).observe(D === document ? D.body : D, { childList: true, subtree: true, attributeFilter: af });
    _scanForModules(D);
  }
