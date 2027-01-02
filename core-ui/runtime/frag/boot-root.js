  // The host owns its stylesheets, so signal updates load none.
  const _noCSS = () => {};
  _G.root = D;
  _G.scanAndLoadCSS = _noCSS;
  _startHydration();
