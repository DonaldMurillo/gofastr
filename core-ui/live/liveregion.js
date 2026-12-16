// Live regions: swaps the HTML a sync brings into its [data-cui-live]
// region. core-ui/live registers this file as the `live-region`
// behaviour; it requires `live`, which numbers the regions, syncs them
// and hands each new content to this module through
// window.__gofastr._liveW.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.['live-region']) return;
  (NS.loadedModules ||= {})['live-region'] = true;
  const L = NS._liveW, { subs, gone, scan } = L;

  // A region holding an edit, an open menu or a sortable list (an empty
  // one included) while a drag is under way waits: its update lands
  // when the edit ends.
  const S = '[data-hui-sortable],[data-hui-sortable-item]';
  const busyIn = (el, a = document.activeElement) => el.contains(a) && (a.isContentEditable || a.matches('textarea,select,input:not([type=checkbox],[type=radio],[type=button],[type=submit],[type=reset])')) ||
    el.querySelector('form[data-hui-dirty],details[data-hui-menu][open]') ||
    (el.matches(S) || el.querySelector(S)) && document.querySelector('[data-hui-sortable-item]:is(.is-grabbed,.is-dragging)') ||
    [...el.querySelectorAll('input,textarea')].some((i) => !/^(checkbox|radio|button|submit|reset|hidden|image|file|range|color)$/.test(i.type) && i.value != i.defaultValue);

  function flush() {
    for (const s of subs.values()) if (s.later && s.el.isConnected && !busyIn(s.el)) { swap(s.el, s.later); s.later = null; }
  }

  // desc names region i in a sync. A region holding content it has not
  // swapped in yet names that content's tag, so a change back to what it
  // shows still answers.
  L.desc = (i) => { const s = subs.get(i); return { i, d: s.el.getAttribute('data-cui-live'), tag: s.later ? s.later.tag : s.el.getAttribute('data-cui-live-tag') || '' }; };

  // take applies the regions' part of a sync's answer while on() says
  // its connection is still the page's. A gone region keeps its element
  // but loses what it showed: the viewer may no longer read it. New
  // content waits in later until the region is free.
  L.take = async (d, on) => {
    for (const n of d.gone || []) { const s = subs.get(+n); if (s) { gone.add(s.el); subs.delete(+n); s.el.replaceChildren(); } }
    const parts = Object.entries(d.subs || {}).map(([n, p]) => [+n, subs.get(+n), p]).filter(([, s, p]) => s && typeof p?.html == 'string');
    if (parts.length) await NS._cssReady?.(parts.map((x) => x[2].html).join(''));
    for (const [n, s, p] of parts) if (on() && subs.get(n) == s) s.later = p;
    flush();
  };

  // Where focus goes back to after a swap: the element with its id, the
  // one driving the same control, its sortable row by key (that row's
  // grip when it was one), or the write trigger for the same value.
  const q = (n, a) => '[' + a + '="' + CSS.escape(n.getAttribute(a)) + '"]';
  const back = (f, el) => {
    const k = f.closest('[data-hui-sort-key]');
    return f.id ? '#' + CSS.escape(f.id) : f.hasAttribute('aria-controls') ? q(f, 'aria-controls') :
      k && el.contains(k) ? q(k, 'data-hui-sort-key') + (f.matches('[data-hui-sortable-grip]') ? ' [data-hui-sortable-grip]' : '') :
      f.matches('[data-cui-live-m]') ? ['m', 'set', 'id', 'value'].map((a) => 'data-cui-live-' + a).filter((a) => f.hasAttribute(a)).map((a) => q(f, a)).join('') : '';
  };

  // swap replaces a region's content and keeps what the reader had:
  // focus, open <details> and scroll offsets.
  function swap(el, p) {
    const f = document.activeElement, inside = f !== el && el.contains(f), to = inside && back(f, el);
    const open = new Map([...el.querySelectorAll('details[id]')].map((n) => [n.id, n.open]));
    const scroll = [[el, el.scrollTop, el.scrollLeft], ...[...el.querySelectorAll('[id]')].filter((n) => n.scrollTop || n.scrollLeft).map((n) => [n.id, n.scrollTop, n.scrollLeft])];
    el.innerHTML = NS._html?.(p.html) ?? p.html;
    el.setAttribute('data-cui-live-tag', p.tag ?? '');
    NS.scanAndLoadCSS?.(el);
    for (const n of el.querySelectorAll('details[id]')) if (open.has(n.id)) n.open = open.get(n.id);
    for (const [k, top, left] of scroll) {
      const n = typeof k == 'string' ? document.getElementById(k) : k;
      if (n) { n.scrollTop = top; n.scrollLeft = left; }
    }
    if (to && !f.isConnected) el.querySelector(to)?.focus({ preventScroll: true });
    scan(el);
  }

  // An edit that ends lets a waiting region in: a key (Escape, or the
  // Space that drops a grabbed row) or a pointer drag that ends counts.
  const later = () => setTimeout(flush);
  for (const t of ['focusout', 'toggle', 'dragend', 'pointerup', 'lostpointercapture', 'keyup', 'reset', 'gofastr:formresult']) document.addEventListener(t, later, true);
  (NS._moduleScanners ||= {})['live-region'] = () => {};
  // Regions sync once this module is here to take their answers.
  L.reread(1);
})();
