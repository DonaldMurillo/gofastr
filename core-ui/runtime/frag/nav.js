// nav.js: SPA router (spec fragment `nav`, boot class; deps: kernel+signals).
// Owns: <a> click hijack, history.pushState, popstate, screen cache,
// layout-chain-aware swaps (deepest shared layer), document-lifetime
// script boundaries (hard document load at a data-cui-doc scope edge),
// updateActiveLink, document.title writes, the navigate() namespace
// member.
//
// This is the PLAIN navigator: byte-for-byte the pre-layout source
// plus the itemised fixes every page needs (error pages through the
// swap path, pointer-modality focus, the atomic seed merge, the
// data-cui-open anchor guard) and two seams the demand modules own —
// the commit seam (_swapCommit delegates to the transition module so a
// plain page declaring a transition gets one) and the opt-in
// stand-down (a document holding an outlet, area, or loading template hands its
// navigations to the envelope module: the pending path rides a
// one-field slot, the module load starts, and this navigator stands
// down; the module carries its own navigator, cache and tail). The
// epoch lives on the shared NS._navEpoch slot so both navigators and
// the supersede rule (NS._navLive) see one counter.

  // -----------------------------------------------------------------------
  // Router: known routes from screen registration. Navigation's own
  // table, so the embed composition, which never navigates, carries
  // none of it; the kernel reads the inline block into
  // window.__gofastr_routes before this runs.
  // -----------------------------------------------------------------------
  const _G = window.__gofastr;
  const routes = new Map(); // path → { preload, layouts, redirect, docScripts }
  const registerRoutes = (routeList) => {
    if (!Array.isArray(routeList)) return;
    for (const r of routeList) {
      routes.set(r.path ?? r.Path, {
        // Prefetch mode: '' (never) | 'hover' | 'visible' | 'eager'.
        preload: r.preload ?? r.Preload ?? '',
        // Layout chain as layer keys, outermost → innermost.
        layouts: r.layouts ?? r.Layouts ?? [],
        redirect: r.redirect ?? r.Redirect ?? '',
        // Document-lifetime scripts in scope for this route (src
        // values). Nav compares the destination's set against the live
        // document's data-cui-doc scripts; a difference is a document
        // boundary, never a partial swap.
        docScripts: r.docScripts ?? r.DocScripts ?? [],
        noCache: !!r.noCache,
      });
    }
  };
  registerRoutes(window.__gofastr_routes);

  // -----------------------------------------------------------------------
  // Screen cache: stores rendered screens for instant back-navigation.
  // Each entry records the layout LAYER its html renders below ('' = a
  // layout-less page's whole <main>), so replaying it swaps exactly the
  // right content cell, never a class-name guess, never an unwrap pass.
  // -----------------------------------------------------------------------
  const screenCache = new Map(); // path → { html, title, layer }
  // sseMeta reads the live stream-id carrier from a document (default:
  // the live one). The SSE module re-reads it on every reconnect, so
  // pointing it at a fresh session id is the whole recovery contract.
  const sseMeta = (d) => (d || document).querySelector('meta[name="gofastr-sse"]');
  // _who finds who the stream's address is for: its session and its tab tag.
  const _who = /\b(session|tab)=[^&]*/g;
  const MAX_CACHE_SIZE = 20;

  // True LRU: Map preserves insertion order, so delete+set on every
  // write/read promotes the path to most-recently-used; oldest entry
  // is always keys().next() when we exceed the cap.
  const cacheScreen = (path, html, title, layer) => {
    if (routeEntry(path)?.noCache) return;
    screenCache.delete(path);
    if (screenCache.size >= MAX_CACHE_SIZE) {
      screenCache.delete(screenCache.keys().next().value);
    }
    // vt is the transition pick this entry landed with, read off the
    // hook at write time (the commit settles the pick before the apply
    // writes), so a replay keeps the Back/Forward edge rule.
    screenCache.set(path, { html, title, layer: layer || '',
      vt: (_G._navHooks.transition?.pick() || '') });
  };

  // --- Layout chain primitives ---
  // The server marks every layout layer with data-cui-layout-key (its
  // identity) and the layer's content cell with data-cui-layout-slot (the
  // swap target). The route manifest carries each route's chain in
  // `layouts` (outermost → innermost). Document order of the key-marked
  // elements IS the chain order, a wrapper precedes its descendants.
  const domChainKeys = () => [...document.querySelectorAll('[data-cui-layout-key]')].map((el) => el.getAttribute('data-cui-layout-key'));
  // Attribute-compare in a loop instead of an attribute selector: keys
  // contain '/' and ':', and getAttribute needs no escaping.
  const findSlot = (key) => {
    if (!key) return null;
    for (const el of document.querySelectorAll('[data-cui-layout-slot]')) {
      if (el.getAttribute('data-cui-layout-slot') === key) return el;
    }
    return null;
  };
  const mainEl = () => document.querySelector('[role="main"]') ?? document.querySelector('main');
  // routeEntry: manifest lookup with trailing-slash tolerance and dynamic
  // patterns. Pattern awareness matters for chains, a concrete URL of a
  // "/:param" route must resolve to that route's chain, not to "no
  // layouts" (which read as cross-chain and forced a shell rebuild on
  // every dynamic-route nav).
  // Typed segment constraints, the same tests core-ui/app/constraints.go
  // runs at resolve. The manifest lists dynamic routes in the server's
  // registration order, so with these the first match here is the route
  // the server serves: /orders/help skips /orders/:id:int for
  // /orders/:slug, and reads that route's layouts and docScripts.
  const _segTest = { int: /^\d+$/, uuid: /^[\da-f]{8}(-[\da-f]{4}){3}-[\da-f]{12}$/i, alpha: /^[a-z]+$/i, alnum: /^[a-z\d]+$/i };
  // A segment in the server's routing form (app.RoutePath): percent-
  // decoded, so /orders/%31 is the :id:int route there and here, with a
  // decoded "%" or "/" kept escaped so it stays one segment; a segment
  // that does not decode (%E0%A4) is taken literally, never thrown.
  const _routeSeg = (s) => { try { s = decodeURIComponent(s); } catch (_) {} return s.replace(/[%/]/g, (part) => encodeURIComponent(part)); };
  const _routeMatch = (seg, part) => seg[0] === ':' ? (_segTest[seg.split(':')[2]] || /./).test(part) : seg === part;
  const routeEntry = (path) => {
    // Routes register unprefixed: /es/pricing looks up /pricing.
    const clean = _unlocalize(path.split('?')[0].split('#')[0]).split('/').map(_routeSeg).join('/');
    // A screen group registers its root as "/components/" but links may
    // write "/components", the server redirects between them, so the
    // SPA router must accept both forms.
    const r = routes.get(clean) || clean !== '/' && routes.get(clean.endsWith('/') ? clean.slice(0, -1) : clean + '/');
    if (r) return r;
    const parts = clean.split('/').filter(Boolean);
    for (const [pattern, entry] of routes) {
      if (!pattern.includes(':')) continue;
      const pp = pattern.split('/').filter(Boolean);
      // Catch-all patterns ("*") accept >= prefix length; others exact.
      if (pattern.includes('*') ? parts.length < pp.length : pp.length !== parts.length) continue;
      // Each literal segment must align; a dynamic segment (":name",
      // incl. the catch-all ":name*") matches any value its constraint
      // (":id:int", ":id:uuid", ":id:alpha", ":id:alnum") accepts.
      if (pp.every((seg, i) => _routeMatch(seg, parts[i]))) return entry;
    }
    return null;
  };
  // Follow manifest entry.redirect chains (<=8 hops), merging query/hash.
  const _red = (cur) => {
    let d = null;
    for (let n = 0; n <= 8; n++) {
      const to = routeEntry(cur)?.redirect;
      if (!to || to.includes('/:') || to.includes('{') || !_G._originOK(to)) return d;
      try {
        const s = new URL(cur, document.baseURI);
        d = new URL(routeEntry(to) ? _lp(to) : to, document.baseURI);
        if (!d.search) d.search = s.search;
        else if (s.search) {
          const dp = d.searchParams, keys = new Set(dp.keys());
          for (const [k, v] of s.searchParams) if (!keys.has(k)) dp.append(k, v);
        }
        d.hash ||= s.hash;
        cur = d.pathname + d.search + d.hash;
      } catch (_) { return null; }
    }
    return null;
  };
  // Count of outermost layers the live DOM shares with the target chain.
  // An empty key never matches (unnamed layers have no stable identity).
  const sharedDepth = (layouts) => {
    const dom = domChainKeys();
    let d = 0;
    while (d < dom.length && d < layouts.length && layouts[d] && dom[d] === layouts[d]) d++;
    return d;
  };

  // --- Document-lifetime scripts (capability boundary) ---
  // A script the host registers with a page scope rides the rail as
  // <script src data-cui-doc>, and the route manifest carries each
  // route's set as docScripts. Such a script installs capabilities
  // INTO the document (WebMCP's navigator.modelContext tools are the
  // driving case), and two browser facts make its scope edge a
  // document boundary: removing the tag does not uninstall what the
  // script installed, and a partial swap never runs a body script, so
  // a destination needing a script this document never loaded would
  // stay without it. Navigation across an edge must therefore load a
  // real document; equal sets stay partial.
  // Truth for THIS document is the live DOM (a stale manifest entry
  // must never lend this document's capabilities to a route); the
  // destination's entry carries the empty set when unknown. Compare
  // sorted src lists joined on a newline: the manifest array is sorted
  // server-side, and a newline can never appear in a registered src
  // (the rail rejects control characters), so unlike a comma it cannot
  // make two different sets read as one string.
  const crossesDocBoundary = (destPath) => {
    // Another locale is another document: its lang, its strings table
    // and every server-rendered word differ, not just the screen.
    if (_localeOf(destPath) !== _localeOf(location.pathname)) return true;
    const dest = routeEntry(destPath)?.docScripts || [];
    const srcs = [];
    for (const s of document.querySelectorAll('script[data-cui-doc]')) {
      const v = s.getAttribute('src');
      if (v) srcs.push(v);
    }
    return srcs.sort().join('\n') !== dest.join('\n');
  };
  // A server redirect (X-Gofastr-Location) into another document loads
  // it in place of the requested URL. Both navigators ask before they
  // replace the URL: the boundary reads the locale off location.
  const _docRedirect = (to) => !_G._originOK(to) || (crossesDocBoundary(to) && (location.replace(to), true));
  _G._docRedirect = _docRedirect;
  // fetch follows a 3xx itself (uihost answers one for any target that
  // is not a safe relative path), so only the response URL says where
  // the reader landed. Another origin or another document loads as a
  // document (null: handled); a page in this document comes back as its
  // path, for the X-Gofastr-Location leg; '' when nothing redirected.
  const _followed = (r, path) => {
    // A policy sending the reader off the app: fetch could not follow
    // it there, so the server names it and the page goes.
    const doc = r.headers.get('X-Gofastr-Document');
    if (doc) {
      if (!/^https?:\/\//i.test(doc)) throw new Error('HTTP 303');
      location.replace(doc);
      return null;
    }
    if (!r.redirected || !r.url) return '';
    if (!_G._sameOrigin(r.url)) { location.replace(r.url); return null; }
    const to = resolvePath(r.url);
    return to === path ? '' : _docRedirect(to) ? null : to;
  };
  _G._followed = _followed;

  // Page-owned metadata travels with cached page content, independently of
  // the layout boundaries the navigator keeps. Scripts are never copied.
  const syncPageHead = (root, skipCSRF) => {
    const carrier = root && (root.matches?.('template[data-cui-page-head]') ? root : root.querySelector('template[data-cui-page-head]'));
    const source = carrier ? new DOMParser().parseFromString(_html(carrier.getAttribute('data-cui-page-head') || ''), 'text/html') : (root && root.nodeType === 9 ? root : null);
    if (!source) return;
    const nodes = source.querySelectorAll(':is(meta,link)[data-cui-page-meta],meta[name="csrf-token"]');
    document.head.querySelectorAll(':is(meta,link)[data-cui-page-meta]').forEach(node => { if (node.name !== 'csrf-token') node.remove(); });
    for (const node of nodes) {
      if (node.matches('meta:not([name]):not([property]),meta[http-equiv]')) continue;
      if (node.tagName === 'LINK') {
        try { if (!/^https?:$/.test(new URL(node.getAttribute('href'), location.href).protocol)) continue; } catch (_) { continue; }
      }
      const copy = node.cloneNode();
      for (const attr of copy.getAttributeNames()) if (/^on/i.test(attr)) copy.removeAttribute(attr);
      if (copy.name === 'csrf-token') {
        if (skipCSRF) continue;
        document.head.querySelector('meta[name="csrf-token"]')?.remove();
      }
      document.head.append(copy);
    }
  };
  // A fetched document is read here, never shown. A document parser
  // still judges each inline <style> in it against the LIVE page's
  // Content-Security-Policy, which lists the first document's hashes and
  // not this one's: one refused style-src report per head sheet, on
  // every navigation that fetches a whole page. Nothing reads those
  // sheets (the destination's components link their own), so the ones
  // ahead of <body> go before the parse. The walk steps over script,
  // comment and title text: a "<style>" there is not a tag. Each span
  // ends at its close or at the end of the response: one that could only
  // end at its close was retried from every later unclosed opener, a
  // read of the rest of the response each time (40k unclosed "<!--" in
  // 1 MB held the main thread 4.5 s). An unclosed span holds the rest of
  // the document, as the parser reads it, so the response then parses as
  // it came, as it does with no <body>.
  const parseDoc = (h) => {
    const re = /<script\b[^]*?(?:<\/script\s*>|$)|<!--[^]*?(?:-->|$)|<title\b[^]*?(?:<\/title\s*>|$)|(<style\b[^]*?(?:<\/style\s*>|$))|(<body\b)/gi;
    let out = '', i = 0, m;
    while ((m = re.exec(h)) && !m[2]) if (m[1]) { out += h.slice(i, m.index); i = re.lastIndex; }
    return new DOMParser().parseFromString(_html(m ? out + h.slice(i) : h), 'text/html');
  };
  _G._parseDoc = parseDoc;
  const docCarrier = (source) => {
    const carrier = source.createElement('template');
    carrier.setAttribute('data-cui-page-head', Array.from(source.head.querySelectorAll(':is(meta,link)[data-cui-page-meta],meta[name="csrf-token"]'), node => node.outerHTML).join(''));
    for (const attr of ['lang', 'dir']) {
      const value = source.documentElement[attr];
      if (value) carrier.setAttribute('data-cui-' + attr, value);
    }
    const skip = source.querySelector('[data-skip-link]');
    if (skip) carrier.setAttribute('data-cui-skip-label', skip.textContent);
    // The live document's head block is the first page's: after a soft
    // nav its words are the table applyDocShell last set.
    carrier.setAttribute('data-cui-strings', JSON.stringify(source == document ? _says : _json(source.getElementById('gofastr-strings')?.textContent)));
    return carrier.outerHTML;
  };
  _G._docCarrier = docCarrier;
  // docSeed is a whole document's page-scoped signal seed, as the
  // #gofastr-signals-partial island a partial carries. The head seed
  // mixes scopes; #gofastr-signals-page names its page-scoped keys, so
  // only those ride and a global keeps its first-seen rule. Placed in a
  // swapped or cached body, the swap's merge applies it: Back to the
  // first page of a visit, or a fetched document, restores page state
  // the way a partial does. A host that names no keys restores none.
  // (A whole document never carries a partial island of its own.)
  // The envelope module reads it too.
  const docSeed = (source) => {
    const flat = _json(source.getElementById('gofastr-signals')?.textContent);
    const names = _json(source.getElementById('gofastr-signals-page')?.textContent);
    if (!flat || !Array.isArray(names)) return '';
    const p = {};
    // A name the seed lacks stays undefined, which JSON drops.
    for (const k of names) p[k] = flat[k];
    // The island is re-parsed from a string: a value holding
    // "</script>" must not end it.
    return '<script type="application/json" id="gofastr-signals-partial">' + JSON.stringify({ p }).replace(/</g, '\\u003c') + '</script>';
  };
  _G._docSeed = docSeed;

  // Cache the initial page so back-navigation to it works instantly.
  // Route through cacheScreen() so the LRU cap is enforced uniformly.
  const initialMain = mainEl();
  if (initialMain) {
    // Key with the search string too, every later entry (and
    // currentPath) is keyed pathname+search, and invalidate()
    // matches against that form. The layer is <main>'s own slot key:
    // the boot html spans everything below layer 0.
    cacheScreen(location.pathname + location.search, docCarrier(document) + docSeed(document) + initialMain.innerHTML, document.title, initialMain.getAttribute('data-cui-layout-slot') || '');
  }


  // -----------------------------------------------------------------------
  // Client-side router
  // -----------------------------------------------------------------------
  // resolvePath turns any href (absolute or relative, with or without
  // query/hash) into a path+search string anchored at the current
  // location. "?p=2" → "/components/pagination?p=2", "/about" → "/about".
  const resolvePath = (href) => {
    try {
      const u = new URL(href, location.href);
      return u.pathname + u.search;
    } catch (_) { return href; }
  };

  // -----------------------------------------------------------------------
  // Client-side navigation, fetch partial HTML, swap at the deepest
  // layer the current DOM shares with the target route's layout chain.
  // -----------------------------------------------------------------------

  // In-flight dedup: if a SPA-nav to the same path is already
  // running, drop the redundant call. Matches the DataTable + search
  // dedup pattern (one click = one request). Path -> the epoch of the
  // navigation that requested it.
  const _pendingNav = new Map();
  // Monotonic nav generation. Captured at the start of each loadPage
  // call; after any await, a response whose epoch is no longer the
  // latest MUST NOT touch the DOM, currentPath, or history. Without
  // this, a rapid A→B where A's fetch resolves last swaps <main> back
  // to A's content while the URL bar already says B, and a repeat
  // click on B no-ops (fullPath === currentPath), stranding the user.
  // The supersede rule, one decision: "is this navigation still the
  // current one?" Every point that applies DOM, cache or history asks
  // exactly this — in both navigators, the loading scheduler, the
  // parts pump — and nothing else may decide it. The epoch is the
  // shared NS._navEpoch slot, so the plain navigator, the envelope
  // module's navigator and the demand modules all read one counter.
  const _navLive = (epoch) => epoch === _G._navEpoch;

  // Mini toast used by loadPage failures, strict-CSP-clean (no
  // inline styles since the .cui-nav-toast class is shipped via
  // frameworkBuiltinCSS).
  const _showNavToast = (msg) => {
    const t = doc.singleton('cui-nav-toast', () => {
      const d = document.createElement('div');
      d.className = 'cui-nav-toast';
      d.setAttribute('role', 'alert');
      return d;
    });
    t.textContent = msg;
    t.classList.add('is-visible');
    clearTimeout(t._fuiTimer);
    t._fuiTimer = setTimeout(() => t.classList.remove('is-visible'), 8000);
  };

  // Wait for component styles before measuring hash/history destinations.
  // A superseding navigation or USER scroll intent cancels either write,
  // including the second pass after two animation frames. Intent is
  // tracked as a counter bumped by wheel/touch/key/pointer input: pixel
  // identity cannot be the cancel test, because the stylesheet wait's
  // own purpose — cold CSS landing after the swap — can grow content
  // above the viewport, and the browser's scroll anchoring then moves
  // scrollY with no user input at all (observed: 1200 → 2682 on a
  // 1482px growth). Cancelling on that drift skipped the first write
  // and the hash target was never reached; only real input cancels.
  let _userScrolls = 0;
  const _userIntent = () => { _userScrolls++; };
  for (const ev of ['wheel', 'touchmove', 'keydown', 'pointerdown']) {
    addEventListener(ev, _userIntent, { capture: true, passive: true });
  }
  const _settleScroll = async (fn) => {
    const epoch = _G._navEpoch;
    const u0 = _userScrolls;
    await _G._sheetsFor(document);
    if (!_navLive(epoch) || _userScrolls !== u0) return;
    fn();
    const x = scrollX, y = scrollY;
    requestAnimationFrame(() => requestAnimationFrame(() => {
      if (_navLive(epoch) && _userScrolls === u0 && scrollX === x && scrollY === y) fn();
    }));
  };

  // scrollToHash scrolls to the element targeted by the current URL
  // fragment after a SPA swap; falls back to the top when there is no
  // fragment or no matching element. Reads location.hash (set by the
  // click handler's pushState / by the browser on popstate) so back /
  // forward and in-link fragments all land on the right section instead
  // of always jumping to the top. location.hash keeps the fragment
  // percent-encoded (#caf%C3%A9 for id="café"), so the decoded id is
  // tried after the raw one, the order the browser's own fragment
  // scroll uses; a fragment that does not decode (#100%) stays raw.
  const scrollToHash = () => {
    const id = (location.hash || '').replace(/^#/, '');
    _settleScroll(() => {
      if (id) {
        let el = document.getElementById(id);
        if (!el) try { el = document.getElementById(decodeURIComponent(id)); } catch (_) {}
        if (el) {
          el.scrollIntoView({ block: 'start' });
          return;
        }
      }
      window.scrollTo(0, 0);
    });
  };

  // --- History entry identity + scroll restoration ---
  // Every history entry the runtime writes carries {__fui: <id>} so
  // back/forward can restore the exact scroll position it left, and
  // {__fup: [numbering, position]}: its place in history. A push sits
  // one past the entry it leaves, a replace keeps its entry's place
  // (and id), and an entry without a place starts a numbering of its
  // own, so no position is ever guessed. Both live in history.state and
  // survive a reload; the navigation-guard module reads them to undo a
  // Back or Forward by its exact distance where the browser has no
  // Navigation API. The same URL in two entries is never one entry.
  // scrollRestoration is manual: the browser's own restore fires before
  // the swapped content exists and clamps to the wrong page's height.
  try { history.scrollRestoration = 'manual'; } catch (_) {}
  const SCROLL_KEY = 'gofastr:scroll';
  // In-memory map id → [x,y], seeded from sessionStorage so a reload
  // keeps its position despite manual restoration (in-memory writes
  // are per scroll event, cheap).
  const _scrollStore = (() => {
    try { return JSON.parse(sessionStorage.getItem(SCROLL_KEY)) || {}; } catch (_) { return {}; }
  })();
  let _entrySeq = 0;
  for (const k in _scrollStore) { const n = +k; if (n > _entrySeq) _entrySeq = n; }
  // A scroll is recorded under the entry whose page the DOM shows
  // (_held || _entryId): the entry the browser is on, except while a
  // Back or Forward to another page is still loading. Then it is the
  // entry left (_held) until a swap commits (either navigator's
  // gofastr:navigate): a second traversal before the first committed
  // wrote the page still shown into the destination's slot.
  let _entryId = 0, _held = 0;
  addEventListener('gofastr:navigate', () => _held = 0);
  // The tag of an entry: a push (step 1) gets a new id one place past
  // the entry the browser is on, a replace (step 0) keeps that entry's
  // id and place. A numbering is a random number.
  const _entryTag = (step) => {
    const s = history.state, p = s && s.__fup;
    return { __fui: step || !(s && s.__fui) ? ++_entrySeq : s.__fui, __fup: p ? [p[0], p[1] + step] : [Math.random(), 0] };
  };
  // Adopts the entry the browser is on (at boot, and on a popstate the
  // router takes): its id, or a tag for an entry that lacks one, keeping
  // whatever state other code put there. The sequence moves past every
  // id seen, so a reload whose stored ids lag never reissues one.
  const _adopt = () => {
    const s = history.state;
    _entryId = s && s.__fui;
    if (_entryId > _entrySeq) _entrySeq = _entryId;
    if (!_entryId || !s.__fup) {
      const t = _entryTag(0);
      _entryId = t.__fui;
      try { history.replaceState({ ...s, ...t }, '', location.href); } catch (_) {}
    }
  };
  _adopt();
  // What the entry held when this document began: the boot restore may
  // wait for DOMContentLoaded, and by then this document's own writes (a
  // rail revealing its current link, then scrollend) are in the store.
  const _bootEntry = _scrollStore[_entryId] || [];
  // An entry's place: the window offset, then each keyed scroll
  // container's offset ([data-cui-scroll-persist], by key) and the
  // TOC or rail anchor marked active. Like the window offset it belongs
  // to the entry, so only a reload or a Back/Forward into the entry
  // restores it. A fresh load (a link, a typed URL, location.assign)
  // starts an entry with nothing stored: a rail reveals its current
  // link, and no heading stays marked at the top of the page.
  const _pos = (o = {}) => {
    for (const el of document.querySelectorAll('[data-cui-scroll-persist]')) {
      const k = el.getAttribute('data-cui-scroll-persist');
      if (!k || isReservedSignalKey(k)) continue;
      o[k] = el.scrollTop | 0;
    }
    return [scrollX | 0, scrollY | 0, o, document.querySelector('[data-hui-toc] a.is-active, [data-hui-rail] a.is-active')?.getAttribute('href')];
  };
  const _persistScroll = () => {
    _scrollStore[_held || _entryId] = _pos();
    const ids = Object.keys(_scrollStore);
    // Cap the persisted map; the oldest ids are the least likely to be
    // reachable via Back.
    if (ids.length > 50) {
      ids.sort((a, b) => a - b);
      for (const id of ids.slice(0, ids.length - 50)) delete _scrollStore[id];
    }
    try { sessionStorage.setItem(SCROLL_KEY, JSON.stringify(_scrollStore)); } catch (_) {}
  };
  // Persisted once per gesture on scrollend, and whenever the page is
  // hidden or leaves: a reload or leave, and a background tab the browser
  // may discard without pagehide, in a browser without scrollend too.
  window.addEventListener('scroll', () => {
    _scrollStore[_held || _entryId] = [scrollX | 0, scrollY | 0];
  }, { passive: true });
  addEventListener('scrollend', _persistScroll);
  document.addEventListener('scrollend', (e) => {
    if (e.target?.hasAttribute?.('data-cui-scroll-persist')) _persistScroll();
  }, { capture: true, passive: true });
  addEventListener('visibilitychange', () => document.hidden && _persistScroll());
  addEventListener('pagehide', _persistScroll);
  // Restores the entry's place at runtime boot (usually before first
  // paint): persistent disclosures first, so scroll containers measure
  // their real height, then keyed scroll containers, the active TOC
  // anchor and the window offset. A URL fragment wins for the window and
  // names the TOC anchor; a single guarded rAF settles if late sheets
  // shift layout height.
  // Puts each keyed scroll container ([data-cui-scroll-persist]) back
  // at the offset an entry recorded for its key, 0 included, and marks
  // it restored so a rail keeps it instead of revealing its current
  // link. Returns the [element, offset] pairs it set. Shared by the
  // boot restore and a Back/Forward that swaps the container in.
  const _restoreKeyed = (keyed, restored = []) => {
    for (const el of document.querySelectorAll('[data-cui-scroll-persist]')) {
      const y = keyed?.[el.getAttribute('data-cui-scroll-persist')];
      if (typeof y === 'number') {
        el.scrollTop = y;
        el._cuiScrollRestored = true;
        restored.push([el, y]);
      }
    }
    return restored;
  };
  // _putScroll puts an entry's recorded position back: its keyed
  // containers, then the window.
  const _putScroll = (p) => { _restoreKeyed(p[2]); window.scrollTo(p[0], p[1]); };
  const _restoreReloadState = () => {
    for (const d of document.querySelectorAll('details[data-hui-disclosure-persist]')) _restoreDisclosure(d);
    const e = _bootEntry, restored = _restoreKeyed(e[2]);
    const tocHref = location.hash || e[3];
    if (typeof tocHref === 'string' && tocHref) {
      for (const nav of document.querySelectorAll('[data-hui-toc], [data-hui-rail]')) {
        for (const a of nav.querySelectorAll('a[href^="#"]')) {
          if (a.getAttribute('href') === tocHref) {
            a.classList.add('is-active');
            a.setAttribute('aria-current', 'true');
            break;
          }
        }
      }
    }
    const p0 = !location.hash && e.length && e;
    if (p0) window.scrollTo(p0[0], p0[1]);
    if (p0 || restored.length) {
      requestAnimationFrame(() => {
        if (_userScrolls) return;
        for (const [el, y] of restored) if (el.scrollTop !== y) el.scrollTop = y;
        if (p0 && (scrollX !== p0[0] || scrollY !== p0[1])) window.scrollTo(p0[0], p0[1]);
      });
    }
  };
  if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', _restoreReloadState, { once: true });
  else _restoreReloadState();

  // The PUBLIC alias every runtime call site uses: modules wrap
  // NS._pushURL to observe leaves (the envelope module's scroll
  // records). Internal callers must not bypass it.
  const _pushPub = (url, o) => _G._pushURL(url, o);
  // Single choke point for every history write in the runtime (the click
  // hijack, navigate(), RPC X-Gofastr-Push-State, widget/pane deep
  // links, intercepts). Assigns the entry id for scroll restoration,
  // moves the URL, and keeps currentPath in sync, modules that
  // pushState'd around the router left currentPath stale, so the next
  // popstate mis-diffed the URL change.
  // A replace keeps the entry: its id, its place and the state other
  // modules put on it (a guard's tag, a transition's pick).
  const _pushURL = (url, { replace = false } = {}) => {
    // Capture the outgoing entry's position synchronously, the scroll
    // listener is event-driven and can lag the traversal on slow
    // renderers; this is the last moment the old id is current.
    if (!replace) _scrollStore[_held || _entryId] = _pos();
    const t = _entryTag(+!replace);
    // 1: the browser refused the write (Safari's rate limit), nothing
    // changed.
    try { history[replace ? 'replaceState' : 'pushState'](replace ? { ...history.state, ...t } : t, '', url); } catch (_) { return 1; }
    _entryId = t.__fui;
    // A push leaves the page shown. A replace during a Back or Forward
    // still loading (a redirect leg) does not: the page left stays
    // shown, and its scrolls stay its own. A rollback to the page shown
    // (_navBase: a failed or declined navigation) makes this entry its.
    if (!replace || url === _G._navBase) _held = 0;
    currentPath = location.pathname + location.search;
  };

  // swapAtSlot replaces one layer's content cell. Closing disclosures
  // that would float over the destination content is
  // headless-disclosure's contract (framework/headless/disclosure.js,
  // on gofastr:navigate), not the navigator's.
  // The focus ring the navigation in flight asks for: false when it
  // began from a POINTER (detail > 0), true from a keyboard activation
  // (a synthesized click with detail 0). The swap moves focus onto the
  // fresh cell either way, but a pointer-initiated navigation must not
  // paint the ring: focusVisible:false keeps it keyboard signal.
  // undefined is a programmatic navigation (no click of its own): the
  // browser's heuristic decides. focusVisible:true there forced the
  // ring after a mouse-submitted RPC form. null is a redraw of a page
  // whose reader has focused nothing: focus stays where it is, or the
  // browser would ring the whole page.
  let _navRing;
  const _focusSwapTarget = (el) => {
    if (_navRing === null) return _navRing = void 0;
    el?.focus({ preventScroll: true, focusVisible: _navRing });
  };

  const swapAtSlot = (slot, html) => {
    slot.innerHTML = _html(html);
    mergeSeedFromDOM(slot);
    _G.scanAndLoadCSS(slot);
    // Move focus onto the fresh content so keyboard users are not
    // stranded on a detached node. Cells carry tabindex="-1".
    _focusSwapTarget(slot);
    return slot;
  };

  // swapShell replaces the whole layout shell (cross-chain navigation: no
  // shared root). newRoot is the destination page's outermost shell, or
  // its bare <main> when the destination has no layouts, so leaving a
  // chain for a plain page drops the old chrome instead of keeping it.
  // Delegated chrome handlers survive the swap; no hard reload (hard
  // rule 4).
  const shellEl = (d) => (d || document).querySelector('[data-cui-layout-key], [data-cui-screen-group]');
  const swapShell = (newRoot) => {
    const cur = shellEl() || mainEl();
    if (!cur || !newRoot) return null;
    const el = document.importNode(newRoot, true);
    cur.replaceWith(el);
    // Runtime-created body singletons live OUTSIDE the shell, so the
    // swap normally leaves them alone, but a layout that wrapped one
    // (or a future whole-body swap) must not silently drop them.
    doc.reattach();
    mergeSeedFromDOM(el);
    // The parent: the new shell root itself carries its layout's
    // data-cui-scope, and the scan reads descendants only.
    _G.scanAndLoadCSS(el.parentNode);
    _focusSwapTarget(mainEl());
    return el;
  };
  // applyDocShell syncs the document-level markers that ride the swapped
  // payload onto the document itself. <html lang> and the skip link live
  // OUTSIDE the shell the runtime swaps, so the server carries the
  // destination's values (data-cui-lang / data-cui-skip-label, from
  // App.LangForPath + SkipLabelForPath) on the outermost layer it
  // renders; after any swap this copies them onto documentElement.lang
  // (doc.setHtmlAttr, manifest-governed) and the skip link's text.
  // root is the swapped element (the new shell, or the slot that received
  // the payload); a payload with no markers changes nothing.
  const applyDocShell = (root, skipCSRF) => {
    syncPageHead(root, skipCSRF);
    const fresh = root && root.querySelector('template[data-cui-page-head][data-cui-lang]');
    // The destination's runtime words; none means English.
    if (fresh) _says = _json(fresh.getAttribute('data-cui-strings')) || {};
    const c = fresh || root && (root.matches('[data-cui-lang],[data-cui-skip-label]')
      ? root : root.querySelector('[data-cui-lang],[data-cui-skip-label]'));
    if (!c) return;
    const lang = c.getAttribute('data-cui-lang');
    if (lang) doc.setHtmlAttr('lang', lang);
    const skip = c.getAttribute('data-cui-skip-label');
    const link = skip && document.querySelector('[data-skip-link]');
    if (link) link.textContent = skip;
  };

  _G._applyDocShell = applyDocShell;

  // Shared tail of every successful swap. root is the swapped element,
  // exposed on the navigate event so teardown-aware modules can scope
  // cleanup to the region that actually changed. Active-link
  // highlighting rides the gofastr:navigate event (src/activelink.js,
  // idle-loaded), cosmetic post-nav work carved out of core.
  // ps is the restore target BOUND TO THIS NAVIGATION, loadPage
  // consumes the popstate's pending value at entry, so a superseded
  // back/forward can never leak its position into a later click's
  // finishNav. It reads the entry's record at commit (ps()): a
  // second Back or Forward to the same page while the first loads
  // moves the entry, and the commit restores the one the browser is on.
  const finishNav = (path, prevPath, cached, root, ps, skipCSRF) => {
    ps &&= ps();
    // _navShown counts the swaps this document committed (false before
    // the first): the page generation. It moves when a swap commits,
    // never when a navigation starts, so a form refusal that answers
    // while the old page still shows, or after the navigation failed, is
    // still its page's (src/formerrors.js report).
    _G._navShown++;
    applyDocShell(root, cached || skipCSRF);
    if (!ps && (location.hash || (prevPath || '').split('?')[0] != path.split('?')[0])) scrollToHash();
    // A Back/Forward puts the entry's keyed containers back before the
    // navigate listeners run, so a rail the swap replaced is marked
    // restored when its module looks (sectionmenu keeps it rather than
    // revealing the current link).
    if (ps) _restoreKeyed(ps[2]);
    // restored tells a listener this move put an entry back, so a rail
    // that stayed on screen keeps the offset just restored too. The
    // page shown is the destination now: a listener (a drawer opened
    // on the event) reads no _navBase.
    _G._navBase = null;
    window.dispatchEvent(new CustomEvent('gofastr:navigate', { detail: { path, prevPath, cached, root, restored: !!ps } }));
    // Restore AFTER the navigate listeners ran: overlay scroll-lock
    // releases (panes, modals) fire on that event and would clamp the
    // restored position. Same guarded settle pass as scrollToHash, so
    // a newer navigation's write always wins; the containers again,
    // once the incoming sheets have given them their height.
    if (ps) _settleScroll(() => _putScroll(ps));
  };

  // A navigation answer that arrives as HTML — 200 or NOT — can be
  // applied through the same swap paths a 200 takes (an error page
  // shows inside the shell instead of toasting). Anything else cannot,
  // and its fetch throws so the toast names the status, a 200 too:
  // its text has no <main>, so it would swap in a blank screen.
  /* gofastr:html-response-check */

  /** Fetch page, swap at the deepest shared layer. Caches for instant back-nav.
      from names the origin route when the caller already moved the URL,
      _pushURL syncs currentPath BEFORE loadPage runs on the click path,
      so capturing currentPath here would report the destination as its
      own origin (and X-Gofastr-From would stop naming the real one). */
  // The commit seam: one navigation's commit routes through the
  // transition module's wrapper when the document declared a
  // transition (a plain page declaring data-cui-vt runs this — its
  // swaps animate); without the module the commit applies directly,
  // the pre-layout behaviour, behind the supersede rule's check.
  // css: the incoming markup. Its component sheets load while the old
  // page is still on screen (kernel _cssReady), before the title, the
  // route announcement or the swap move to the new page; the
  // transition module reads the incoming vocabulary off it.
  const _swapCommit = async (epoch, from, to, apply, pickSrc, css, title) => {
    await _G._cssReady(css);
    if (!_navLive(epoch)) return;
    document.title = title;
    announceRoute(title);
    const T = _G._navHooks.transition;
    if (T) return T.commit(epoch, from, to, apply, pickSrc, css);
    apply();
  };

  const loadPage = (path, opts) => {
    if (!_G._originOK(path)) return;
    // The router keys on path+search: currentPath, the screen cache and
    // gofastr:navigate's detail.path, in this navigator and the envelope
    // module's. A link click and popstate arrive in that form; the
    // redirect leg hands over the server's target as sent, and its
    // #fragment made the page read as another one (an in-page #anchor
    // jump re-fetched it). Past the origin gate above, so a target on
    // another origin is refused as sent, never read as a local path.
    path = resolvePath(path);
    const d = _red(path + location.hash);
    if (d) {
      path = d.pathname + d.search;
      if (crossesDocBoundary(path)) { location.replace(path + d.hash); return; }
      opts = Object.assign({ from: currentPath }, opts);
      _pushPub(path + d.hash, { replace: true });
    }
    if (crossesDocBoundary(path)) { location.assign(path); return; }
    // The opt-in hand-off: a document holding an outlet, area, or loading template
    // hands its navigations to the envelope module. Warm, the
    // delegation above runs them; cold, the load starts now and the
    // module's navigator takes this one when it lands (the click has
    // already pushed the URL, hash included — the module reads the
    // served page off the performance navigation entry for its boot
    // capture, so a from naming a destination that never painted is
    // corrected module-side). A module that fails to load falls back
    // to a whole-document load of the destination.
    const G0 = window.__gofastr;
    const N = G0._navHooks.envelope?.nav;
    // The page still shown (_navBase) and the busy root are marked here,
    // before either navigator runs: the cold envelope load queues behind
    // the idle activelink module, which then read no _navBase, swept the
    // pushed destination, and kept that mark when the load failed and
    // the URL rolled back. Only a live navigation clears them (its
    // finally), and a navigation that joins a pending one leaves them to
    // it. The CSS hook can show a progress strip via
    // [aria-busy="true"] on documentElement, and assistive tech hears the
    // fetch is in flight.
    if (G0._navBase === null) G0._navBase = opts?.from || currentPath;
    doc.setHtmlAttr('aria-busy', 'true');
    if (N || document.querySelector('[data-cui-outlet],[data-cui-area],template[data-cui-loading]')) {
      // The pointer modality core recorded for THIS navigation rides
      // the opts: the module demand-loads beside the FIRST fetch,
      // after the click, so a listener of its own would miss that
      // click and paint the ring on the first mouse navigation.
      opts = Object.assign({ ring: _navRing }, opts);
      if (_navRing === null) _navRing = void 0;
      if (N) return N(path, opts);
      // loadModule resolves only when the module registered its hooks,
      // so nav is there on the success arm. The load is this
      // navigation's: it takes an epoch now, so a newer one (a second
      // click while the module loads) or a leave guard that declined
      // one and rolled the URL back drops it when the module lands.
      // Ran anyway, it swapped the destination in under the page kept.
      // The router moves to the destination now, as the plain navigator
      // does at its entry, the page left riding the opts: a popstate
      // during the load compared against the page before, so Back then
      // Forward to the pending page took the same-page branch and the
      // Back's load landed under the Forward's URL.
      // The module navigates to currentPath when it lands, not path: a
      // Back that only changed a stateful param meanwhile moved the
      // router to its entry without a new epoch, and loading path then
      // took the router back to the pending entry under the URL shown.
      opts = Object.assign({ from: currentPath }, opts);
      currentPath = path;
      const e = ++G0._navEpoch;
      return G0.loadModule('envelope').then(() => _navLive(e) && G0._navHooks.envelope.nav(currentPath, opts),
        () => _navLive(e) && _plainLoadPage(currentPath, Object.assign({ bypassCache: true, forceFull: true }, opts)));
    }
    return _plainLoadPage(path, opts);
  };
  const _plainLoadPage = async (path, { bypassCache = false, forceFull = false, from, restore } = {}) => {
    const G = window.__gofastr;
    // Single gate for every branch below: the SPA navigator's target
    // comes from an href / a data-cui-* attribute / a server header,
    // and a cross-origin one must never be fetched with the page's
    // credentials and swapped into the DOM. A javascript: or data: URL
    // resolves to a null origin, so this subsumes the scheme check too.
    if (!G._originOK(path)) return;
    // Document-boundary backstop: the click hijack, navigate(), and
    // popstate gate this BEFORE any history write; this arm covers the
    // X-Gofastr-Location redirect leg and any future caller.
    if (crossesDocBoundary(path)) { location.assign(path); return; }
    // Dedup in-flight nav (10 clicks → 1 fetch), but only while the
    // pending one is the live navigation: on A→B→A the pending A holds
    // a stale epoch, and returning here left B live, committing under
    // the URL /a. A replay (cache or prefetch) drops its entry, so a
    // forced fetch never joins the copy the force exists to replace.
    if (_pendingNav.get(path) === G._navEpoch) return;
    const myEpoch = ++G._navEpoch;
    _pendingNav.set(path, myEpoch);
    // The transition module's direction seam (its twin sits in the
    // module navigator's entry): binds the recorded direction and
    // pick-edge rule to THIS navigation's epoch before any await.
    G._navHooks.transition?.take(myEpoch);
    const prevPath = from || currentPath;
    currentPath = path;
    // Consume the popstate's restore target NOW, into this navigation,
    // left in module state, a superseded back/forward's position leaked
    // into whichever navigation ran finishNav next.
    const ps = restore;

    try {
      const layouts = routeEntry(path)?.layouts || [];
      // bypassCache: post-mutation navigation (data-cui-rpc-navigate,
      // navigate({force:true})) must show fresh server state, never the
      // cached copy captured before the mutation.
      const cached = bypassCache || forceFull ? null : screenCache.get(path);
      // A cached entry is replayable iff the layer it renders below is
      // live in the DOM right now ('' = both pages are layout-less).
      if (cached) {
        // Reading promotes the entry to most-recently-used (LRU).
        screenCache.delete(path);
        screenCache.set(path, cached);
        let { html, layer } = cached;
        // An entry keyed above this move's deepest shared layer (the boot
        // entry sits at <main>'s slot) replays only that layer's cell, with
        // the entry's page head and seed: replayed whole, it rebuilt the
        // kept layer's DOM. The envelope module re-captures on leave.
        const sd = sharedDepth(layouts), deep = sd && domChainKeys()[sd - 1];
        if (deep && layer !== deep) {
          const t = document.createElement('template');
          t.innerHTML = _html(html);
          const cell = t.content.querySelector(`[data-cui-layout-slot="${CSS.escape(deep)}"]`);
          if (cell) {
            html = [...t.content.children].filter((e) => e.matches('template[data-cui-page-head],#gofastr-signals-partial')).map((e) => e.outerHTML).join('') + cell.innerHTML;
            layer = deep;
          }
        }
        const slot = layer
          ? findSlot(layer)
          : ((layouts.length === 0 && domChainKeys().length === 0) ? mainEl() : null);
        if (slot) {
          _pendingNav.delete(path);
          await _swapCommit(myEpoch, prevPath, path, () => {
            finishNav(path, prevPath, true, swapAtSlot(slot, html), ps);
          }, cached, html, cached.title);
          return;
        }
      }

      // Prefetched entry (preload module): same shape as a fetched
      // partial, swap it in when its layer is live, exactly like the
      // screen cache but single-use and TTL-bounded. Post-mutation navs
      // (bypassCache) skip it: it was fetched before the mutation.
      if (!(cached || bypassCache || forceFull) && G._takePrefetched) {
        const pf = G._takePrefetched(path);
        if (pf) {
          // A layout-less entry swaps into <main> only when the live DOM
          // is layout-less too, as for the screen cache above.
          const slot = pf.layer ? findSlot(pf.layer) : ((layouts.length === 0 && domChainKeys().length === 0) ? mainEl() : null);
          if (slot) {
            _pendingNav.delete(path);
            await _swapCommit(myEpoch, prevPath, path, () => {
              cacheScreen(path, pf.html, pf.title, pf.layer);
              finishNav(path, prevPath, false, swapAtSlot(slot, pf.html), ps, true);
            }, pf, pf.html, pf.title);
            return;
          }
        }
      }

      // Cross-chain nav (no shared root): fetch the FULL page (no
      // navigate header → the server returns the whole document) and
      // replace the shell. Taken when EITHER side has a chain the other
      // doesn't share, including a chained page leaving for a
      // layout-less one, where a partial swap would keep the old chrome
      // around the new content. forceFull is the deploy-skew recovery
      // path, the server echoed a swap boundary this DOM doesn't have;
      // it wins on its own, chains or not: gated behind "either side has
      // a chain" it re-entered the partial branch for a layout-less
      // destination and the same missing boundary looped the fetch.
      if (forceFull || ((layouts.length > 0 || domChainKeys().length > 0) && sharedDepth(layouts) === 0)) {
        const fr = await _fetch(path);
      if (!_navLive(myEpoch)) return;
        G._inval(fr);
        const pdoc = parseDoc(await fr.text());
      if (!_navLive(myEpoch)) return;
        // The path keeps the search string: the cache key and the URL
        // bar must carry a redirect-added query (e.g. ?next=/admin).
        const to = _followed(fr, path);
        if (to === null) return;
        // After the redirect: a Document answer is bodiless.
        htmlOnly(fr);
        const dest = to || path;
        if (to) { _pushPub(dest, { replace: true }); currentPath = dest; }
        const t = pdoc.querySelector('title')?.textContent || document.title;
        // The full fetch re-renders chrome under the CURRENT session,
        // if the server re-minted (restart/rotation/expiry), the fresh
        // head carries the new stream id. Copy it onto the live meta so
        // the SSE reconnect loop recovers here too, not only on the
        // partial branch's X-Gofastr-Session path.
        G._viewer(fr, pdoc);
        const nm = pdoc.querySelector('main');
        await _swapCommit(myEpoch, prevPath, dest, () => {
          const sourceRoot = shellEl(pdoc) || nm;
          // The carrier rides <main>, so the cache entry below (and the
          // whole-main fallback) keeps the page's language and words.
          (nm || sourceRoot)?.insertAdjacentHTML("afterbegin", _html(docCarrier(pdoc) + docSeed(pdoc)));
          const el = swapShell(sourceRoot);
          if (!el) {
            // No live shell to replace (layout-less origin), fall back to
            // a whole-main swap; chain markers arrive with the content.
            const m = mainEl();
            if (m) swapAtSlot(m, nm ? nm.innerHTML : '');
          }
          // An error page is shown, never replayed.
          if (fr.ok) cacheScreen(dest, nm ? nm.innerHTML : '', t, nm ? (nm.getAttribute('data-cui-layout-slot') || '') : '');
          finishNav(dest, prevPath, false, el || mainEl(), ps);
        }, null, pdoc, t);
        return;
      }

      // Partial fetch. X-Gofastr-From names the origin route so the
      // server renders only the layers the two routes do NOT share and
      // echoes the swap boundary in X-Gofastr-Swap. X-Gofastr-Markup is
      // the kernel's _markup, spelled as a literal here (it costs fewer
      // gzip bytes than the property read; TestKernelMarkupMatchesGo
      // holds both spellings to runtime.MarkupVersion).
      const hdrs = Object.assign({ 'X-Gofastr-Navigate': '1', 'X-Gofastr-Markup': '2' }, G._styleHdr());
      const fromPath = (prevPath || '').split('?')[0];
      if (fromPath && routeEntry(fromPath)) hdrs['X-Gofastr-From'] = fromPath;
      const resp = await _fetch(path, { headers: hdrs });
      if (!_navLive(myEpoch)) return;
      // Apply a session rollover BEFORE the ok-check: the server re-mints
      // (and names the fresh stream id) on 404 / policy-block partials
      // too, and the browser has already stored the new cookie, if we
      // threw first, the meta would keep the dead id and never recover
      // (the next OK nav presents the now-valid cookie, so no header).
      G._viewer(resp);
      const notOk = !resp.ok;

      // Evict server-named stale screens BEFORE chasing a redirect, so
      // a "mutated + redirected" response drops entries first and the
      // redirect target is then fetched/cached fresh.
      G._inval(resp);

      // X-Gofastr-Location signals "server policy redirected this
      // partial, go nav to the new URL instead of trying to swap
      // the empty body in place." Set by uihost on a Redirect policy
      // outcome. The fetch above won't see a 303 (we deliberately use
      // 200 + header to survive redirect:'follow').
      // (Session rollover already applied above, before the ok-check.)
      // A followed 3xx takes the same leg as the header.
      const followed = _followed(resp, path);
      if (followed === null) return;
      const redirectTo = resp.headers.get('X-Gofastr-Location') || followed;
      if (redirectTo) {
        _pendingNav.delete(path);
        if (_docRedirect(redirectTo)) return;
        // pushState was already called by the click handler with the
        // requested path; replace it with the redirect destination so
        // the URL bar matches what we're about to load.
        _pushPub(redirectTo, { replace: true });
        currentPath = redirectTo;
        doc.removeHtmlAttr('aria-busy');
        // Keep bypassCache across the redirect: a post-mutation nav
        // must not serve the redirect target from the screen cache,
        // and keep the ORIGINAL origin so the redirect leg's subtree
        // partial renders against where the user actually came from.
        // The target may carry a #fragment (the URL keeps it): loadPage
        // reads its path, and refuses one on another origin as sent.
        return loadPage(redirectTo, { bypassCache, from: prevPath, restore: ps });
      }

      // After the redirect legs: their 200s carry no body.
      htmlOnly(resp);
      const rawHtml = await resp.text();
      if (!_navLive(myEpoch)) return;
      const html = G._adoptPartialCSS(resp, rawHtml, !!hdrs['X-Gofastr-Styles']);

      // Compute title BEFORE swapping content so document.title is
      // already correct when AT or extensions observe the new state.
      const partial = resp.headers.get('X-Gofastr-Partial') === 'true';
      let title, body;
      let swapKey = (partial && resp.headers.get('X-Gofastr-Swap')) || '';
      // uihost percent-encodes a key holding non-ASCII or %, since fetch
      // reads header bytes as Latin-1; a key an older server sent raw
      // stays as it came.
      try { swapKey = decodeURIComponent(swapKey); } catch (_) {}
      if (partial) {
        title = G._title(resp);
        body = html;
      } else {
        const pdoc = parseDoc(html);
        const nm = pdoc.querySelector('main');
        title = pdoc.querySelector('title')?.textContent || document.title;
        body = docCarrier(pdoc) + docSeed(pdoc) + (nm?.innerHTML ?? '');
        swapKey = nm?.getAttribute('data-cui-layout-slot') || '';
      }
      // The swap boundary must be live in the DOM; a miss means the
      // manifest and server disagree (deploy skew), recover with a
      // full-page load of the destination rather than a wrong-cell swap.
      const slot = swapKey ? findSlot(swapKey) : ((layouts.length === 0) ? mainEl() : null);
      if (!slot) {
        _pendingNav.delete(path);
        return loadPage(path, { bypassCache: true, forceFull: true, from: prevPath, restore: ps });
      }
      await _swapCommit(myEpoch, prevPath, path, () => {
        const root = swapAtSlot(slot, body);
        if (!notOk) cacheScreen(path, body, title, swapKey);
        finishNav(path, prevPath, false, root, ps);
      }, resp, body, title);
    } catch (err) {
      if (!_navLive(myEpoch)) return;
      G._cancelPanel?.();
      // CLAUDE.md hard rule 4, no location.href fallback. Surface a
      // toast and stay on the current page; URL has already been
      // pushState'd by the click handler so revert it, to the page the
      // DOM still shows: prevPath names a superseded navigation's
      // destination when this one started while that one loaded.
      console.warn('[gofastr] Nav failed:', err);
      _showNavToast(err && /^HTTP \d+$/.test(err.message)
        ? say('runtime.load_failed_status', 'Could not load this page ({{status}})', { path, status: err.message })
        : say('runtime.load_failed', 'Could not load this page: check your connection', { path }));
      const base = G._navBase;
      _pushPub(base || location.pathname, { replace: true });
      currentPath = base;
    } finally {
      // A stale navigation leaves a newer one's dedup entry alone.
      if (_pendingNav.get(path) === myEpoch) _pendingNav.delete(path);
      // Only the latest nav owns the aria-busy flag and the base; a
      // superseded nav that bailed early must leave both for the
      // in-flight one.
      if (_navLive(myEpoch)) {
        G._navBase = null;
        doc.removeHtmlAttr('aria-busy');
      }
    }
  };

  // Announce the new page title via aria-live region so assistive
  // technology hears the route change (document.title mutations alone
  // aren't reported on most screen readers).
  let _announceTimer = 0;
  const announceRoute = (title) => {
    const r = document.getElementById('cui-route-announce');
    if (!r || !title) return;
    // Cancel any in-flight timer from a previous nav so rapid A→B→C
    // navs don't race and leave the live region on the wrong title.
    clearTimeout(_announceTimer);
    _announceTimer = 0;
    // If the region already holds this title, do nothing, clearing
    // and re-setting would open a 50ms empty-textContent window for
    // a same-title repeat with no upside (AT already announced it).
    if (r.textContent === title) return;
    // Touch the textContent twice (clear, then set) so AT re-announces
    // when the title actually changes, defensive; cheap.
    r.textContent = '';
    _announceTimer = setTimeout(() => {
      r.textContent = title;
      _announceTimer = 0;
    }, 50);
  };

  // mergeSeedFromDOM applies a partial (SPA-nav) signal seed embedded in
  // freshly-swapped content (#gofastr-signals-partial). Page-scoped names
  // (data.p) are applied unconditionally, the destination page's fresh
  // state. Globals (data.g) are seeded only when first seen, so a value
  // the user already mutated (cart count) survives navigation.
  const mergeSeedFromDOM = (root) => {
    if (!root || !root.querySelector) return;
    // The feeds the swap brought mark their slots before any value lands.
    _G._fedScan();
    const el = root.querySelector('#gofastr-signals-partial');
    if (!el) return paintGlobals(root);
    const data = _json(el.textContent);
    el.remove();
    if (!data) return;
    const G = window.__gofastr;
    const store = G._signals;
    if (!store) return;
    const page = data.p || {};
    // P7-C atomic merge: every CHANGED value installs silently first,
    // then notifies once — a computed over two page signals observes
    // one page's state on every evaluation, never a mid-merge mix.
    const changed = [];
    // own(), never a truthy store[k]: a key like valueOf names an
    // Object.prototype member, not a signal.
    for (const k in page) {
      if (!own(page, k) || isReservedSignalKey(k)) continue;
      const v = page[k];
      if (own(store, k) && store[k].value === v) continue;
      if (own(store, k)) store[k].value = v;
      else store[k] = { value: v, listeners: [] };
      changed.push([k, v]);
    }
    for (const [k, v] of changed) G.setSignal(k, v);
    const glob = data.g || {};
    for (const k in glob) {
      if (!own(glob, k) || isReservedSignalKey(k)) continue;
      if (!own(store, k)) store[k] = { value: glob[k], listeners: [] };
      store[k].global = true;
    }
    paintGlobals(root);
  };
  // A global's slot is marked global (the boot seed's keys
  // #gofastr-signals-page leaves out, all of them when the host omits
  // it, and each seed's g). A swap keeps a global the reader changed (a
  // cart count), but its markup shows the server's value: paintGlobals
  // renders the stored one into root.
  const paintGlobals = (root) => {
    const store = _G._signals;
    root.querySelectorAll('[data-cui-signal]').forEach((node) => {
      const name = node.getAttribute('data-cui-signal');
      const slot = own(store, name) && store[name];
      if (slot?.global) _G._renderSignal(node, slot, slot.value);
    });
  };
  _G._paintGlobals = paintGlobals;
  // The intercept module's pane swap applies its answer's seed too.
  _G._mergeSeed = mergeSeedFromDOM;

  // Link clicks: cross-page navigation (/a → /b) is intercepted and
  // handled client-side via partial fetch + cache. No hard refresh.
  // This is the Angular-router-style behavior described in
  // framework/docs/content/runtime-contract.md. In-page state
  // changes are NOT routes, they go through data-cui-rpc on islands
  // and never hit this handler.
  //
  // Cmd/Ctrl/Shift/Alt-click, target=_blank, external links, and
  // unknown routes fall through to default browser navigation.
  // Resolve an internal SPA-eligible anchor from an event target; shared by
  // click interception and envelope hover/focus prewarm so both follow the
  // exact same exclusions (downloads, RPC/widget triggers, non-_self targets,
  // unknown routes, and document-boundary crossings).
  const _navLink = (target) => {
    const a = _E('closest', target, 'a[href]');
    const h = a && a.getAttribute('href');
    if (!h || /^(http|\/\/|#|mailto:|tel:)/.test(h)) return null;
    if (a.matches('[download],[data-cui-rpc],[data-cui-open],[data-cui-nav="off"]')) return null;
    if (a.target && String(a.target).toLowerCase() !== '_self') return null;
    const p = resolvePath(h), d = _red(p);
    return routeEntry(d ? d.pathname : p) ? a : null;
  };

  document.addEventListener('click', (e) => {
    // A page listener that ran first (on the anchor or an ancestor)
    // and prevented the click owns it, as it would without the router.
    // The signal delegate's own prevent (_cuiSig) is not one of those.
    if (e.defaultPrevented && !e._cuiSig) return;
    if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const anchor = _navLink(e.target);
    if (!anchor) return;
    const href = anchor.getAttribute('href');
    // Preserve the #fragment: resolvePath strips it (path-only is what
    // route matching + cache keys want), but the URL bar and the
    // post-nav scroll target need it. loadPage reads location.hash, so
    // pushState must carry the fragment.
    let navHash = '';
    try { navHash = new URL(href, location.href).hash; } catch (_) { /* malformed href */ }
    let fullPath = resolvePath(href);
    const d = _red(fullPath + navHash);
    if (d) fullPath = d.pathname + d.search, navHash = d.hash;
    if (crossesDocBoundary(fullPath)) { if (d) e.preventDefault(), location.assign(fullPath + navHash); return; }
    if (fullPath === currentPath) {
      // Already there (or on the way: a repeat click while the page
      // loads). A fragment is the browser's own in-page jump; anything
      // else no-ops, the browser would reload the whole document.
      if (!navHash || d) { e._cuiNav = 1; e.preventDefault(); }
      if (navHash && d) { _pushPub(fullPath + navHash); scrollToHash(); }
      return;
    }
    // Suppress the browser default up front: with or without a
    // cancellation below, an intercepted click never becomes a hard
    // page load.
    e._cuiNav = 1;
    e.preventDefault();
    // gofastr:beforenavigate: cancellable hook fired on the anchor
    // (bubbles, cancelable) only for clicks the router is about to
    // intercept, after every fall-through check above. A listener that
    // calls preventDefault() claims the click: the router stands down
    // entirely (no pushState, no partial fetch, no intercept overlay)
    // and userland owns the URL and the scroll from that point.
    if (!anchor.dispatchEvent(new CustomEvent('gofastr:beforenavigate', {
      bubbles: true, cancelable: true,
      detail: { href, path: fullPath, hash: navHash, anchor },
    }))) return;
    // detail > 0 is a real pointer click; Enter/Space on a focused
    // link synthesize a click with detail 0 (keyboard: keep the ring).
    _navRing = e.detail < 1;
    // The departure itself waits on the navigation guards (kernel
    // _navAsk): it runs now, or after an asynchronous allow, or never.
    _G._navAsk({ to: fullPath + navHash, anchor }, () => {
      // An intercepting route presents as an overlay when reached from
      // its declared origin. The module owns the URL and the fetch in
      // that case; returning true means it took the navigation.
      if (_G._intercept?.(fullPath, navHash, anchor)) return;
      // Capture the origin BEFORE _pushURL syncs currentPath to the
      // destination, loadPage's X-Gofastr-From must name where the
      // user came from.
      const origin = currentPath;
      _pushPub(fullPath + navHash);
      loadPage(fullPath, { from: origin });
    });
  });

  // Stateful query params describe in-page state (open panes, widget
  // deep links). A history move whose ONLY search diff is stateful must
  // not refetch the screen, refetching discarded the client-mounted
  // widget, which is why Forward across a deep link never worked. The
  // set is built at popstate time from what the page actually declares:
  // the widget catalog's deepLinkKey/deepLinkParams plus every
  // [data-hui-pane-deeplink] attribute in the DOM. Everything else
  // (search, filters, ?p=) is screen identity and refetches as before.
  const _statefulParams = () => {
    const set = new Set();
    const cat = window.__gofastr._widgetCatalog || {};
    for (const name in cat) {
      const cfg = cat[name] && cat[name].cfg;
      if (!cfg) continue;
      if (cfg.deepLinkKey) set.add(cfg.deepLinkKey);
      for (const p of cfg.deepLinkParams || []) set.add(p);
    }
    // headless.PaneHost declares data-hui-pane-deeplink.
    for (const el of document.querySelectorAll('[data-hui-pane-deeplink]')) {
      const p = el.getAttribute('data-hui-pane-deeplink');
      if (p) set.add(p);
    }
    return set;
  };
  const _onlyStatefulDiff = (a, b) => {
    const ap = a.split('?'), bp = b.split('?');
    if (ap[0] !== bp[0]) return false;
    const as = new URLSearchParams(ap[1] || ''), bs = new URLSearchParams(bp[1] || '');
    const keys = new Set([...as.keys(), ...bs.keys()]);
    const stateful = _statefulParams();
    for (const k of keys) {
      // Every value counts, in order: ?tag=a&tag=b is not ?tag=a&tag=c,
      // and an empty ?tag= is not an absent tag.
      const av = as.getAll(k), bv = bs.getAll(k);
      if (av.length === bv.length && av.every((v, i) => v === bv[i])) continue;
      if (!stateful.has(k)) return false;
    }
    return true;
  };

  // popstate: a URL change via back/forward triggers a screen-partial
  // re-fetch (cache makes it instant), unless the diff is purely
  // stateful, in which case the deep-link sync below replays the state
  // with zero fetches. Reads history.state, never the event's: the
  // intercept module's synthetic PopStateEvent carries none.
  window.addEventListener('popstate', () => {
    // An open intercept stack owns history moves within its layers: the
    // module closes or refetches panes itself and re-pushes an entry a
    // leave guard declined, and the stack's URLs never moved the
    // router's currentPath, so the diff below would misread them. The
    // module loads only when a route declares an intercept; without it
    // this is one absent-property read. The navigation-guard module,
    // once loaded, answers first and calls the intercept hook itself
    // for the moves it lets through: the history has already moved, so
    // it undoes a move its guards have not allowed yet.
    if ((window.__gofastr._navPop || window.__gofastr._interceptPopstate)?.()) return;
    // With manual scrollRestoration the viewport still holds the LEAVING
    // page's position when popstate fires, record it under the old id
    // before switching, so the entry we just left can always restore
    // even if its event-driven capture lagged.
    const left = _held || _entryId;
    _scrollStore[left] = _pos();
    _adopt();
    const path = location.pathname + location.search;
    if (path === currentPath) {
      // Same page, another entry (Back across an in-page #anchor jump):
      // manual restoration left the viewport where it was, so put back
      // the position the entry recorded. A fresh fragment entry (the
      // browser's own jump fires popstate too) has none: the browser
      // scrolls it. The entry's keyed containers (a rail) go back too.
      // The keyed containers and the window go back at once, so a
      // second Back or Forward before late sheets land records this
      // entry's rail and scroll, not the one it left; the settle pass
      // runs only while the entry is still the one shown.
      // A navigation to this page still loading (_held: the page left
      // still shows) is not this entry's page yet: the outgoing page
      // keeps its scroll, and the commit restores this entry.
      const p = !_held && _scrollStore[_entryId], id = _entryId;
      if (p) _putScroll(p), _settleScroll(() => id === _entryId && _putScroll(p));
    } else if (currentPath !== '') {
      // A stateful-only move keeps _held, as the same-page branch does:
      // a cross-page swap still pending shows the page left, and its
      // scroll must not land in this entry's record.
      if (_onlyStatefulDiff(currentPath, path)) {
        currentPath = path;
      } else if (crossesDocBoundary(path)) {
        // Reachable only through deploy skew or history written around
        // the router (a crossing click loads a new document, so one
        // document never holds both sides). Load the destination
        // rather than lend this document's capabilities to it.
        location.replace(path);
      } else {
        // The restore target rides the opts: the delegated (module)
        // navigator receives it the same way the plain one does, and
        // reads it at commit. The page left stays the one shown until
        // this swap commits.
        _held = left;
        loadPage(path, { restore: () => _scrollStore[_entryId] });
      }
    }
    // Widget deep links ride the same event: a query-only change means
    // a modal/drawer should open or close. Deferred a tick so it runs
    // after any screen swap loadPage just started.
    setTimeout(() => window.__gofastr._syncDeepLinks?.(), 0);
  });

  // nav namespace member. navigate() is the choke point for all programmatic
  // SPA navigation (scheme guard -> pushState -> loadPage). _originOK is read
  // via `this`, so it resolves at call time regardless of composition order.
  Object.assign(window.__gofastr, {
    /** Register routes dynamically */
    registerRoutes,

    _routeSeg,
    _routeMatch,
    _settleScroll,
    // The fragment scroll and the keyed-container restore, shared with
    // the envelope navigator.
    _scrollToHash: scrollToHash,
    _restoreKeyed,
    // --- Router API ---

    // The supersede rule, one decision, shared with the demand
    // modules (src/envelope.js, loading.js, parts.js read it).
    _navLive,

    /** Programmatically navigate to a path. force re-fetches even when
        the path is the current page and bypasses the screen cache,
        use it after a mutation so the destination reflects new state. */
    navigate(path, { replace = false, force = false } = {}) {
      // Security: reject attacker-controllable schemes BEFORE
      // touching the URL bar. Server-rendered data-cui-push-state
      // attributes (e.g. on a combobox option) and signal-bound
      // hrefs are the trust boundary; navigate() is the choke point
      // for all programmatic SPA navigation, so the guard lives
      // here. Reuses the same gate as the signal-bound anchors etc.
      if (!this._originOK(path)) return;
      // Resolved once, against the document base like the history write
      // below. to is what the router keys on (currentPath, the screen
      // cache, gofastr:navigate's detail.path): path+search, as on a
      // link click. The raw string went to loadPage before, so "?p=2"
      // was one cache key on every page and a "#fragment" made the page
      // read as another one; the fragment rides the URL only.
      let u = new URL(path, document.baseURI);
      const d = _red(u.pathname + u.search + u.hash);
      if (d) u = d, path = d.pathname + d.search + d.hash;
      const to = u.pathname + u.search;
      const same = u.href === location.href;
      if (same && !force) return;
      replace ||= same;
      this._navAsk({ to: path, replace }, () => {
        // Document boundary: load a real document instead of swapping.
        // assign/replace keep the push/replace shape the caller asked
        // for.
        if (crossesDocBoundary(to)) {
          if (replace) { try { location.replace(path); } catch (_) {} }
          else location.assign(path);
          return;
        }
        const origin = currentPath;
        _navRing = void 0; // programmatic: the browser's heuristic decides
        _pushPub(path, { replace });
        loadPage(to, { bypassCache: force, from: origin });
      });
    },

    // The history-write choke point, exported for the modules that
    // record in-page state in the URL (rpc push-state, widget + pane
    // deep links, intercept). Writing history around it leaves
    // currentPath stale and breaks scroll restoration.
    _pushURL,
    // The tag for an entry a module writes around the choke point (the
    // intercept stack's raw entries, keeping currentPath on the page
    // under it): _entryTag(1) for a push, (0) for a replace keeping the
    // entry.
    _entryTag,

    /** Replace the current entry's URL without loading anything: the
        page, its scroll position, the entry's identity and every tag on
        it stay, and the router's current path follows. true once
        written. Same-origin URLs under the app's base, in this document
        (same locale, same document scripts), only: false, and nothing
        written, for any other, or when the browser refuses the write
        (the navigation-guard module also refuses one while a guarded
        Back or Forward is unresolved). */
    replaceURL(url) {
      const p = resolvePath(url);
      return this._sameOrigin(url) && p.startsWith(_locBase() + '/') && !crossesDocBoundary(p) && !_pushPub(url, { replace: true });
    },

    /** Drop cached screens so the next visit re-fetches. Selectors:
        "/orders" drops that pathname AND every cached query variant;
        "/orders?page=2" drops exactly that entry; "*" clears all.
        Root-relative paths only, anything else is ignored. Never
        touches the live DOM; pair with refresh()/navigate(force) when
        the current screen must re-render too. */
    invalidate(...sels) {
      // Prefetched entries go stale by the same selectors; the preload
      // module registers the hook only when loaded.
      this._invalPreload?.(sels);
      for (const s of sels) {
        if (s === '*') { screenCache.clear(); return; }
        if (!s || s[0] !== '/') continue;
        // A selector with "?" is exact; a queryless one evicts the
        // pathname and all its query variants (a stale list is stale on
        // every page/filter of it). Cache keys keep the locale prefix;
        // selectors never carry one.
        for (const k of screenCache.keys()) {
          const u = _unlocalize(k);
          if (s.includes('?') ? u === s : u === s || u.startsWith(s + '?')) screenCache.delete(k);
        }
      }
    },

    // Whether this cache holds k. The served page leaves it before any
    // swap only through an invalidation (a write on it answered): the
    // envelope module, loading later, then keeps its live DOM uncached.
    _cached: (k) => screenCache.has(k),

    /** Re-fetch and re-render the current screen from the server,
        bypassing the cache. Goes straight to loadPage, history is not
        touched, so a #fragment on the URL survives. */
    refresh() { _navRing = document.querySelector(':focus') && void 0; loadPage(currentPath, { bypassCache: true }); },

    // _viewer takes the stream's address from d, a whole page just
    // fetched, or the session and the viewer's tab tag from what the
    // partial answer r names. Either one changed is an identity change:
    // one identity's pages must never replay for another.
    _viewer(r, d) {
      const h = (k) => r.headers.get('X-Gofastr-' + k), m = sseMeta();
      const u = d ? sseMeta(d)?.content : m?.content.replace(_who, (a, k) => h(k) === null ? a : k + '=' + h(k));
      if (m && u ? u.match(_who) + '' != m.content.match(_who) : h('Session')) this.invalidate('*');
      if (m && u) m.content = u;
    },

    // X-Gofastr-Invalidate consumer, takes the whole Response (keeps
    // the header literal in one module; the callers in rpc/widgets/
    // intercept stay a few bytes). The value is a JSON string array of
    // selectors, applied on 2xx by nav/RPC/widget/intercept fetches.
    // A malformed value is a producer bug (ui.InvalidateScreens always
    // emits a valid array) and must never break the response that
    // carried it, ignore it. The Array.isArray gate matters: spreading
    // a parsed bare string would evict per-character.
    _inval(r) {
      try {
        const a = JSON.parse(r.headers.get('X-Gofastr-Invalidate'));
        if (Array.isArray(a)) this.invalidate(...a);
      } catch (_) {}
    },

    _styleHdr() {
      const ok = typeof CSSStyleSheet === 'function' && 'adoptedStyleSheets' in document &&
        typeof CSSStyleSheet.prototype.replaceSync === 'function';
      const cat = ok && window.__gofastr_catalog;
      if (!cat) return {};
      const s = [...this._pendingLinks].filter((n) => own(cat, n)).join(',');
      return s.length > 4096 ? {} : { 'X-Gofastr-Styles': s || '-' };
    },
    _adoptPartialCSS(r, t, opt) {
      const h = opt && r.headers.get('X-Gofastr-Partial') === 'true' && this._sameOrigin(r.url) && r.headers.get('X-Gofastr-CSS');
      const m = h && /^(\d+);\s*names=([A-Za-z0-9_.:,-]+)$/.exec(h), len = m ? +m[1] : 0;
      if (!len || len > t.length) return t;
      try {
        const s = new CSSStyleSheet();
        s.replaceSync(t.slice(0, len));
        document.adoptedStyleSheets = [...document.adoptedStyleSheets, s];
        for (const n of m[2].split(',')) if (n) this._pendingLinks.add(n);
      } catch (_) {}
      return t.slice(len);
    },
    _loadBundleCSS(names) {
      const cat = window.__gofastr_catalog, b = [];
      let q = '';
      if (!cat || document.__fuiStaticDispatch || !document.getElementById('cui-app-css')) {
        for (const n of names) this.loadComponentCSS(n);
        return;
      }
      for (const n of names) {
        const p = own(cat, n) && cat[n].stylePath;
        if (p && p.startsWith('/__gofastr/comp/')) {
          if (!q) { const m = /[?&](t=[^&]+)/.exec(p); if (m) q = '&' + m[1]; }
          b.push(n);
        } else this.loadComponentCSS(n);
      }
      if (b.length < 2) { for (const n of b) this.loadComponentCSS(n); return; }
      b.sort();
      const l = document.createElement('link');
      l.rel = 'stylesheet';
      l.href = '/__gofastr/comp-bundle.css?names=' + b.join(',') + '&strict=1' + q;
      l.setAttribute('data-cui-bundle', b.join(','));
      for (const n of b) this._pendingLinks.add(n), this._sheetLinks.set(n, l);
      l.onerror = () => {
        if (!l.parentNode) return;
        l.remove();
        for (const n of b) {
          if (this._sheetLinks.get(n) === l) this._sheetLinks.delete(n);
          this._pendingLinks.delete(n);
          this.loadComponentCSS(n);
        }
      };
      l.onload = () => { if (!l.sheet) l.onerror(); };
      this._insertSheet(l);
    },
  });

  const _warmEnv = (e) => {
    if (!_G._navHooks.envelope && document.querySelector('[data-cui-outlet],[data-cui-area],template[data-cui-loading]') && _navLink(e.target)) {
      _G.loadModule('envelope').catch(() => {});
    }
  };
  document.addEventListener('pointerover', _warmEnv, { capture: true, passive: true });
  document.addEventListener('focusin', _warmEnv, { capture: true });
