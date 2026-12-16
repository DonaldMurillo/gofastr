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
  const { subs, scan } = NS._liveW;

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

  // swap replaces a region's content and keeps what the reader had:
  // focus (by id, then by the control it drives), open <details> and
  // scroll offsets.
  function swap(el, p) {
    const f = document.activeElement, inside = f !== el && el.contains(f), id = inside && f.id, ctl = inside && f.getAttribute('aria-controls');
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
    if (inside && !f.isConnected) (id && document.getElementById(id) || ctl && el.querySelector('[aria-controls="' + CSS.escape(ctl) + '"]'))?.focus({ preventScroll: true });
    scan(el);
  }

  // An edit that ends lets a waiting region in: a key (Escape, or the
  // Space that drops a grabbed row) or a pointer drag that ends counts.
  const later = () => setTimeout(flush);
  for (const t of ['focusout', 'toggle', 'dragend', 'pointerup', 'lostpointercapture', 'keyup', 'reset', 'gofastr:formresult']) document.addEventListener(t, later, true);
  NS._liveW.flush = flush;
  (NS._moduleScanners ||= {})['live-region'] = () => {};
  flush();
})();
