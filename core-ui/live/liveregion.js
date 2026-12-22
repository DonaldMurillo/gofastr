// Live regions: swaps the HTML a sync brings into its [data-cui-live]
// region. core-ui/live registers this file as the `live-region`
// behaviour; it requires `live`, which follows the channels each region
// names (data-cui-live-ch), syncs the regions a bump reaches and hands
// each answer to this module through window.__gofastr._liveW.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.['live-region']) return;
  (NS.loadedModules ||= {})['live-region'] = true;
  const L = NS._liveW, later = new WeakMap(), waiting = new Set();
  // The control left focused by a form's own reset, until it is used
  // again: it holds no edit, so what the save changed may come in.
  let spent;
  // The form whose save went through a moment ago: the page may be on its
  // way to the answer, and a region in it would only show what the save took.
  let went;

  // A region holding an edit, an open menu, a control whose confirm
  // dialog is open or a sortable list (an empty
  // one included) while a drag is under way waits: its update lands
  // when the edit ends.
  const S = '[data-hui-sortable],[data-hui-sortable-item]';
  const busyIn = (el, a = document.activeElement) => el.closest('form[aria-busy=true]') || went?.contains(el) || a != spent && el.contains(a) && (a.isContentEditable || a.matches('textarea,select,input:not([type=checkbox],[type=radio],[type=button],[type=submit],[type=reset])')) ||
    el.querySelector('form[data-hui-dirty],details[data-hui-menu][open],[data-cui-confirming]') ||
    (el.matches(S) || el.querySelector(S)) && document.querySelector('[data-hui-sortable-item]:is(.is-grabbed,.is-dragging)') ||
    [...el.querySelectorAll('input,textarea')].some((i) => !/^(checkbox|radio|button|submit|reset|hidden|image|file|range|color)$/.test(i.type) && i.value != i.defaultValue);

  // Content a swap brings is as old as the sync that asked for it, which
  // a slow answer or an edit can put well behind the bumps heard since.
  // hits holds the run (L.runs) of the last bump per address and tag: ''
  // for either is any, '*' an unkeyed bump. floor is the run of the last
  // one dropped past HM.
  const hits = new Map(), HM = 4096;
  let floor = -1;
  L.log = (k, r) => {
    for (const a of [k, '']) for (const t of ['', ...(r || ['*'])]) { const x = a + ' ' + t; hits.delete(x); hits.set(x, L.runs()); }
    for (const [x, n] of hits) { if (hits.size <= HM) break; floor = n; hits.delete(x); }
  };
  // fresh says whether an element that run n read is still current: no
  // bump since would have reached it. A field follows no address.
  const fresh = (n) => (el) => {
    const t = el.getAttribute('data-cui-live-rt');
    return n > floor && !(el.hasAttribute('data-cui-live-field') ? [''] : L.chs(el)).some((a) => (t == null ? [''] : ['*', t]).some((x) => hits.get(a + ' ' + x) >= n));
  };

  function flush() {
    for (const el of waiting) if (!el.isConnected) waiting.delete(el); else if (!busyIn(el)) { swap(el, later.get(el)); later.delete(el); waiting.delete(el); }
      // The region's own words for a reader whose edit holds it back,
      // as the content that waits puts them.
      else {
        const t = document.createElement('template'), H = '[data-cui-live-held]', html = later.get(el).html;
        t.innerHTML = NS._html?.(html) ?? html;
        const now = [...t.content.querySelectorAll(H)];
        [...el.querySelectorAll(H)].forEach((h, i) => { const s = now[i]?.textContent; if (s && s != h.textContent) h.textContent = s; h.hidden = false; });
      }
  }

  // grp groups the regions a sync wants: one group per descriptor, every
  // region on the page showing it, and one descriptor per name and
  // params, as the server refuses a second. A copy signed apart goes to
  // wait, for a later sync on its own signature, so a signature that no
  // longer verifies empties only its own copies.
  L.grp = (want, wait) => {
    const D = 'data-cui-live', on = new Map(), k = new Map();
    for (const el of document.querySelectorAll('[data-cui-live]')) { const d = el.getAttribute(D); on.has(d) ? on.get(d).push(el) : on.set(d, [el]); }
    for (const el of want) { const d = el.getAttribute(D), n = d.split('.')[0]; k.has(n) ? k.get(n) != d && wait(el) : k.set(n, d); }
    return [...k.values()].map((d) => on.get(d));
  };

  // desc describes in a sync the regions els, which show one descriptor.
  // A region holding content it has not swapped in yet names
  // that content's tag, so a change back to what it shows still answers;
  // regions that differ name none, so the answer brings the content.
  L.desc = (els) => {
    const t = new Set(els.map((el) => later.get(el)?.tag ?? el.getAttribute('data-cui-live-tag') ?? ''));
    return { d: els[0].getAttribute('data-cui-live'), tag: t.size > 1 ? '' : [...t][0] };
  };

  // empty clears a region at once, an edit in it included: the viewer
  // lost the channel it follows, or may no longer read it.
  L.empty = (el) => { later.delete(el); waiting.delete(el); el.replaceChildren(); el.setAttribute('data-cui-live-tag', ''); };

  // take applies the regions' part of a sync's answer to regs, the
  // regions the sync sent, one list of elements per entry, while ok(el)
  // says no clear raced it. New content waits in later until the region
  // is free.
  L.take = async (d, regs, ok) => {
    const run = L.runs();
    for (const n of d.gone || []) for (const el of regs[n] || []) if (ok(el)) L.empty(el);
    const parts = Object.entries(d.regions || {}).flatMap(([n, p]) => typeof p?.html == 'string' ? (regs[+n] || []).map((el) => [el, p]) : []);
    if (parts.length) await NS._cssReady?.(parts.map((x) => x[1].html).join(''));
    for (const [el, p] of parts) if (ok(el)) { later.set(el, { ...p, run }); waiting.add(el); }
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

  // panels names each <details> by its id, or by its summary and its
  // place among those that read the same, when as many of them are left.
  const panels = (el) => {
    const all = [...el.querySelectorAll('details')], t = all.map((d) => d.id ? '#' + d.id : d.querySelector('summary')?.textContent);
    return new Map(all.map((d, i) => [[t[i], t.filter((x, j) => x === t[i] && j < i).length, t.filter((x) => x === t[i]).length].join(), d]));
  };

  // say speaks what swapped regions say changed, through the page's own
  // announcer: cleared, then set, so the same words are heard again.
  const news = [];
  const words = (el) => el.querySelector('[data-cui-live-say]')?.getAttribute('data-cui-live-say') || '';
  const say = (text) => {
    const r = document.getElementById('cui-route-announce');
    if (!r || news.push(text) > 1) return;
    r.textContent = '';
    setTimeout(() => { r.textContent = news.splice(0).join(' '); }, 50);
  };

  // place names what the reader sees of a region that starts above the
  // screen: its links, headings and paragraphs in view, by their words,
  // and how far down each stands.
  const P = '[id],a[href],h1,h2,h3,h4,li,p';
  const name = (n) => n.tagName + ' ' + (n.id || n.textContent);
  const place = (el) => {
    const at = new Map();
    if (el.getBoundingClientRect().top < 0) for (const x of el.querySelectorAll(P)) { const b = x.getBoundingClientRect(); if (b.height && b.top >= 0 && b.top < innerHeight && !at.has(name(x))) at.set(name(x), b.top); }
    return at;
  };

  // swap replaces a region's content and keeps what the reader had:
  // focus, open <details>, scroll offsets and what stood on the screen.
  function swap(el, p) {
    const said = words(el), at = place(el);
    const f = document.activeElement, inside = f !== el && el.contains(f), to = inside && back(f, el);
    const open = new Map([...panels(el)].map(([k, d]) => [k, [d.open, f.parentNode === d && f.matches('summary')]]));
    const scroll = [[el, el.scrollTop, el.scrollLeft], ...[...el.querySelectorAll('[id]')].filter((n) => n.scrollTop || n.scrollLeft).map((n) => [n.id, n.scrollTop, n.scrollLeft])];
    el.innerHTML = NS._html?.(p.html) ?? p.html;
    // The feeds it brought mark their slots fed (core's _fedScan).
    NS._fedScan?.();
    el.setAttribute('data-cui-live-tag', p.tag ?? '');
    NS.scanAndLoadCSS?.(el);
    let bar;
    for (const [k, d] of panels(el)) if (open.has(k)) { d.open = open.get(k)[0]; if (open.get(k)[1]) bar = d.querySelector('summary'); }
    for (const [k, top, left] of scroll) {
      const n = typeof k == 'string' ? document.getElementById(k) : k;
      if (n) { n.scrollTop = top; n.scrollLeft = left; }
    }
    const n = at.size && [...el.querySelectorAll(P)].find((x) => at.has(name(x))), by = n ? n.getBoundingClientRect().top - at.get(name(n)) : 0;
    if (by) scrollBy({ top: by, behavior: 'instant' });
    if (words(el) && words(el) != said) say(words(el));
    if (inside && !f.isConnected) (bar || (to ? el.querySelector(to) : null))?.focus({ preventScroll: true });
    if (f === spent) spent = document.activeElement;
    // The scanners read again only what a bump passed.
    const M = NS._moduleScanners || {}, ok = fresh(p.run);
    M['live-field']?.(el, ok); M['live-value']?.(el, ok); M.live?.(el, ok);
  }

  // An edit that ends lets a waiting region in: a key (Escape, or the
  // Space that drops a grabbed row) or a pointer drag that ends counts.
  const soon = (e) => setTimeout(() => {
    if (e.type == 'reset' && !e.defaultPrevented) { const a = document.activeElement; spent = e.target.contains(a) ? a : 0; }
    if (e.type == 'gofastr:formresult' && e.detail?.ok) { const f = went = e.target; setTimeout(() => { if (went == f) went = null; flush(); }, 1500); }
    flush();
  });
  document.addEventListener('input', () => { spent = 0; }, true);
  for (const t of ['focusout', 'toggle', 'dragend', 'pointerup', 'lostpointercapture', 'keyup', 'reset', 'gofastr:formresult', 'gofastr:confirmed']) document.addEventListener(t, soon, true);
  (NS._moduleScanners ||= {})['live-region'] = () => {};
  // A sync that waited for this module to take its answer runs now.
  L.kick();
})();
