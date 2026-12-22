// The page side of core-ui/browserzone. A [data-cui-browser-zone] marker
// names the zone the server drew the page's times in. The browser's own
// zone goes into the gofastr_tz cookie, and a page drawn in another one
// is drawn again. Each zone is tried once, so a browser that keeps no
// cookies, or a server that prefers a zone the reader chose, does not
// loop. The redraw waits a task: the scan runs inside the commit of a
// navigation, which a refresh of the same page would join.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.browserzone) return;
  (NS.loadedModules ||= {}).browserzone = true;
  let tried = '';
  function sync() {
    const el = document.querySelector('[data-cui-browser-zone]');
    let tz = '';
    try { tz = Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch (_) { return; }
    if (!el || !tz || tz === tried) return;
    tried = tz;
    const had = document.cookie.split('; ').includes('gofastr_tz=' + encodeURIComponent(tz));
    if (location.protocol === 'https:') document.cookie = 'gofastr_tz=' + encodeURIComponent(tz) + '; Path=/; Max-Age=31536000; SameSite=Lax; Secure';
    else document.cookie = 'gofastr_tz=' + encodeURIComponent(tz) + '; Path=/; Max-Age=31536000; SameSite=Lax';
    if (!had && el.getAttribute('data-cui-browser-zone') !== tz) setTimeout(() => NS.refresh?.());
  }
  (NS._moduleScanners ||= {}).browserzone = sync;
  sync();
})();
