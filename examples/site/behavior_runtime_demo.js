(function () {
  'use strict';
  const runtime = window.__gofastr ||= {};
  const name = 'site-runtime-demo';
  runtime.loadedModules ||= {};
  const isLoaded = key => Object.prototype.hasOwnProperty.call(runtime.loadedModules, key);
  if (isLoaded(name)) return;
  runtime.loadedModules[name] = true;

  const selector = '[data-site-runtime-demo]';
  function show(message) {
    for (const status of document.querySelectorAll(selector)) status.textContent = message;
  }
  function scan(root) {
    const status = root.querySelector(selector);
    if (!status || status.closest('[data-cui-widget]')) return;
    status.textContent = isLoaded(status.dataset.siteRuntimeDemo) ? 'Loaded' : 'Not loaded';
  }
  document.addEventListener('fui:widget-open', event => {
    const status = event.detail.root.querySelector(selector);
    if (!status) return;
    const moduleName = status.dataset.siteRuntimeDemo;
    if (isLoaded(moduleName)) return show('Reused');
    show('Loading…');
    function finish(event) {
      if (event.target.tagName !== 'SCRIPT' || !event.target.src.includes('/' + moduleName + '.js')) return;
      document.removeEventListener('load', finish, true);
      document.removeEventListener('error', finish, true);
      show(isLoaded(moduleName) ? 'Loaded' : 'Not loaded');
    }
    document.addEventListener('load', finish, true);
    document.addEventListener('error', finish, true);
  });
  (runtime._moduleScanners ||= {})[name] = scan;
  scan(document);
})();
