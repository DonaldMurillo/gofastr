  function _installToastDelegator() {
    if (document.__fuiToastDispatch) return;
    document.__fuiToastDispatch = true;
    document.addEventListener('click', _toastClick);
  }
  _installToastDelegator();

  _G._nativeGET = true;

  // The host router owns explicit destinations when the SPA router is absent.
  _G.navigate = (path, { replace = false, force = false } = {}) => {
    const url = new URL(path, document.baseURI);
    if (!_G._originOK(url) || !/^https?:$/.test(url.protocol)) return;
    const request = new CustomEvent('gofastr:requestnavigate', {
      cancelable: true, detail: { href: url.href, replace, force },
    });
    if (window.dispatchEvent(request)) console.warn('[gofastr] unhandled gofastr:requestnavigate');
  };
