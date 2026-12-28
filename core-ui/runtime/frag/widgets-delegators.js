// widgets-delegators.js (spec fragment `widgets-delegators`, boot class; deps: kernel).
// Shared by full, static, and embed compositions: catalog readiness Promise,
// catalog bootstrap helper, and eager data-cui-open / data-cui-toast click delegators.

  let _wcr;
  const _wready = new Promise((resolve) => { _wcr = resolve; });
  const _wsynced = (path) => dispatchEvent(new CustomEvent('gofastr:widgets-synced', { detail: { path } }));
  const _bootPath = location.pathname;

  async function _bootWidgets(list) {
    if (!Array.isArray(list) || !list.length) return;
    const cat = _G._widgetCatalog = _G._widgetCatalog || {};
    for (const item of list) cat[item.cfg.name] = item;
    await _G.loadModule('widgets');
    _wcr();
    await _G._catalogPass(list);
  }

  // Installed at boot before catalog fetch settles so early clicks queue on _wready.
  function _installEagerWidgetDelegators() {
    if (document.__fuiOpenDispatch) return;
    document.__fuiOpenDispatch = true;
    document.addEventListener('click', (e) => {
      const toastBtn = e.target.closest && e.target.closest('[data-cui-toast]');
      if (toastBtn) {
        e.preventDefault();
        try { _G._toastOrFallback(JSON.parse(toastBtn.getAttribute('data-cui-toast'))); } catch (_) {}
        return;
      }
      const btn = e.target.closest && e.target.closest('[data-cui-open]');
      if (!btn) return;
      const name = btn.getAttribute('data-cui-open');
      if (!name) return;
      e.preventDefault();
      const raw = btn.getAttribute('data-cui-deeplink') || '';
      const overrides = {};
      if (raw) {
        for (const pair of raw.split('&')) {
          const eq = pair.indexOf('=');
          if (eq < 0) continue;
          try { overrides[decodeURIComponent(pair.slice(0, eq))] = decodeURIComponent(pair.slice(eq + 1)); } catch (_) {}
        }
      }
      const anchorPref = btn.getAttribute('data-cui-popover-anchor');
      (async () => {
        await _G.loadModule('widgets').catch(() => {});
        await _wready;
        await _G.openWidget(name, { params: overrides, pushUrl: true, btn });
        if (anchorPref !== null) {
          await _G.loadModule('popover');
          _G._anchorPopover(name, btn, anchorPref || 'bottom');
        }
      })();
    });
  }
  _installEagerWidgetDelegators();
