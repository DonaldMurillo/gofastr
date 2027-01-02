// hydrate.js: progressive hydration engine (spec fragment `hydrate`, boot class).
// Owns marker discovery, scanner activation, detach callbacks, and the single MutationObserver.

  let _markers = _registered, _mC, _mS;
  const _detach = new Set();

  function _runScanners(r) {
    for (const n in _G._moduleScanners) if (_isModuleLoaded(n)) try { _G._moduleScanners[n](r); } catch (_) {}
  }

  function _scanForModules(r) {
    const k = Object.keys(_G.loadedModules).length + _markers.length * 1e4;
    if (_mC !== k) _mC = k, _mS = _markers.filter((m) => !_isModuleLoaded(m.name)).map((m) => m.selector).join(',');
    const s = r?.querySelectorAll ? r : D, has = (q) => s.matches?.(q) || s.querySelector(q);
    if (!_mS || !has(_mS)) return;
    for (const { name, selector, idle } of _markers) {
      if (_isModuleLoaded(name) || !has(selector)) continue;
      const f = () => loadModule(name).catch(() => {});
      idle ? (window.requestIdleCallback || setTimeout)(f) : f();
    }
  }

  function _startHydration(onNode, onAttr, af) {
    if (window.MutationObserver) {
      const run = (ms) => {
        let rm, sig;
        const add = new Set();
        for (const m of ms) {
          if (m.attributeName) m.attributeName === 'data-cui-signal' ? sig = 1 : onAttr?.(m.target);
          else if (!m.addedNodes.length && m.target.hasAttribute?.('data-cui-signal')) _runScanners(m.target);
          if (m.removedNodes.length) rm = sig = 1;
          for (const n of m.addedNodes) if (n.nodeType === 1 && D.contains(n)) add.add(n), sig = 1;
        }
        if (sig) _G._sigMap = 0;
        for (const n of add) {
          let p = n;
          while ((p = p.parentNode) && !add.has(p));
          p || (_scanForModules(n), onNode?.(n), _runScanners(n));
        }
        if (rm) for (const fn of _detach) fn();
      };
      const mo = new MutationObserver(run);
      mo.observe(D === document ? D.body : D, { childList: true, subtree: true, attributeFilter: [...(af || []), 'data-cui-signal'] });
      let q = [];
      _G._flushMut = () => {
        const r = mo.takeRecords();
        if (r.length) _G._sigMap = 0, q.length || Promise.resolve().then(() => run(q.splice(0))), q.push(...r);
      };
    }
    _scanForModules(D);
  }
