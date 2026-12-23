// headless-ready: fetches, while the page is idle, the modules that send
// a form, ask before it goes and guard its edits. They used to come with
// the first press, so a connection that dropped before it left the press
// without an answer, or the browser's own error page in the app's place.
(() => {
  'use strict';
  const NAME = 'headless-ready';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const fetchFor = (name, marker) => { if (document.querySelector(marker)) NS.loadModule?.(name).catch(() => {}); };
  const scan = () => {
    // A static export has no server to send to.
    if (!document.__fuiStaticDispatch) fetchFor('rpc', 'form[data-cui-spa]');
    fetchFor('confirm', '[data-cui-confirm],[data-hui-leave-guard]');
  };
  (NS._moduleScanners ||= {})[NAME] = scan;
  scan();
})();
