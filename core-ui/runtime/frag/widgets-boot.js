// widgets-boot.js (spec fragment `widgets-boot`, boot class; deps: kernel, widgets-delegators).
// Fetches the live per-page widget catalog at boot and after SPA navigation.

  let _wg;
  _fetch(_lp('/__gofastr/widgets') + '?page=' + encodeURIComponent(_unlocalize(_bootPath)),
        { headers: { 'X-Gofastr-Widget-Discovery': '1' } })
    .then(async (r) => {
      if (!r.ok || r.redirected) return;
      const g = r.headers.get('X-Gofastr-Widgets-Global') === '1';
      const list = await r.json();
      if (!Array.isArray(list)) return;
      try {
        await _bootWidgets(list);
        _wg = g;
      } catch (_) {}
    })
    .catch(() => {})
    .then(() => { _wcr(); _wsynced(_bootPath); });

  window.addEventListener('gofastr:navigate', (e) => {
    const path = ((e && e.detail && e.detail.path) || location.pathname).split('?')[0];
    if (_wg) {
      Promise.resolve(_G._widgetCatalog && _G._catalogPass && _G._catalogPass(Object.values(_G._widgetCatalog)))
        .catch(() => {})
        .then(() => _wsynced(path));
      return;
    }
    _fetch(_lp('/__gofastr/widgets') + '?page=' + encodeURIComponent(_unlocalize(path)),
          { headers: { 'X-Gofastr-Widget-Discovery': '1' } })
      .then((r) => (r.ok && !r.redirected ? r.json() : null))
      .then(async (list) => {
        if (!Array.isArray(list) || !list.length) return;
        try { await _G.loadModule('widgets'); } catch (_) { return; }
        await _G._catalogPass(list);
      })
      .catch(() => {})
      .then(() => _wsynced(path));
  });
