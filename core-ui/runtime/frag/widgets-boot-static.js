// widgets-boot-static.js (spec fragment `widgets-boot-static`, boot class; deps: kernel, widgets-delegators).
// Static counterpart of widgets-boot (mutually exclusive): reads dumped /__gofastr/widgets.json.

  _fetch('/__gofastr/widgets.json', { headers: { 'X-Gofastr-Widget-Discovery': '1' } })
    .then((r) => (r.ok && !r.redirected ? r.json() : null))
    .then(async (list) => {
      try { await _bootWidgets(list); } catch (_) {}
      _wcr();
    })
    .catch(() => { _wcr(); })
    .then(() => _wsynced(_bootPath));

  window.addEventListener('gofastr:navigate', (e) => {
    const path = ((e && e.detail && e.detail.path) || location.pathname).split('?')[0];
    _wready.then(() => {
      if (_G._widgetCatalog && _G._catalogPass) return _G._catalogPass(Object.values(_G._widgetCatalog));
    }).catch(() => {}).then(() => _wsynced(path));
  });
