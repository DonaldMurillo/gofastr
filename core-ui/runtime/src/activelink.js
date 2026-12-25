// GoFastr runtime module, active-link highlighting.
//
// Carved from core nav (level-1 congestion-window budget): this is
// cosmetic post-navigation work. SSR renders the initial aria-current,
// so idle-loading the module leaves no visible gap, at worst the first
// SPA navigation's highlight lands a few frames late. The click→fetch→
// swap path stays in core.
(function () {
  'use strict';
  const G = window.__gofastr;

  // Links with an exact-href match get aria-current=page. A link can
  // opt in to prefix matching via data-cui-match-prefix: the VALUE,
  // when non-empty, names the section prefix (ui.Sidebar emits its
  // MatchPath there, and it can differ from the href); an empty value
  // or "true" falls back to the href itself, useful for primary nav entries like
  // "Components" (href="/components/") that should light up on
  // /components/card, /components/modal, etc.
  // Links whose current-state another party owns are left untouched,
  // the same hands-off rule as href-less links: links with NO href
  // (server-rendered MatchPath items in a sidebar where the active
  // determination is prefix-based, only the server has the prefix-match
  // context) and links carrying data-cui-activelink-skip (an
  // author-side escape hatch for a highlight owned by app code or a
  // hand-set attribute).
  // navigated is false only for the load-time sweep of a document that
  // has not navigated client-side: the server's first-paint mark on a
  // data-cui-activelink link is then still the truth, even where the
  // href is not exactly the URL (Active on /orders served at
  // /orders?page=2, or on a detail page), so the sweep leaves it.
  // Every link inside a <nav> landmark, plus links that opt in by
  // attribute wherever they sit: a header link carrying
  // data-cui-match-prefix outside a nav was silently never marked (#503).
  const LINKS = 'nav a, a[data-cui-activelink], a[data-cui-match-prefix]';
  // /about and /about/ name one page: a static export links the
  // slashed form its host serves, and a link it did not rewrite (a
  // search result, a widget's chrome) lands on the bare one.
  // A tab strip keeps its rule across the slash too, so an href's query
  // is compared after its path's bare form.
  const bare = (p) => (p.length > 1 && p.endsWith('/') ? p.slice(0, -1) : p);
  // trimURL trims an href's ends as the URL parser does: C0 controls
  // and space only (sectionMenuTrim on the server), not String.trim's
  // set, which keeps a leading \x1f ("\x1f#sec" then read as a page
  // link) and strips a no-break space the parser keeps in a path.
  const trimURL = (s) => s.replace(/^[\x00- ]+|[\x00- ]+$/g, '');
  // The browser encodes Unicode in pathname while SSR may keep it in href.
  // URL.pathname gives both the same spelling without decoding %2F or %3F
  // into separators, or treating another origin's link as a local route.
  // A link resolves against the page being matched (at), the way the
  // browser follows it from there: ?status=open on /orders?page=2 is
  // /orders?status=open, and /docs/../here is /here.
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
  // URL.search spells it, so /search?q=café is /search?q=caf%C3%A9.
  // The whole href is parsed, fragment and all, as the browser follows
  // it: the space in "?status=open #x" is the query's %20, where a cut
  // at # first left a trailing space the parser trimmed.
  // The key is bare: it is compared as it is, never bared again
  // (/orders// is /orders/, not /orders, as the server keys it).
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
  // section.
  const matches = (link, href, path, pathOnly, inTabStrip) => {
    // The screen test reads the href without its fragment: a ? inside
    // #details?spec is no query.
    const k = key(href);
    if (k === key(path || '') || (!k.includes('?') && k === pathKey(pathOnly) && !inTabStrip(link))) return true;
    if (!link.hasAttribute('data-cui-match-prefix')) return false;
    // The attribute's VALUE is the prefix when non-empty — the
    // sidebar emits its MatchPath there, and the owned section can
    // differ from the href (an overview link deep in a section that
    // still owns the section root). An empty value, or "true" as
    // boolean attributes are often written, keeps the href as the
    // prefix.
    const attrPrefix = (link.getAttribute('data-cui-match-prefix') || '').trim();
    const hrefPath = (attrPrefix && attrPrefix !== 'true' ? attrPrefix : href).split('?')[0].split('#')[0];
    // Match on SEGMENT boundaries, and accept the canonical
    // no-trailing-slash href (/docs) as well as the trailing-slash
    // form (/docs/), apps register /docs, so requiring the slash
    // left the ordinary case permanently dark. /docs-old shares a
    // text prefix with /docs but not a segment, so it stays out.
    // "/" matches only the root, otherwise every nav link would
    // match every page. Both sides drop the locale prefix first: a
    // home link under /es is /es, the root all the same.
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
    // the server picks.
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
    // server-marked tabs are cleared there even in freshly swapped
    // markup, so the strip never shows two current tabs.
    const matched = new Map(), stripHit = new Set();
    for (const link of (scope || document).querySelectorAll(LINKS)) {
      const href = link.getAttribute('href');
      if (!href) continue; // server-managed (MatchPath, dynamic), hands off
      if (link.hasAttribute('data-cui-activelink-skip')) continue;
      // A query-less href names a screen, and the URL's query is that
      // screen's in-page state (sort, page, filter), so /ask stays
      // current on /ask?page=2, as the server marks it. An href with
      // its own query (a filter tab) can only match the exact URL, and
      // so can its query-less sibling in a tab strip: the "All" tab
      // (/orders) stays dark on /orders?status=open and on its pages.
      // The URL parser trims the href's ends first: " #sec" is a
      // fragment and " " names no page, as sectionMenuMatcher reads them.
      const t = trimURL(href);
      if (!t || t[0] === '#') continue;
      const active = matches(link, href, path, pathOnly, inTabStrip);
      matched.set(link, active);
      if (active && inTabStrip(link)) stripHit.add(link.closest('nav') || document);
    }
    // A section menu marks one current link, as its server render does:
    // an exact lead or item first, then any lead or item, then the first
    // group heading. A heading linking /orders/?status=open over an item
    // linking /orders?status=open lit both. The server's own mark on a
    // matching link wins while it is this URL's (no navigation yet, or
    // markup the navigation just swapped in): an item set Active by hand
    // after an earlier link to the same page stayed lit beside it. Every
    // other link in a menu that has a winner is cleared, whoever marked it.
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
        // The closest [data-hui-sidebar-group] or <details> ancestor,
        // either spelling a host may render; a details opens through
        // its reflected property, anything else through the attribute
        // the host's CSS keys on. Only a group INSIDE the link's own
        // <nav> is one: a <details> that wraps the whole nav (the site
        // header's phone drawer) is a menu, and opening it on load put
        // the drawer over every page. A group already open is not
        // written: the write alone is an open-attribute change that a
        // persistent disclosure would store as the reader's choice.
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
        // sidebar marks every leaf so its first-paint aria-current is
        // this sweep's to move) or a data-cui-match-prefix link (the
        // sidebar emits its MatchPath there so the sweep can re-derive
        // the item) is activelink-owned, so the SSR first-paint mark on
        // it must not survive a navigation that moved elsewhere — two
        // lit entries was the bug, and the module loads idle, so the
        // navigation can land before it ever stamped .active on the
        // old link. Host-rendered navs with neither (pagination, server
        // breadcrumbs) keep owning their attributes; a runtime sweep
        // must not strip them. The data-cui-activelink handover only
        // covers navigations: with none, the server's mark stays, except
        // in a tab strip, where another tab matched the URL exactly or
        // the mark sits on the strip's query-less "All" tab for this
        // screen, current only at its exact URL (/orders, dark on
        // /orders?page=2). A query-less link to another screen in the
        // same nav keeps the server's mark.
        link.removeAttribute('aria-current');
        link.classList.remove('active', 'is-active');
      }
    }
  };

  // A rel=alternate hreflang link names this page in another locale (a
  // language switcher, ui.LanguageMenu). Chrome that outlives a swap
  // still points at the page it was rendered on, so every sweep points
  // it at the page the reader is on now, the way the server builds it
  // (i18n.PathLocales.Path): the default locale plain, the others under
  // /<tag> after the export's base. A tag outside the app's locale set
  // is an alternate on another site and is left alone.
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
  // its mount: sweep the announced root so its nav marks the page the
  // drawer opened over. Scoped to the root, so the page is not swept.
  // While a navigation is in flight before commit, location already
  // holds the speculative destination while G._navBase names the page
  // still shown. Both navigators clear it as their swap commits, before
  // gofastr:navigate, so a drawer opened by a listener of that event
  // marks the destination; a cold envelope load is pending all the same
  // (it takes its epoch and moves the router's path before the module
  // lands, and _navBase stays set until its swap commits).
  document.addEventListener('fui:widget-open', (e) => {
    const root = e.detail && e.detail.root;
    const pending = G._navBase != null;
    if (root && root.querySelectorAll) update(pending ? G._navBase : location.pathname + location.search, true, root);
    if (!pending) alternates();
  });
  // Correct the highlight for wherever the page is NOW, SSR covered the
  // initial URL, but a navigation may have happened before idle load.
  // Boot's navigate listener records one in G._navigated; without it
  // the sweep only stamps matches and leaves the handed-over marks.
  // It also keeps the latest navigation's swapped root (G._navRoot):
  // the marks its server wrote inside are the new page's and stay,
  // while a stale mark outside it is cleared. Taken once and dropped,
  // so no detached root outlives the load.
  const first = () => {
    const navRoot = G._navRoot;
    G._navRoot = null;
    update(location.pathname + location.search, !!G._navigated, null, navRoot);
    alternates();
  };
  // A navigation still loading has already pushed its URL, so location
  // names a page that may never render: a failed fetch, or a leave
  // guard that keeps the page, rolls the URL back, and nothing sweeps
  // again. Both navigators (and the leave guard's rollback) clear
  // G._navBase and then the root's aria-busy when the live one settles:
  // the first sweep waits for that. A navigation that commits meanwhile
  // is swept by the listener above, so the wait then has nothing to do.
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
