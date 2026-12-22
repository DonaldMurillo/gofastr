// The livereload client (framework/dev/livereload.go), served only in dev.
// A new build id on the stream means the app restarted. The client then
// swaps the difference between what the old and the new build render for
// this address into the live page, so typed text, focus, scroll and open
// dialogs stay. Anything it cannot prove safe is a full reload, and the
// console says why. framework/docs/content/dev-livereload.md has the rules.
const liveReload = (swapOn) => {
  if (window.__gofastrLiveReload) return;

  const NOTE = 'gofastr.dev.reload';
  const runtime = () => window.__gofastr;
  const here = () => location.pathname + location.search;

  const note = () => { try { return JSON.parse(sessionStorage.getItem(NOTE)) || {}; } catch (_) { return {}; } };
  const writeNote = (v) => { try { sessionStorage.setItem(NOTE, JSON.stringify(v)); } catch (_) {} };

  // reload runs once per build: two servers behind one address, or a cache
  // that keeps answering with an old page, would otherwise reload forever.
  const reload = (build, why) => {
    if (note().build === build) return;
    writeNote({ build, why });
    location.reload();
  };
  const { build: reloadedFor, why: reason = '' } = note();
  if (reason) {
    console.info('[gofastr] reloaded the page: ' + reason);
    writeNote({ build: reloadedFor });
  }

  // full abandons a swap; its message is the reason the console prints.
  const full = (why) => { throw new Error(why); };

  const hasOwn = (o, k) => Object.prototype.hasOwnProperty.call(o || {}, k);
  const own = (o, k) => (hasOwn(o, k) ? o[k] : undefined);

  // ---- Reading a build's version of this page

  // shown is the build the page on screen came from, base what that build
  // renders for this address.
  let shown = performance.getEntriesByType('navigation')[0]?.serverTiming
    ?.find((t) => t.name === 'gofastr-build')?.description || null;
  let base = null;
  window.__gofastrLiveReload = { reason, get build() { return shown; }, get ready() { return !!base; } };

  const STYLE = /<style\b([^>]*)>([^]*?)<\/style\s*>/gi;
  const isManifest = (src) => src.split('?')[0].endsWith('/__gofastr/manifest.js');
  const srcOf = (s) => s.getAttribute('src') || '';
  const executable = (s) => !s.type || /javascript|module|importmap|speculationrules/i.test(s.type);

  // Gone: the app stopped answering in the middle of a swap, or gofastr dev
  // answers in its place. The next ready event starts another swap.
  class Gone extends Error {}
  const hostFetch = (u, i) => ((window.__gofastr && window.__gofastr.fetch) || fetch)(u, i);
  const request = (url, init) => hostFetch(url, init).catch(() => { throw new Gone(); });
  const ask = async (url, init) => {
    const r = await request(url, init);
    if (r.headers.has('X-Gofastr-Dev')) throw new Gone();
    return r;
  };
  const getText = async (url, cache) => {
    const r = await ask(url, { cache });
    if (!r.ok) full(new URL(url, location.href).pathname + ' answered ' + r.status);
    return r.text();
  };

  const readPage = async () => {
    const url = here();
    const r = await request(url, { headers: { Accept: 'text/html' }, cache: 'no-store' });
    const text = await r.text();
    const doc = runtime()._parseDoc(text);
    const phase = r.headers.get('X-Gofastr-Dev');
    if (phase) return { phase, doc };
    const page = {
      url, doc,
      ok: r.ok && !r.redirected && /^text\/html/i.test(r.headers.get('Content-Type') || ''),
      build: /(?:^|,)\s*gofastr-build;desc="([^"]*)"/.exec(r.headers.get('Server-Timing') || '')?.[1],
      scripts: [], data: new Map(), app: '', styles: '', manifest: '', catalog: {},
    };
    // _parseDoc drops the head's <style> elements, so they are read here.
    for (const [, attrs, css] of text.slice(0, Math.max(text.search(/<body\b/i), 0)).matchAll(STYLE)) {
      if (/\bid="cui-app-css"/.test(attrs)) page.app = css;
      else if (!/\bdata-cui-bundle=/.test(attrs)) page.styles += css;
    }
    for (const s of doc.scripts) {
      if (isManifest(srcOf(s))) page.manifest = srcOf(s);
      else if (executable(s)) page.scripts.push(srcOf(s) || s.textContent);
      else if (s.type !== 'application/ld+json') page.data.set(s.id ? '#' + s.id : s.type + ' ' + page.data.size, s.textContent);
    }
    if (page.ok && page.manifest) {
      const js = await getText(page.manifest);
      const line = /^window\.__gofastr_catalog=(.*);$/m.exec(js);
      page.wiring = js.replace(line?.[0], '');
      page.catalog = JSON.parse(line?.[1] || '{}');
    }
    return page;
  };

  const snapshot = async () => {
    if (!swapOn || !runtime()?._parseDoc) return;
    try {
      const page = await readPage();
      const adopted = adoptedNames(), sheet = await adoptedText(adopted);
      if (!page.ok || page.build !== shown || page.url !== here()) return;
      learnCounters(idsOf(page.doc), idsOf(document));
      base = { ...page, adopted, sheet };
    } catch (_) {}
  };

  // ---- Comparing markup

  // An id a render counts out (ui-code-block-54, tip-ann-1f) differs between
  // two renders of one build. families holds those ids without the count, and
  // mask hides the count so it is not read as an edit.
  const families = new Set();
  let counted = null;
  const shape = (s) => s.replace(/\d+/g, '#');
  const stem = (s) => s.replace(/-[0-9a-z]+$/, '-*');
  const idsOf = (doc) => new Set([...doc.querySelectorAll('[id]')].map((el) => el.id));
  const learnCounters = (rendered, onPage) => {
    const odd = [...onPage].filter((id) => !rendered.has(id));
    const odds = new Set([...odd.map(shape), ...odd.map(stem)]);
    for (const id of rendered) {
      if (onPage.has(id)) continue;
      const family = [shape(id), stem(id)].find((f) => f !== id && odds.has(f));
      if (family) families.add(family);
    }
    if (!families.size) return;
    const parts = [...families].map((f) => f.replace(/[^\w#*-]/g, '\\$&').replace(/#/g, '\\d+').replace('*', '[0-9a-z]+'));
    counted = new RegExp('(?<![\\w-])(?:' + parts.join('|') + ')(?![\\w-])', 'g');
  };
  const mask = (s) => (counted ? s.replace(counted, (id) => (families.has(shape(id)) ? shape(id) : stem(id))) : s);
  const alike = (x, y) => x === y || (x !== null && y !== null && mask(x) === mask(y));

  let prints = new WeakMap(), words = new WeakMap();
  const print = (n) => {
    let p = prints.get(n);
    if (p === undefined) prints.set(n, p = mask(n.nodeType === 1 ? n.outerHTML : n.data));
    return p;
  };

  const said = (n) => {
    let t = words.get(n);
    if (t === undefined) words.set(n, t = shape(n.textContent.trim()));
    return t;
  };

  const likeness = (x, y) => {
    if (x.nodeName !== y.nodeName) return 0;
    if (print(x) === print(y)) return x.nodeType === 1 || x.data.trim() ? 100 : 1;
    if (x.nodeType !== 1) return 1;
    if (x.id && y.id) return alike(x.id, y.id) ? 60 : 1;
    let n = 2;
    if (x.getAttribute('class') === y.getAttribute('class')) n += 8;
    else if ([...x.classList].some((c) => y.classList.contains(c))) n += 5;
    for (const a of ['name', 'href', 'for', 'data-cui-comp']) {
      if (x.hasAttribute(a) && x.getAttribute(a) === y.getAttribute(a)) n += 10;
    }
    if (said(x) && said(x) === said(y)) n += 20;
    return n;
  };

  // align pairs two child lists in order, keeping the most alike pairs: the
  // answer's i-th entry is the index in ys that xs[i] became, or -1.
  const align = (xs, ys) => {
    const out = xs.map(() => -1);
    let lo = 0, xe = xs.length, ye = ys.length;
    while (lo < xe && lo < ye && print(xs[lo]) === print(ys[lo])) { out[lo] = lo; lo++; }
    while (xe > lo && ye > lo && print(xs[xe - 1]) === print(ys[ye - 1])) out[--xe] = --ye;
    const h = xe - lo, w = ye - lo;
    if (h * w > 250000) full('a list of ' + Math.max(h, w) + ' changed too much to compare');
    const sum = Array.from({ length: h + 1 }, () => new Float64Array(w + 1));
    const pair = Array.from({ length: h }, (_, i) => Float64Array.from({ length: w }, (_, j) => likeness(xs[lo + i], ys[lo + j])));
    for (let i = h - 1; i >= 0; i--) {
      for (let j = w - 1; j >= 0; j--) {
        sum[i][j] = Math.max(sum[i + 1][j], sum[i][j + 1], pair[i][j] && pair[i][j] + sum[i + 1][j + 1]);
      }
    }
    for (let i = 0, j = 0; i < h && j < w;) {
      if (pair[i][j] && sum[i][j] === pair[i][j] + sum[i + 1][j + 1]) out[lo + i++] = lo + j++;
      else if (sum[i][j] === sum[i + 1][j]) i++;
      else j++;
    }
    return out;
  };

  // ---- Patching the live page

  // served holds each text as the server sent it. A clock or a count differs
  // between two renders of one build, so a number that is not base's is a
  // change the page made only when it is not what the server sent either.
  const served = new WeakMap();
  const texts = (n) => {
    const out = [], walk = document.createTreeWalker(n, NodeFilter.SHOW_TEXT);
    for (let t = n.nodeType === 3 ? n : walk.nextNode(); t; t = walk.nextNode()) out.push(t);
    return out;
  };
  const noteServed = (root) => { if (swapOn && root) for (const t of texts(root)) served.set(t, t.data); };
  const untouched = (live, was) => alike(live.textContent, was.textContent)
    || (shape(live.textContent) === shape(was.textContent) && texts(live).every((t) => served.get(t) === t.data));

  const spot = (el) => el.localName + (el.id ? '#' + el.id : '');
  const clone = (n) => document.importNode(n, true);
  const patchable = (n) => n.nodeType === 3 || (n.nodeType === 1 && n.nodeName !== 'SCRIPT');
  const widgetSel = (name) => '[data-cui-widget="' + CSS.escape(name) + '"]';
  const widgetOf = (n) => n.nodeType === 1 && n.getAttribute('data-cui-widget');
  // A module reads its element's wiring once, when it takes the element over.
  const WIRING = /^data-(?:(?:cui|hui|fui)-|component|island|action)/;

  const patchAttrs = (a, b, live) => {
    for (const name of new Set([...a.getAttributeNames(), ...b.getAttributeNames()])) {
      const was = a.getAttribute(name), now = b.getAttribute(name), is = live.getAttribute(name);
      if (alike(was, now) || is === now) continue;
      if (name === 'class') {
        const old = new Set(a.classList), want = new Set(b.classList);
        for (const c of old) if (!want.has(c)) live.classList.remove(c);
        for (const c of want) if (!old.has(c)) live.classList.add(c);
        continue;
      }
      // A hidden input carries what the server put there, such as a form token.
      const token = name === 'value' && a.type === 'hidden';
      if (!token && !alike(is, was)) full('the page has changed ' + name + ' on ' + spot(live) + ' since it loaded');
      // The default CSP refuses a style attribute but not a CSSOM write.
      if (name === 'style') live.style.cssText = now || '';
      else if (now === null) live.removeAttribute(name);
      else live.setAttribute(name, now);
    }
  };

  const patchKids = (a, b, live) => {
    const was = [...a.childNodes].filter(patchable);
    const now = [...b.childNodes].filter(patchable);
    const is = [...live.childNodes].filter(patchable);
    const became = align(was, now), drawn = align(was, is);
    // An open widget may hang elsewhere: it is found by its name.
    const liveOf = was.map((n, i) => (widgetOf(n) ? document.querySelector(widgetSel(widgetOf(n))) : is[drawn[i]]));
    const from = new Map(became.map((j, i) => [j, i]));
    was.forEach((n, i) => {
      const el = liveOf[i];
      if (became[i] >= 0 || !el) return;
      if (!untouched(el, n)) full('the page has changed what the edit removes from ' + spot(live));
      el.remove();
    });
    let prev = null;
    now.forEach((n, j) => {
      const i = from.get(j);
      let el;
      if (i === undefined) {
        el = clone(n);
        const next = now.slice(j + 1).map((_, k) => liveOf[from.get(j + 1 + k)]).find((x) => x?.parentNode === live);
        if (prev) prev.after(el);
        else if (next) next.before(el);
        else live.append(el);
        paintSignals(el);
      } else {
        el = liveOf[i];
        if (print(was[i]) !== print(n)) {
          if (!el) full('the page has changed what the edit touches in ' + spot(live));
          el = patch(was[i], n, el);
        }
      }
      if (el?.parentNode === live) prev = el;
    });
  };

  const patch = (a, b, live) => {
    if (print(a) === print(b)) return live;
    if (a.nodeType !== 1) {
      if (live.data !== b.data && !untouched(live, a)) full('the page has changed the text the edit touches');
      live.data = b.data;
      return live;
    }
    if (a.nodeName === 'STYLE') full('a <style> in the page body changed');
    const names = new Set([...a.getAttributeNames(), ...b.getAttributeNames()]);
    const rewired = [...names].some((n) => WIRING.test(n) && !alike(a.getAttribute(n), b.getAttribute(n)));
    if (rewired || a.nodeName === 'TEMPLATE') {
      if (live === document.body || widgetOf(live)) full(spot(live) + ' is wired differently');
      const el = clone(b);
      live.replaceWith(el);
      paintSignals(el);
      return el;
    }
    patchAttrs(a, b, live);
    // The signal store owns what a bound element shows.
    if (a.getAttribute('data-cui-signal-mode') !== 'attr' && hasOwn(seed(b.ownerDocument), a.getAttribute('data-cui-signal'))) return live;
    try {
      patchKids(a, b, live);
    } catch (err) {
      // A polled region shows a newer render than base; the new build's
      // render replaces it, as its next poll would.
      if (!a.hasAttribute('data-cui-poll')) throw err;
      live.replaceChildren(...[...b.childNodes].map(clone));
    }
    return live;
  };

  // The head is a list of facts, not a tree: a meta is found by its name.
  const patchHead = (a, b) => {
    const facts = (head) => [...head.querySelectorAll('meta, link:not([rel~="stylesheet"], [rel~="preload"], [rel~="prefetch"], [rel~="modulepreload"])')];
    const metaKey = (n) => n.localName === 'meta' && ['name', 'property', 'http-equiv', 'media'].map((k) => n.getAttribute(k) || '').join(' ').trim();
    const was = facts(a), now = facts(b), is = facts(document.head);
    const olds = new Set(was.map((n) => n.outerHTML)), news = new Set(now.map((n) => n.outerHTML));
    const kept = new Set(now.map(metaKey).filter(Boolean));
    for (const n of now) {
      if (olds.has(n.outerHTML)) continue;
      const key = metaKey(n), live = key && is.find((x) => metaKey(x) === key);
      if (live) live.setAttribute('content', n.getAttribute('content') || '');
      else document.head.append(clone(n));
    }
    for (const n of was) {
      if (news.has(n.outerHTML) || kept.has(metaKey(n))) continue;
      is.find((x) => (metaKey(n) ? metaKey(x) === metaKey(n) : x.outerHTML === n.outerHTML))?.remove();
    }
    const title = b.ownerDocument.title;
    if (a.ownerDocument.title !== title) document.title = title;
  };

  // ---- Signals

  const seeds = new WeakMap();
  const seed = (doc) => {
    if (!seeds.has(doc)) {
      let values;
      try { values = JSON.parse(doc.getElementById('gofastr-signals').textContent); } catch (_) {}
      seeds.set(doc, values || {});
    }
    return seeds.get(doc);
  };

  // Markup the swap adds shows the server's value of a signal; the page may
  // hold a newer one.
  const paintSignals = (el) => {
    if (el.nodeType !== 1) return;
    const G = runtime();
    for (const n of [el, ...el.querySelectorAll('[data-cui-signal]')]) {
      const signal = own(G._signals, n.getAttribute('data-cui-signal'));
      if (signal) G._renderSignal?.(n, signal, signal.value);
    }
  };

  const patchSignals = (a, b) => {
    for (const name in b) {
      if (!hasOwn(a, name) || JSON.stringify(a[name]) !== JSON.stringify(b[name])) runtime().setSignal(name, b[name]);
    }
  };

  // ---- Stylesheets

  const loaded = (link) => new Promise((done) => {
    link.addEventListener('load', () => done(true));
    link.addEventListener('error', () => done(false));
    setTimeout(done, 10000, false);
  });
  const isSheet = (el) => el.localName === 'link' && el.relList.contains('stylesheet');
  const sheetLinks = () => [...document.querySelectorAll('link')].filter(isSheet);
  const sheets = () => [...document.querySelectorAll('link[data-cui-style], [data-cui-bundle]')];
  const sheetNames = (el) => (el.getAttribute('data-cui-style') || el.getAttribute('data-cui-bundle')).split(',');

  // A client navigation brings its component CSS in the response, which no
  // element in the page shows and nothing outside the runtime may replace.
  const adoptedNames = () => {
    const linked = new Set(sheets().flatMap(sheetNames));
    return [...(runtime()._pendingLinks || [])].filter((n) => !linked.has(n) && own(window.__gofastr_catalog, n));
  };
  const adoptedText = (names) => (names.length ? getText('/__gofastr/comp-bundle.css?names=' + names.join(','), 'no-cache') : '');

  const relink = (old, href) => {
    const link = document.createElement('link');
    link.rel = 'stylesheet';
    link.href = href;
    for (const name of ['media', 'id', 'data-cui-style']) {
      if (old.hasAttribute(name)) link.setAttribute(name, old.getAttribute(name));
    }
    old.removeAttribute('id');
    old.after(link);
    return link;
  };

  // swapSheets links every changed stylesheet next to the one it replaces,
  // waits for all of them, and answers the function that drops the old ones.
  // When one does not load, the page goes back to the sheets it had.
  const swapSheets = async (prior, next, edited) => {
    const before = new Set(sheetLinks()), catalog = window.__gofastr_catalog, undo = [];
    let failed = false;
    const onError = (e) => { failed ||= isSheet(e.target); };
    document.addEventListener('error', onError, true);
    try {
      const { old, waits } = await linkSheets(prior, next, edited, undo);
      if ((await Promise.all(waits)).includes(false) || failed) {
        await ask(next.manifest, { cache: 'no-store' });
        full('a stylesheet of the new build did not load');
      }
      return () => old.forEach((el) => el.remove());
    } catch (err) {
      for (const link of sheetLinks()) if (!before.has(link)) link.remove();
      undo.forEach((f) => f());
      window.__gofastr_catalog = catalog;
      throw err;
    } finally {
      document.removeEventListener('error', onError, true);
    }
  };

  const linkSheets = async (prior, next, edited, undo) => {
    const G = runtime(), old = [], waits = [];
    const isApp = (l) => l.id === 'cui-app-css';
    const hosts = (doc) => [...doc.querySelectorAll('link[rel~="stylesheet"]')].filter((l) => !isApp(l) && !l.dataset.cuiStyle && !l.dataset.cuiBundle);
    const swapLink = (el, href) => {
      const id = el.id;
      undo.push(() => { if (id) el.id = id; });
      old.push(el);
      waits.push(loaded(relink(el, href)));
    };

    const appHref = (page) => page.doc.getElementById('cui-app-css')?.getAttribute('href') || '';
    if (appHref(prior) !== appHref(next) || prior.app !== next.app) {
      const el = document.getElementById('cui-app-css');
      if (!el) full('app.css changed and the page has no link to it');
      swapLink(el, appHref(next) || next.manifest.split('manifest.js')[0] + 'app.css?dev=' + next.build);
    }

    const was = hosts(prior.doc), now = hosts(next.doc), live = hosts(document);
    const path = (l) => l.getAttribute('href').split('?')[0];
    if (was.map(path).join() !== now.map(path).join()) full('the page links other stylesheets');
    now.forEach((l, i) => {
      const el = live.find((x) => path(x) === path(l));
      if (el && l.getAttribute('href') !== was[i].getAttribute('href')) swapLink(el, l.getAttribute('href'));
    });
    for (const url of edited) {
      const el = sheetLinks().find((x) => !old.includes(x) && untag(x.href) === url);
      if (el) swapLink(el, url + (url.includes('?') ? '&' : '?') + 'dev=' + next.build);
    }

    const changed = (name) => own(prior.catalog, name)?.version !== own(next.catalog, name)?.version;
    if (prior.adopted.some(changed) && prior.sheet !== await adoptedText(prior.adopted)) {
      full('CSS that arrived with a page change was edited');
    }
    window.__gofastr_catalog = next.catalog;
    const names = new Set();
    for (const el of sheets().filter((x) => sheetNames(x).some(changed))) {
      sheetNames(el).forEach((name) => names.add(name));
      old.push(el);
      for (const a of ['data-cui-style', 'data-cui-bundle', 'data-cui-bundle-href']) {
        const v = el.getAttribute(a);
        if (v === null) continue;
        undo.push(() => el.setAttribute(a, v));
        el.removeAttribute(a);
      }
    }
    const linked = new Set(sheetLinks());
    for (const name of names) { G._pendingLinks?.delete(name); G._sheetLinks?.delete(name); }
    undo.push(() => { for (const name of names) { G._pendingLinks?.add(name); G._sheetLinks?.delete(name); } });
    if (names.size) G._loadBundleCSS ? G._loadBundleCSS([...names]) : names.forEach((n) => G.loadComponentCSS(n));
    const ready = G._cssReady?.(next.doc.body);
    waits.push(ready, ...sheetLinks().filter((l) => !linked.has(l)).map(loaded));
    return { old, waits };
  };

  // Scripts and stylesheets served without a version: the address does not
  // say when one changed, so the text each build serves is kept and compared.
  const assets = new Map();
  const untag = (href) => href.replace(/[?&]dev=\d+$/, '');
  const track = (e) => {
    const url = new URL(untag(e.name));
    if (url.origin !== location.origin || url.searchParams.has('v') || assets.has(url.href)) return;
    const css = e.initiatorType === 'link' && /\.css$/.test(url.pathname);
    if (e.initiatorType !== 'script' && !css) return;
    if (css && url.pathname.startsWith('/__gofastr/')) return;
    assets.set(url.href, { css, text: getText(url.href, 'force-cache').catch(() => null) });
  };
  if (swapOn) new PerformanceObserver((l) => l.getEntries().forEach(track)).observe({ type: 'resource', buffered: true });

  const readAssets = async () => {
    const edited = [];
    await Promise.all([...assets].map(async ([url, asset]) => {
      const text = await getText(url, 'reload');
      if (text === await asset.text) return;
      if (!asset.css) full(new URL(url).pathname + ' changed');
      edited.push([url, text]);
    }));
    return edited;
  };

  // ---- Open widgets: panels and dialogs whose markup is not in the page

  const panels = new Map();
  document.addEventListener('fui:widget-open', async ({ detail: { name, root } }) => {
    if (!swapOn) return;
    const G = runtime(), html = own(G._chromeCache, name + '\0' + (own(G._widgets, name)?.ctx || ''));
    panels.delete(name);
    if (html) try { panels.set(name, { root, doc: G._parseDoc(await html) }); } catch (_) {}
  });

  const readPanels = async (prior, next) => {
    const G = runtime(), out = [];
    const list = await ask(G._lp('/__gofastr/widgets') + '?page=' + encodeURIComponent(G._unlocalize(location.pathname)),
      { headers: { 'X-Gofastr-Widget-Discovery': '1' } }).then((r) => (r.ok && !r.redirected ? r.json() : []));
    for (const [name, { cfg, ctx, root }] of Object.entries(G._widgets || {})) {
      const entry = list?.find((e) => e.cfg.name === name);
      if (JSON.stringify(entry?.cfg) !== JSON.stringify(cfg)) full('the open ' + name + ' widget is set up differently');
      if (prior.doc.querySelector(widgetSel(name))) {
        if (!next.doc.querySelector(widgetSel(name))) full('the open ' + name + ' widget left the page');
        continue;
      }
      const was = panels.get(name);
      if (was?.root !== root) full('the open ' + name + ' widget was not in the last build');
      const path = cfg.chromePath || '/core-ui/widget/' + name + '/chrome';
      const doc = G._parseDoc(await getText(G._lp(ctx ? path + (path.includes('?') ? '&' : '?') + 'ctx=' + encodeURIComponent(ctx) : path), 'no-store'));
      out.push({ name, root, was: was.doc, now: doc });
    }
    return { list, open: out };
  };

  // ---- The swap

  const swap = async (next) => {
    const t0 = performance.now(), G = runtime(), prior = base;
    if (!prior) full('there is no copy of this page from the last build to compare with');
    if (!next.ok) full('the new build redirects this page or answers it with an error');
    if (next.url !== prior.url) full('the address changed');
    if (G._interceptOpen?.()) full('a page is open over another one');
    if (prior.scripts.join('\n') !== next.scripts.join('\n')) full('the page\'s scripts changed');
    if (prior.wiring !== next.wiring) full('the routes, actions or runtime modules changed');
    if (prior.styles !== next.styles) full('a <style> in the head changed');
    for (const id of new Set([...prior.data.keys(), ...next.data.keys()])) {
      const was = prior.data.get(id), now = next.data.get(id);
      if (id.startsWith('#gofastr-signals')) continue;
      if (was === undefined || now === undefined || !alike(was, now)) full('the data in script ' + id + ' changed');
    }
    const edited = await readAssets();
    const { list, open } = await readPanels(prior, next);
    const dropOld = await swapSheets(prior, next, edited.map(([url]) => url));
    if (base !== prior || here() !== prior.url) full('the page moved on while the swap was loading');

    prints = new WeakMap(); words = new WeakMap();
    const focused = document.activeElement;
    patchAttrs(prior.doc.documentElement, next.doc.documentElement, document.documentElement);
    patchHead(prior.doc.head, next.doc.head);
    patch(prior.doc.body, next.doc.body, document.body);
    for (const p of open) {
      patch(p.was.body.firstElementChild, p.now.body.firstElementChild, p.root);
      panels.set(p.name, { root: p.root, doc: p.now });
    }
    patchSignals(seed(prior.doc), seed(next.doc));
    dropOld();
    for (const [url, text] of edited) assets.get(url).text = text;
    shown = next.build;
    const mine = base = { ...next, adopted: prior.adopted, sheet: null };
    prints = new WeakMap(); words = new WeakMap();
    if (focused?.id && !focused.isConnected) document.getElementById(focused.id)?.focus({ preventScroll: true });

    // Screens and panels the page kept from the old build are asked for again.
    G.invalidate?.('*');
    if (G._chromeCache) G._chromeCache = {};
    // Not _catalogPass: it closes a panel whose deep link the URL lacks.
    if (list?.length) await G.loadModule('widgets');
    for (const item of list || []) {
      (G._widgetCatalog ||= {})[item.cfg.name] = item;
      if (!item.hidden) G._mountByName(item.cfg.name);
    }
    mine.sheet = await adoptedText(prior.adopted);
    console.info('[gofastr] swapped the new build in, ' + Math.round(performance.now() - t0) + ' ms');
  };

  // ---- A build that failed

  let failure = null;
  const css = (el, props) => { for (const k in props) el.style.setProperty(k, props[k]); return el; };
  const make = (tag, props, text) => {
    const el = css(document.createElement(tag), props);
    if (text != null) el.textContent = text;
    return el;
  };

  // Outside the top modal dialog everything is inert, so the report goes
  // inside it, and it re-enters the top layer above whatever opened last.
  const raise = () => {
    if (!failure) return;
    const G = runtime();
    const modal = own(G?._widgets, G?._modalStack?.at(-1))?.root || [...document.querySelectorAll('dialog:modal')].at(-1);
    const parent = modal?.matches('dialog:modal') ? modal : document.documentElement;
    if (failure.parentNode !== parent) parent.append(failure);
    if (!failure.showPopover) return;
    if (failure.matches(':popover-open')) failure.hidePopover();
    failure.showPopover();
  };
  const hideFailure = () => { failure?.remove(); failure = null; };
  const showFailure = (doc) => {
    hideFailure();
    const text = (sel) => doc.querySelector(sel)?.textContent.trim() || '';
    failure = css(document.createElement('fui-dev-failure'), {
      position: 'fixed', inset: 'auto 0 0 0', width: 'auto', 'max-width': 'none', margin: '0', padding: '0',
      border: '0', 'border-top': '3px solid #f87171', 'z-index': '2147483647', background: '#18181b', color: '#fafafa',
    });
    failure.setAttribute('popover', 'manual');
    failure.setAttribute('role', 'alert');
    const root = failure.attachShadow({ mode: 'open' });
    const bar = make('div', { display: 'flex', gap: '16px', 'align-items': 'center', 'justify-content': 'space-between', padding: '12px 16px 0' });
    const hide = make('button', {
      font: '13px/1 system-ui, sans-serif', padding: '8px 12px', color: '#fafafa', background: '#3f3f46', border: '0', 'border-radius': '6px', cursor: 'pointer',
    }, 'Hide');
    hide.type = 'button';
    hide.addEventListener('click', hideFailure);
    bar.append(make('strong', { font: '600 15px/1.4 system-ui, sans-serif', color: '#fca5a5' }, text('h1')), hide);
    bar.firstChild.id = 'title';
    root.append(bar, make('p', { margin: '4px 16px 12px', font: '13px/1.5 system-ui, sans-serif' }, text('main p')));
    if (text('pre')) {
      const pre = make('pre', {
        margin: '0', padding: '12px 16px', 'max-height': '40vh', overflow: 'auto', 'white-space': 'pre-wrap', 'overflow-wrap': 'anywhere',
        background: '#09090b', font: '13px/1.5 ui-monospace, SFMono-Regular, Menlo, monospace',
      }, text('pre'));
      pre.tabIndex = 0;
      pre.setAttribute('role', 'region');
      pre.setAttribute('aria-labelledby', 'title');
      root.append(pre);
    }
    raise();
  };
  const raiseSoon = (e) => { if (failure && e.target !== failure) setTimeout(raise); };
  document.addEventListener('toggle', raiseSoon, true);
  document.addEventListener('close', raiseSoon, true);
  document.addEventListener('fui:widget-open', raiseSoon);
  document.addEventListener('fui:widget-close', raiseSoon);

  // ---- The stream

  const change = async (build) => {
    if (build === shown) return;
    if (!swapOn) return reload(build, 'the app restarted');
    if (!runtime()?._parseDoc) return reload(build, 'this page does not run the GoFastr runtime');
    let next;
    // The app is already gone again: its next ready event brings the change.
    try { next = await readPage(); } catch (_) { return; }
    if (next.phase) return next.phase === 'building' ? undefined : showFailure(next.doc);
    if (next.build === shown) return;
    hideFailure();
    try { await swap(next); } catch (err) { if (!(err instanceof Gone)) reload(build, err.message); }
  };

  let work = Promise.resolve(), timer = 0;
  const then = (f) => { work = work.then(f).catch((err) => console.error('[gofastr] livereload', err)); };
  // The page's address or content moved on, so base no longer describes it.
  const stale = () => {
    base = null;
    clearTimeout(timer);
    timer = setTimeout(() => then(snapshot), 100);
  };

  follow('/__livereload', (es) => es.addEventListener('ready', ({ data: build }) => {
    if (!build) return;
    shown ??= build;
    if (build !== shown) then(() => change(build));
    else if (!base) stale();
  }));

  let at = here();
  noteServed(document.body);
  window.addEventListener('gofastr:navigate', ({ detail }) => { noteServed(detail?.root); stale(); });
  window.navigation?.addEventListener('currententrychange', () => {
    if (here() === at) return;
    at = here();
    stale();
  });
};
