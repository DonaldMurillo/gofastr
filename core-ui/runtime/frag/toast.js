  function _toastClick(e) {
    const btn = _E('closest', e.target, '[data-cui-toast]');
    if (!btn) return;
    e.preventDefault();
    try { _G._toastOrFallback(JSON.parse(btn.getAttribute('data-cui-toast'))); } catch (_) {}
    return true;
  }
