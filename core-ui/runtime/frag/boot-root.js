  // Only explicitly scoped behaviors are in the manifest for this document.
  const _moduleMarkers = [];
  _G.root = D;
  // HTML signal updates hydrate the fragment. The host owns its stylesheets.
  _G.scanAndLoadCSS = () => {};
  const fetchModule = _G.loadModule;
  _G.loadModule = name => _registered.some(m => m.name === name)
    ? fetchModule(name) : Promise.reject(new Error('module outside hydration root'));
  new MutationObserver(records => {
    for (const record of records) {
      for (const node of record.addedNodes) {
        if (node.nodeType !== 1 || !D.contains(node)) continue;
        _scanForModules(node);
        _runScanners(node);
      }
    }
  }).observe(D, { childList: true, subtree: true });
  _scanForModules(D);
