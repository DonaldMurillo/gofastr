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
  let tried = '', held = null, back = '', ours = false;
  const edited = new Set();
  function save(name, value) {
    const pair = encodeURIComponent(name) + '=' + encodeURIComponent(value);
    const had = document.cookie.split('; ').includes(pair);
    if (location.protocol === 'https:') document.cookie = encodeURIComponent(name) + '=' + encodeURIComponent(value) + '; Path=/; Max-Age=31536000; SameSite=Lax; Secure';
    else document.cookie = encodeURIComponent(name) + '=' + encodeURIComponent(value) + '; Path=/; Max-Age=31536000; SameSite=Lax';
    return had;
  }
  // Every page kept for a return visit was drawn the old way. A redraw of
  // this page under way was asked for with the old cookies, so it is
  // dropped, not joined. A page on its way arrives first, or fails to, and
  // keeps its scroll. A form the reader has edited is not drawn over: the
  // next page they open shows the choice.
  function redraw() {
    if (!NS.refresh) return;
    NS.invalidate('*');
    if (NS._navBase != null && NS._navBase !== NS.currentPath) {
      settled.observe(document.documentElement, { attributes: true, attributeFilter: ['aria-busy'] });
      return;
    }
    for (const f of edited) if (!f.isConnected) edited.delete(f);
    if (edited.size || NS._leaveGuard?.dirtyIn(document)) return;
    ours = true;
    NS._navEpoch++;
    NS.refresh();
  }
  // The router clears _navBase, then aria-busy, when a navigation ends.
  const settled = new MutationObserver(() => {
    if (NS._navBase != null) return;
    settled.disconnect();
    NS._sheetsFor(document).then(() => setTimeout(redraw));
  });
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
  function edit(e) {
    const c = e.target, f = c.form || c.closest?.('form');
    if (f && (c.closest('main') || f.closest('main')) && !c.closest('[data-cui-time-choice]')) edited.add(f);
  }
  // Whether c holds something else than the page came with. A hidden
  // field never does: setting its value sets its default too. A colour and a
  // range rewrite the value they came with, so a copy says what that made.
  function changed(c) {
    if (c.options) {
      const all = [...c.options], one = all.findLast((o) => o.defaultSelected) || all.find((o) => !o.disabled);
      return all.some((o) => o.selected !== (c.multiple ? o.defaultSelected : o === one));
    }
    if (/^(checkbox|radio)$/.test(c.type)) return c.checked !== c.defaultChecked;
    let was = c.defaultValue;
    if (/^(color|range)$/.test(c.type)) {
      const copy = c.cloneNode();
      copy.value = was;
      was = copy.value;
    }
    return c.value !== was;
  }
  // The reader may have been at a form before this script arrived.
  for (const c of document.querySelectorAll('input,select,textarea')) if (changed(c)) edit({ target: c });
  document.addEventListener('input', edit, true);
  document.addEventListener('change', edit, true);
  window.addEventListener('reset', (e) => { if (!e.defaultPrevented) edited.delete(e.target); });
  document.addEventListener('gofastr:formresult', (e) => {
    if (e.detail?.ok !== false) edited.delete(e.target);
  });
  // The redraw replaces what has the focus, the select or what the reader
  // went on to, so its successor takes it. The router's own focus on the
  // fresh page is not the reader's. Nor is its scroll to a #fragment, which
  // it makes after this event.
  document.addEventListener('focusin', (e) => {
    if (!held?.isConnected || e.target.matches('main,[data-cui-layout-slot]')) return;
    held = e.target;
    back = held.id && '#' + CSS.escape(held.id);
  });
  window.addEventListener('gofastr:navigate', (e) => {
    const was = held, redrawn = ours && e.detail.path === e.detail.prevPath, x = scrollX, y = scrollY;
    held = null;
    ours = false;
    if (!redrawn) return;
    if (location.hash) NS._settleScroll(() => scrollTo(x, y));
    const el = was?.isConnected ? was : was && back && document.querySelector(back);
    (el && !el.matches('select') && el.querySelector('select') || el)?.focus({ preventScroll: true });
  });
  (NS._moduleScanners ||= {}).browserzone = sync;
  sync();
})();
