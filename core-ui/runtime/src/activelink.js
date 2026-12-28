// GoFastr runtime module, active-link highlighting.
(function () {
  'use strict';
  const G = window.__gofastr;

  // Links with an exact-href match get aria-current=page. A link can
  // opt in to prefix matching via data-cui-match-prefix: the VALUE,
  // Attributes: data-cui-activelink-skip, data-cui-activelink.
  const LINKS = 'nav a, a[data-cui-activelink], a[data-cui-match-prefix]';
  // /about and /about/ name one page: a static export links the
  // slashed form its host serves, and a link it did not rewrite (a
  const bare = (p) => (p.length > 1 && p.endsWith('/') ? p.slice(0, -1) : p);
  // trimURL trims an href's ends as the URL parser does: C0 controls
  // and space only (sectionMenuTrim on the server), not String.trim's
  const trimURL = (s) => s.replace(/^[\x00- ]+|[\x00- ]+$/g, '');
  // The browser encodes Unicode in pathname while SSR may keep it in href.
  // URL.pathname gives both the same spelling without decoding %2F or %3F
  let at = '/';
  const url = (p) => new URL(p, new URL(at, location.origin));
  const pathKey = (p) => {
    try {
      const u = url(p);
      return u.origin === location.origin ? bare(u.pathname) : p;
    } catch (_) { return bare(p); }
  };
  // The fragment is no part of a link's page: /orders?status=open#details
  // is current on /orders?status=open. The query is spelled as
  const key = (u) => {
    try { const v = url(u); if (v.origin === location.origin) return bare(v.pathname) + v.search; } catch (_) {}
    // Another origin's link keeps its spelling, less the fragment, as
    // the server keys it (sectionMenuURLKey).
    return u.split('#')[0];
  };
  // The path without its locale prefix, and the site root a static
  // export's base puts in front of every page.
  const unloc = (p) => (G._unlocalize ? G._unlocalize(p) : p);
  const root = () => pathKey((window.__gofastr_locales?.base || '') + '/');
  // Whether link is current at path: its exact URL, its screen (a
  // query-less href outside a tab strip), or its data-cui-match-prefix
  const matches = (link, href, path, pathOnly, inTabStrip) => {
    // The screen test reads the href without its fragment: a ? inside
    // #details?spec is no query.
    const k = key(href);
    if (k === key(path || '') || (!k.includes('?') && k === pathKey(pathOnly) && !inTabStrip(link))) return true;
    if (!link.hasAttribute('data-cui-match-prefix')) return false;
    // The attribute's VALUE is the prefix when non-empty — the
    // sidebar emits its MatchPath there, and the owned section can
    const attrPrefix = (link.getAttribute('data-cui-match-prefix') || '').trim();
    const hrefPath = (attrPrefix && attrPrefix !== 'true' ? attrPrefix : href).split('?')[0].split('#')[0];
    // Match on SEGMENT boundaries, and accept the canonical
    // no-trailing-slash href (/docs) as well as the trailing-slash
    const hrefBase = pathKey(unloc(hrefPath));
    const currentBase = pathKey(unloc(pathOnly));
    const atRoot = hrefBase === '/' || hrefBase === '' || hrefBase === root();
    return currentBase === hrefBase || (!atRoot && currentBase.startsWith(hrefBase + '/'));
  };
  const update = (path, navigated, scope, freshRoot) => {
    at = path || '/';
    const pathOnly = (path || '').split('?')[0].split('#')[0];
    // Whether the link's nav (or the document, outside one) also holds
    // a link to this path WITH a query: a tab strip, whose current tab
    const tabsIn = new Map();
    const inTabStrip = (link) => {
      const box = link.closest('nav') || document;
      if (!tabsIn.has(box)) {
        tabsIn.set(box, [...box.querySelectorAll('a[href]')].some((a) => { const h = a.getAttribute('href'), t = trimURL(h); return t && t[0] !== '#' && key(h).startsWith(pathKey(pathOnly) + '?'); }));
      }
      return tabsIn.get(box);
    };
    // The strip's query-less link to this screen: its "All" tab.
    const screenLink = (link) => { const k = key(link.getAttribute('href')); return !k.includes('?') && k === pathKey(pathOnly); };
    // First pass: which links match. A tab strip's nav (or the document)
    // that holds a match is the second pass's to settle: its other
    const matched = new Map(), stripHit = new Set();
    for (const link of (scope || document).querySelectorAll(LINKS)) {
      const href = link.getAttribute('href');
      if (!href) continue; // server-managed (MatchPath, dynamic), hands off
      if (link.hasAttribute('data-cui-activelink-skip')) continue;
      // A query-less href names a screen, and the URL's query is that
      // screen's in-page state (sort, page, filter), so /ask stays
      const t = trimURL(href);
      if (!t || t[0] === '#') continue;
      const active = matches(link, href, path, pathOnly, inTabStrip);
      matched.set(link, active);
      if (active && inTabStrip(link)) stripHit.add(link.closest('nav') || document);
    }
    // A section menu marks one current link, as its server render does:
    // an exact lead or item first, then any lead or item, then the first
    const SM = '[data-cui-comp="cui-section-menu"]', menus = new Map();
    for (const [link, active] of matched) {
      const m = active && link.closest(SM);
      if (m) (menus.get(m) || menus.set(m, []).get(m)).push(link);
    }
    const ssr = (a) => (!navigated || freshRoot?.contains(a)) && a.getAttribute('aria-current') === 'page';
    const rank = (a) => (a.classList.contains('cui-section-menu__group-label') ? 2 : key(a.getAttribute('href')) === key(path || '') ? 0 : 1) + (ssr(a) ? 0 : 3);
    for (const [m, hits] of menus) menus.set(m, hits.sort((a, b) => rank(a) - rank(b))[0]);
    for (let [link, active] of matched) {
      const win = menus.get(link.closest(SM));
      if (win) active = win === link;
      if (active) {
        link.setAttribute('aria-current', 'page');
        link.classList.add('active');
        // A collapsed group opens for its current child (DESIGN
        // "Reactive areas": a sidebar is a static area, no request).
        const nav = link.closest('nav');
        for (let group = link.parentElement; nav && group && group !== nav; group = group.parentElement) {
          // The open is this sweep's, not the reader's: the mark keeps
          // a persistent disclosure from storing it. Skip light-dismiss
          // popovers, dropdown menus, and modal traps: a FilterToolbar
          // dropdown or action menu inside a <nav> (e.g. ListDetail's
          // list pane) is an overlay popover, not a collapsed nav group.
          if (group.tagName === 'DETAILS' && !group.hasAttribute('data-hui-disclosure-dismiss') && !group.hasAttribute('data-hui-menu') && !group.hasAttribute('data-hui-disclosure-trap')) {
            if (!group.open) { group._huiTransientOpen = true; group.open = true; }
          }
          else if (group.hasAttribute('data-hui-sidebar-group')) group.setAttribute('open', '');
          // The button dialect uses a sibling panel, not <details>. Open
          // every controlling ancestor, keeping its ARIA and hidden in sync.
          for (const toggle of group.children) {
            if (!toggle.hasAttribute('data-hui-sidebar-group-toggle')) continue;
            const panel = document.getElementById(toggle.getAttribute('aria-controls'));
            if (panel && group.contains(panel) && panel.contains(link)) {
              panel.hidden = false;
              toggle.setAttribute('aria-expanded', 'true');
            }
          }
        }
      } else if (win || link.classList.contains('active') || (link.hasAttribute('data-cui-activelink') && ((navigated && !(freshRoot && freshRoot.contains(link))) || (inTabStrip(link) && (stripHit.has(link.closest('nav') || document) || screenLink(link))))) || link.hasAttribute('data-cui-match-prefix')) {
        // Clear what this module stamped (the class is our marker) and
        // what was HANDED to it: a data-cui-activelink link (the
        // Attributes: data-cui-match-prefix.
        link.removeAttribute('aria-current');
        link.classList.remove('active', 'is-active');
      }
    }
  };

  // A rel=alternate hreflang link names this page in another locale (a
  // language switcher, ui.LanguageMenu). Chrome that outlives a swap
  const alternates = () => {
    const L = window.__gofastr_locales;
    if (!L || !G._unlocalize) return;
    const b = L.base || '', raw = G._unlocalize(location.pathname).slice(b.length) || '/';
    const p = /^\/(?:[^/\\]|$)/.test(raw) ? raw : '/';
    for (const a of document.querySelectorAll('a[rel~="alternate"][hreflang]')) {
      const t = a.getAttribute('hreflang').toLowerCase();
      const h = t === L.default ? b + p + location.search : L.prefixes.includes(t) ? b + '/' + t + (p === '/' ? '' : p) + location.search : '';
      if (h && (!G._sameOrigin || G._sameOrigin(h))) a.setAttribute('href', h);
    }
  };

  G._updateActiveLink = update;
  let swept = false; // a navigation's own sweep ran after this loaded
  window.addEventListener('gofastr:navigate', (e) => {
    const d = e.detail || {};
    swept = true;
    G._navRoot = null; // boot's copy for a late load; this listener has the root
    update(d.path || location.pathname + location.search, true, null, d.root);
    alternates();
  });
  // Widget chrome (the sidebar's phone drawer) mounts after load and is
  // served without the page's current path, and no navigation follows
  // gofastr:navigate, so a drawer opened by a listener of that event
  document.addEventListener('fui:widget-open', (e) => {
    const root = e.detail && e.detail.root;
    const pending = G._navBase != null;
    if (root && root.querySelectorAll) update(pending ? G._navBase : location.pathname + location.search, true, root);
    if (!pending) alternates();
  });
  // Correct the highlight for wherever the page is NOW, SSR covered the
  // initial URL, but a navigation may have happened before idle load.
  const first = () => {
    const navRoot = G._navRoot;
    G._navRoot = null;
    update(location.pathname + location.search, !!G._navigated, null, navRoot);
    alternates();
  };
  // A navigation still loading has already pushed its URL, so location
  // names a page that may never render: a failed fetch, or a leave
  if (G._navBase == null) first();
  else {
    const mo = new MutationObserver(() => {
      if (G._navBase != null) return;
      mo.disconnect();
      if (!swept) first();
    });
    mo.observe(document.documentElement, { attributes: true, attributeFilter: ['aria-busy'] });
  }

  (G.loadedModules ||= {}).activelink = true;
})();
