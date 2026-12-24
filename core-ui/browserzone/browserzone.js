// The page side of core-ui/browserzone. A [data-cui-browser-zone] marker
// names the zone the server drew the page's times in. The browser's own
// zone goes into the gofastr_tz cookie, and a page drawn in another one
// is drawn again. Each zone is tried once, so a browser that keeps no
// cookies does not loop. That redraw waits a task: the scan runs inside
// the commit of a navigation, which a refresh of the same page would join.
// A select in a [data-cui-time-choice] saves the reader's zone or clock.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.browserzone) return;
  (NS.loadedModules ||= {}).browserzone = true;
  let tried = '', held = null, back = '', late = false;
  const edits = new Set();
  function save(name, value) {
    const pair = encodeURIComponent(name) + '=' + encodeURIComponent(value);
    const had = document.cookie.split('; ').includes(pair);
    if (location.protocol === 'https:') document.cookie = encodeURIComponent(name) + '=' + encodeURIComponent(value) + '; Path=/; Max-Age=31536000; SameSite=Lax; Secure';
    else document.cookie = encodeURIComponent(name) + '=' + encodeURIComponent(value) + '; Path=/; Max-Age=31536000; SameSite=Lax';
    return had;
  }
  // Every page kept for a return visit was drawn the old way. A redraw of
  // this page under way was asked for with the old cookies, so it is
  // dropped, not joined. A page on its way is redrawn once it is here, so it
  // keeps its scroll. A form the reader has edited is not drawn over: the
  // next page they open shows the choice.
  function redraw() {
    if (!NS.refresh) return;
    NS.invalidate('*');
    for (const c of edits) if (!c.isConnected) edits.delete(c);
    if ([...edits].some(changed)) return;
    late = NS._navBase != null && NS._navBase !== NS.currentPath;
    if (late) return;
    NS._navEpoch++;
    NS.refresh();
  }
  const formOf = (c) => c.form || c.closest?.('form');
  const changed = (c) => c.defaultValue === undefined || c.value !== c.defaultValue || c.checked !== c.defaultChecked;
  function saveZone() {
    let tz = '';
    try { tz = Intl.DateTimeFormat().resolvedOptions().timeZone || ''; } catch (_) { return ''; }
    if (!tz || tz === tried) return '';
    tried = tz;
    return save('gofastr_tz', tz) ? '' : tz;
  }
  function sync() {
    const el = document.querySelector('[data-cui-browser-zone]');
    const tz = el && saveZone();
    if (tz && el.getAttribute('data-cui-browser-zone') !== tz) setTimeout(redraw);
  }
  document.addEventListener('change', (e) => {
    const is = e.target?.closest?.('[data-cui-time-choice]')?.getAttribute('data-cui-time-choice');
    if (is !== 'zone' && is !== 'hours') return;
    held = e.target;
    back = '[data-cui-time-choice="' + is + '"]';
    saveZone();
    save('gofastr_' + is, held.value);
    redraw();
  });
  document.addEventListener('input', (e) => {
    const c = e.target;
    if (c.closest?.('main') && !c.closest('[data-cui-time-choice]') && formOf(c)) edits.add(c);
  }, true);
  document.addEventListener('gofastr:formresult', (e) => {
    if (e.detail?.ok !== false) for (const c of edits) if (formOf(c) === e.target) edits.delete(c);
  });
  // The redraw replaces what has the focus, the select or what the reader
  // went on to, so its successor takes it. The router's own focus target,
  // which no Tab reaches, is not the reader's.
  document.addEventListener('focusin', (e) => {
    if (!held?.isConnected || e.target.tabIndex < 0) return;
    held = e.target;
    back = held.id && '#' + CSS.escape(held.id);
  });
  window.addEventListener('gofastr:navigate', (e) => {
    const was = held, d = e.detail;
    held = null;
    if (late) setTimeout(redraw);
    if (!was || d.path !== d.prevPath) return;
    const el = was.isConnected ? was : back && document.querySelector(back);
    (el && !el.matches('select') && el.querySelector('select') || el)?.focus({ preventScroll: true });
  });
  (NS._moduleScanners ||= {}).browserzone = sync;
  sync();
})();
