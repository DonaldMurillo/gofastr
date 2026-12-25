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
  const edited = new WeakSet(), drawn = 'main,[data-cui-layout-slot],[data-cui-outlet],[data-cui-area]';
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
      return ended(() => NS._sheetsFor(document).then(() => setTimeout(redraw)));
    }
    if ([...document.forms].some((f) => edited.has(f)) || NS._leaveGuard?.dirtyIn(document)) return;
    ours = true;
    NS._navEpoch++;
    NS.refresh();
    // One that failed has no navigate event to forget it on.
    ended(() => { if (ours) held = null, ours = false; });
  }
  // Runs fn once no navigation is under way: the router clears _navBase,
  // then aria-busy, when one ends.
  let then = null;
  const settled = new MutationObserver(() => {
    if (NS._navBase != null) return;
    settled.disconnect();
    then();
  });
  function ended(fn) {
    then = fn;
    settled.observe(document.documentElement, { attributes: true, attributeFilter: ['aria-busy'] });
  }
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
    if (f && (c.closest(drawn) || f.closest(drawn)) && !c.closest('[data-cui-time-choice]')) edited.add(f);
  }
  // Whether c holds something else than the page came with. What that was is
  // the browser's to say: a copy of c takes it when its form is reset.
  function changed(c) {
    const f = document.createElement('form'), copy = c.cloneNode(true);
    f.append(copy);
    HTMLFormElement.prototype.reset.call(f);
    return c.options ? [...c.options].some((o, i) => o.selected !== copy.options[i].selected)
      : c.value !== copy.value || c.checked !== copy.checked;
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
