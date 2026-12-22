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
    const builds = note().builds || [];
    if (builds.includes(build)) {
      console.warn('[gofastr] the page still comes from another build after a reload, so this tab stays as it is');
      return;
    }
    writeNote({ builds: [...builds, build].slice(-20), why });
    location.reload();
  };
  const { builds, why: reason = '' } = note();
  if (reason) {
    console.info('[gofastr] reloaded the page: ' + reason);
    writeNote({ builds });
  }

  // full abandons a swap; its message is the reason the console prints.
  // clash is one a parent may settle: the page changed what the edit touches.
  class Clash extends Error {}
  const full = (why) => { throw new Error(why); };
  const clash = (what) => { throw new Clash('the page has changed ' + what); };
  const drift = (el) => { throw new Clash('two renders of the last build differ in ' + spot(el)); };

  const hasOwn = (o, k) => Object.prototype.hasOwnProperty.call(o || {}, k);
  const own = (o, k) => (hasOwn(o, k) ? o[k] : undefined);
  // A form answers its field named "id" for form.id, and so for any property.
  const idOf = (el) => el.getAttribute('id') || '';

  // ---- Reading a build's version of this page

  // shown is the build the page on screen came from, base what that build
  // renders for this address.
  let shown = performance.getEntriesByType('navigation')[0]?.serverTiming
    ?.find((t) => t.name === 'gofastr-build')?.description || null;
  let base = null, heard = false, settled = false;
  const UNNAMED = 'something replaces the Server-Timing header, so the tab cannot tell which build rendered the page';
  let missing = 'there is no copy of this page from the last build to compare with';
  // waiting is true from the moment the stream drops until the page shows what
  // the next build sent. gofastr dev mcp waits for it before it reads the page.
  let waiting = false;
  window.__gofastrLiveReload = { reason, get build() { return shown; }, get ready() { return !!base && settled; }, get waiting() { return waiting; } };

  const STYLE = /<style\b([^>]*)>([^]*?)<\/style\s*>/gi;
  const isManifest = (src) => src.split('?')[0].endsWith('/__gofastr/manifest.js');
  const srcOf = (s) => s.getAttribute('src') || '';
  const executable = (s) => !s.type || /javascript|module|importmap|speculationrules/i.test(s.type);

  // Gone: the app stopped answering in the middle of a swap, or gofastr dev
  // answers in its place. The next ready event starts another swap.
  class Gone extends Error {}
  const hostFetch = (u, i) => ((window.__gofastr && window.__gofastr.fetch) || fetch)(u, i);
  // The page's own address may hold a password, and fetch takes no such URL.
  const address = (url) => Object.assign(new URL(url, location.href), { username: '', password: '' }).href;
  const request = (url, init) => hostFetch(address(url), init).catch(() => { throw new Gone(url + ' could not be read'); });
  const ask = async (url, init) => {
    const r = await request(url, init);
    if (r.headers.has('X-Gofastr-Dev')) throw new Gone();
    return r;
  };
  // No service worker keeps this one, so an answer is the app's own.
  const appAnswers = () => ask('/__livereload.js', { cache: 'no-store' });
  const getText = async (url, cache) => {
    const r = await ask(url, { cache });
    if (!r.ok) full(new URL(url, location.href).pathname + ' answered ' + r.status);
    return r.text();
  };

  const buildOf = (r) => /(?:^|,)\s*gofastr-build;desc="([^"]*)"/.exec(r.headers.get('Server-Timing') || '')?.[1];

  // The browser takes these from the response it loaded the page with. A
  // nonce or a hash names an inline block, and those are compared themselves.
  const POLICIES = ['Content-Security-Policy', 'Permissions-Policy', 'Referrer-Policy', 'Cross-Origin-Opener-Policy', 'Cross-Origin-Embedder-Policy'];
  const policyOf = (r, doc) => JSON.stringify([
    ...POLICIES.map((h) => r.headers.get(h)), ...[...doc.querySelectorAll('meta[http-equiv]')].map((m) => m.outerHTML),
  ]).replace(/\s*'(?:nonce|sha\d+)-[^']*'/g, '');
  const scriptOf = (s) => JSON.stringify([srcOf(s) || s.textContent, ...s.getAttributeNames().filter((n) => !/^(src|nonce)$/.test(n)).sort().map((n) => [n, s.getAttribute(n)])]);

  const readPage = async () => {
    const url = here();
    const r = await request(url, { headers: { Accept: 'text/html' }, cache: 'no-store', redirect: 'manual' });
    const text = await r.text();
    const doc = runtime()._parseDoc(text);
    const phase = r.headers.get('X-Gofastr-Dev');
    if (phase) return { phase, doc };
    const page = {
      url, doc,
      ok: r.ok && /^text\/html/i.test(r.headers.get('Content-Type') || ''),
      build: buildOf(r), policy: policyOf(r, doc),
      scripts: [], data: new Map(), app: '', styles: '', manifest: '', catalog: {},
    };
    // _parseDoc drops the head's <style> elements, so they are read here.
    for (const [, attrs, css] of text.slice(0, Math.max(text.search(/<body\b/i), 0)).matchAll(STYLE)) {
      if (/\bid="cui-app-css"/.test(attrs)) page.app = css;
      else if (!/\bdata-cui-bundle=/.test(attrs)) page.styles += css;
    }
    for (const s of doc.scripts) {
      if (isManifest(srcOf(s))) page.manifest = srcOf(s);
      else if (executable(s)) page.scripts.push(scriptOf(s));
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
    settled = false;
    if (!swapOn || !heard || !runtime()?._parseDoc) return;
    try {
      const page = await readPage();
      const adopted = adoptedNames(), sheet = await adoptedText(adopted);
      if (page.ok && !page.build) missing = UNNAMED;
      if (!page.ok || page.build !== shown || page.url !== here()) return;
      learnCounters(page.doc);
      forget();
      pair(page.doc.body, copyOf.get(document.body));
      base = { ...page, adopted, sheet };
      await steady(page.doc.body);
    } catch (_) {}
    settled = true;
  };

  // ---- Comparing markup

  // An id a render counts out (ui-code-block-54, tip-ann-1f) differs between
  // two renders of one build. families holds those ids without the count,
  // minted the ids themselves, and mask hides the count so it is not read as
  // an edit. fixed holds the ids both renders agree on.
  const families = new Set(), minted = new Set();
  let counted = null, fixed = new Set();
  const shape = (s) => s.replace(/\d+/g, '#');
  const stem = (s) => s.replace(/-[0-9a-z]+$/, '-*');
  // A family without a letter would take in every number of the page.
  const kinds = (id) => [stem(id), shape(id)].filter((f) => f !== id && /[a-z]/i.test(f));
  const family = (id) => kinds(id).find((f) => families.has(f));
  const idsOf = (root) => new Set([...root.querySelectorAll('[id]')].map(idOf));
  const noteIds = (root) => { for (const id of idsOf(root)) if (!fixed.has(id) && family(id)) minted.add(id); };
  const newKinds = (ids, ...known) => new Set([...ids].filter((id) => !known.some((k) => k.has(id))).flatMap(kinds));
  const learnCounters = (doc) => {
    const root = copyOf.get(document.documentElement), rendered = idsOf(doc), sent = idsOf(root);
    const went = newKinds(sent, rendered);
    // Both kinds count: 88 and 89 look like numbers until 8a follows.
    for (const f of newKinds(rendered, sent)) if (went.has(f)) families.add(f);
    maskFamilies(doc, root, rendered, sent);
  };
  const maskFamilies = (doc, root, rendered = idsOf(doc), sent = idsOf(root)) => {
    counted = null;
    if (!families.size) return;
    const parts = [...families].map((f) => f.replace(/[^\w#*-]/g, '\\$&').replace(/#/g, '\\d+').replace('*', '[0-9a-z]+'));
    counted = new RegExp('(?<![\\w-])(?:' + parts.join('|') + ')(?![\\w-])', 'g');
    fixed = new Set([...rendered].filter((id) => sent.has(id)));
    minted.clear();
    noteIds(doc);
    noteIds(root);
  };
  const mask = (s) => (counted ? s.replace(counted, (id) => (minted.has(id) ? family(id) : id)) : s);
  const alike = (x, y) => x === y || (x !== null && y !== null && mask(x) === mask(y));
  const changed = (a, b) => [...new Set([...a.getAttributeNames(), ...b.getAttributeNames()])]
    .filter((name) => !alike(a.getAttribute(name), b.getAttribute(name)));

  // What was worked out about a node holds until its tree changes.
  let prints, words, sayings, groups, names;
  const forget = () => { [prints, words, sayings, groups, names] = Array.from({ length: 5 }, () => new WeakMap()); };
  forget();
  const print = (n) => {
    let p = prints.get(n);
    if (p === undefined) prints.set(n, p = mask(n.nodeType === 1 ? n.outerHTML : 'text ' + n.data));
    return p;
  };

  const said = (n) => {
    let t = words.get(n);
    if (t === undefined) words.set(n, t = shape(n.textContent.trim()));
    return t;
  };

  // ---- Which record a part of the page is about

  // A part is a row, or one of several cards or the like that hold something
  // to use. Its record is known by the words and the keys (addresses, ids and
  // field names) that not every part beside it has.
  const FIELDS = 'input, select, textarea';
  const ROW = 'li, tr, article, [role="row"], [role="listitem"], [role="option"], [role="article"]';
  const USES = 'a, button, summary, form, ' + FIELDS + ', [data-cui-rpc]';
  const TICK = /^(?:checkbox|radio)$/, PRESS = /^(?:submit|button|reset|image)$/;
  const SAYS = /^(?:alt|title|aria-label)$/;
  const KEYS = /^(?:id|name|href|src|action|formaction|style|data-cui-rpc|data-param-.*|data-(?!cui-|hui-|fui-).*)$/;
  const says = (el) => {
    const known = sayings.get(el);
    if (known) return known;
    const words = [], labels = [], keys = [];
    for (const n of nodes(el)) {
      if (n.nodeType === 3) {
        const p = n.parentNode;
        if (n.data.trim() && !p.closest('select, textarea')) (p.closest('label') ? labels : words).push(n.data.trim());
        continue;
      }
      for (const name of n.getAttributeNames()) {
        if (SAYS.test(name)) words.push(n.getAttribute(name));
        else if (KEYS.test(name) && (name !== 'style' || pictured(n))) keys.push(name + ' ' + mask(n.getAttribute(name)));
      }
      const value = n.localName === 'textarea' ? n.textContent : n.getAttribute('value');
      if (!value || !n.matches(FIELDS + ', button')) continue;
      if (n.type === 'hidden' || TICK.test(n.type) || PRESS.test(n.type)) keys.push('value ' + value); else words.push(value);
    }
    const s = { words, labels, keys, all: new Set([...words, ...labels, ...keys]) };
    sayings.set(el, s);
    return s;
  };

  const bones = (el) => [...el.querySelectorAll('*')].map((x) => x.localName).join();
  const groupOf = (el) => {
    const kind = (x) => x.nodeName + (x.matches(ROW) ? '' : ' ' + (x.classList[0] || ''));
    let all = groups.get(el.parentNode);
    if (!all) {
      groups.set(el.parentNode, all = new Map());
      for (const k of kids(el.parentNode).filter((k) => k.nodeType === 1)) {
        if (!all.has(kind(k))) all.set(kind(k), []);
        all.get(kind(k)).push(k);
      }
    }
    return all.get(kind(el));
  };
  // marksOf answers what tells a part from those beside it, or null for an
  // element that is no part. A row that stands alone is told by its words.
  const marksOf = (el) => {
    if (el.parentNode?.nodeType !== 1) return null;
    const group = groupOf(el), row = el.matches(ROW), alone = group.length < 2;
    if (alone ? !row || el.matches('article, [role="article"]') : !row && !el.querySelector(USES)) return null;
    if (!group.marks) {
      const count = new Map(), shaped = new Map(), built = new Map();
      const add = (map, list) => { for (const t of new Set(list)) map.set(t, (map.get(t) || 0) + 1); };
      for (const x of group) {
        add(count, says(x).all);
        add(shaped, says(x).keys.map(shape));
        if (!row) add(built, [bones(x)]);
      }
      const own = (t) => alone || count.get(t) < group.length;
      group.marks = new Map(group.map((x) => {
        const s = says(x), words = s.words.filter(own), keys = s.keys.filter(own);
        return [x, {
          words: words.length || alone ? words : s.labels.filter(own), keys,
          // A key that differs in its number alone may be a mere position.
          strong: keys.filter((t) => (alone ? /^(?!id |name )\S+ .*\p{L}/u.test(t) : shaped.get(shape(t)) < group.length)),
          repeats: row || built.get(bones(x)) > 1,
        }];
      }));
    }
    return group.marks.get(el);
  };

  // same tells whether el, in another build's markup, is about the record
  // that has these marks: it has the first of their words, or all the keys
  // under another name, or a first word that differs in its number ("2 min
  // ago") beside another word that stayed.
  const same = ({ words, keys, strong }, el) => {
    const s = says(el), has = (t) => s.all.has(t), first = words[0];
    if (first === undefined) return keys.every(has);
    if (strong.length && strong.every(has)) return true;
    if (has(first)) return words.every(has) || !strong.length || strong.some(has);
    return s.words.some((w) => shape(w) === shape(first)) && words.some((w) => /\p{L}/u.test(w) && has(w));
  };

  // called names a field: what kind it is, what the app calls it, and for a
  // box to tick what it stands for.
  const kindOf = (x) => (/^(?:text|email|tel|url|search)$/.test(x.type) ? 'text' : x.type);
  const called = (x) => JSON.stringify([kindOf(x), shape(x.name || ''), shape(mask(idOf(x))), TICK.test(x.type) ? x.getAttribute('value') : '']);
  const labelled = (x) => (x.getAttribute('aria-label') || '') + ' ' + (x.getAttribute('placeholder') || '');
  const fieldsIn = (el) => {
    let t = names.get(el);
    if (t === undefined) names.set(el, t = [el, ...el.querySelectorAll('*')].filter((x) => x.matches(FIELDS)).map((x) => called(x) + labelled(x)).join());
    return t;
  };

  const likeness = (x, y) => {
    if (x.nodeName !== y.nodeName) return 0;
    if (print(x) === print(y)) return x.nodeType === 1 || x.data.trim() ? 100 : 1;
    if (x.nodeType !== 1) return 1;
    if (x.nodeName === 'OPTION' && x.value !== y.value) return 0;
    const marks = marksOf(x);
    let n = 2;
    if (marks) {
      // A row of another record is drawn anew, since a script of the page may
      // have tied the old one to its record.
      if (same(marks, y)) n += 30;
      else if (marks.repeats) return 0;
    }
    if (idOf(x) && idOf(y)) return alike(idOf(x), idOf(y)) ? 60 : 1;
    if (fieldsIn(x) && fieldsIn(x) === fieldsIn(y)) n += 20;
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
    // Too many pairs to weigh: those that say the same in the same place are
    // kept, and the rest is rendered again.
    if (h * w > 250000) {
      for (let i = lo; i < lo + Math.min(h, w); i++) if (xs[i].nodeName === ys[i].nodeName && xs[i].textContent === ys[i].textContent) out[i] = i;
      return out;
    }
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

  // ---- What the server put in the page

  // The copy is the markup the page was given, node for node, apart from what
  // the page has done with it since. copyOf and liveOf tie the two together;
  // link ties each node of a build's render to its copy. An edit lands only
  // on a node these name, so it never lands on one that merely looks alike.
  const inert = document.implementation.createHTMLDocument('');
  const copyOf = new WeakMap(), liveOf = new WeakMap(), link = new WeakMap();
  const both = (x, y, f) => {
    f(x, y);
    for (let a = x.firstChild, b = y.firstChild; a && b; a = a.nextSibling, b = b.nextSibling) both(a, b, f);
    return y;
  };
  const tie = (live, copy) => both(live, copy, (l, c) => { copyOf.set(l, c); liveOf.set(c, l); });
  const linkAll = (n, copy) => both(n, copy, (x, c) => link.set(x, c));
  const record = (live) => tie(live, inert.importNode(live, true));

  // given records what a load or a client navigation put in the page.
  const given = (root) => {
    if (!swapOn) return;
    const gone = (c) => c.nodeName === root.nodeName && !liveOf.get(c)?.isConnected;
    const old = root && (copyOf.get(root) || [...(copyOf.get(root.parentNode)?.childNodes || [])].find(gone));
    if (old?.parentNode) old.replaceWith(record(root));
    else record(document.documentElement);
  };

  const spot = (el) => el.localName + (idOf(el) ? '#' + idOf(el) : '');
  const widgetSel = (name) => '[data-cui-widget="' + CSS.escape(name) + '"]';
  const widgetOf = (n) => n.nodeType === 1 && n.getAttribute('data-cui-widget');
  // A client navigation brings its page's head along, in a <template>. What a
  // <noscript> holds is text here and markup in a render, and never shows.
  const kids = (n) => [...(n.nodeName === 'NOSCRIPT' ? [] : n.childNodes)].filter((k) => k.nodeType === 3 || (k.nodeType === 1 && !k.matches('script, link, template[data-cui-page-head]')));

  // pair links a render to the copy of another render of the same build.
  const pair = (was, copy) => {
    link.set(was, copy);
    if (was.nodeType !== 1 || was.nodeName === 'TEMPLATE') return;
    const xs = kids(was), ys = kids(copy);
    align(xs, ys).forEach((j, i) => {
      if (j < 0) return;
      const [x, y] = [xs[i], ys[j]].map((n) => (n.nodeType === 1 ? idOf(n) : ''));
      if (!(x && y) || alike(x, y)) pair(xs[i], ys[j]);
    });
  };

  // unlike names what a render says otherwise than its copy, the render the
  // page was given: attributes, or 'text'. A client navigation moves the
  // class and the aria-current of a link, and a live region reports its own
  // changes. A style counts when it shows a picture.
  const nodes = (n) => [n, ...kids(n).flatMap(nodes)];
  const pictured = (...els) => els.some((el) => /url\(/i.test(el.getAttribute('style')));
  const unlike = (a, b) => (a.nodeType === 1
    ? changed(a, b).filter((n) => (n === 'style' ? pictured(a, b) : !/^(?:class|nonce|aria-current|data-cui-live.*)$/.test(n)))
    : alike(a.data, b.data) ? [] : ['text']);

  // steady takes a third render of the build, which tells what every render
  // draws anew, such as a clock or a counted id, from what changed since the
  // page was loaded. The last build's render then says there what the page
  // was given, so the next build's is an edit. unsteady names such fields.
  const unsteady = new Set();
  const steady = async (body) => {
    const copy = copyOf.get(document.body), root = copyOf.get(document.documentElement);
    const oddOnes = () => nodes(body).filter((a) => link.has(a) && unlike(a, link.get(a)).length);
    let odd = oddOnes();
    if (!odd.length && !families.size) return;
    // A clock that shows seconds has moved on by then.
    if (odd.length) await new Promise((done) => setTimeout(done, 1100));
    // Another build's render will do: it draws the same parts anew.
    const page = await readPage(), third = page.ok ? page.doc : null;
    const again = newKinds(third ? idsOf(third) : [], idsOf(body), idsOf(root));
    if ([...families].some((f) => !again.has(f))) {
      for (const f of families) if (!again.has(f)) families.delete(f);
      maskFamilies(body, root);
      forget();
      nodes(body).forEach((a) => link.delete(a));
      pair(body, copy);
      odd = oddOnes();
    }
    if (!third) return;
    const second = new Map(odd.map((a) => [link.get(a), a]));
    pair(third.body, copy);
    for (const b of nodes(third.body)) {
      const c = link.get(b), a = second.get(c);
      for (const name of a ? unlike(a, b) : []) {
        if (name === 'text') a.data = c.data;
        else if (c.hasAttribute(name)) a.setAttribute(name, c.getAttribute(name));
        else a.removeAttribute(name);
        if (name === 'value') unsteady.add(a.getAttribute('name'));
      }
    }
    forget();
  };

  // boundAttr names the attribute the signal store writes on an element.
  const boundAttr = (el) => (el.getAttribute('data-cui-signal-mode') === 'attr' ? (el.getAttribute('data-cui-signal-attr') || 'value').toLowerCase() : null);

  // still reports that the page shows this part of the copy as it was given.
  // The signal store owns what a bound element shows.
  const still = (copy, whole) => {
    const live = liveOf.get(copy);
    if (copy.nodeType !== 1) return live?.data === copy.data;
    if (boundAttr(copy) === null && own(runtime()._signals, copy.getAttribute('data-cui-signal'))) return true;
    // With whole, the page has added nothing either.
    if (whole && kids(live).some((k) => copyOf.get(k)?.parentNode !== copy)) return false;
    let last = null;
    return kids(copy).every((c) => {
      const l = liveOf.get(c), ok = l?.parentNode === live && !(last && l.compareDocumentPosition(last) & 4) && still(c, whole);
      last = l;
      return ok;
    });
  };

  const popped = (el) => typeof el.popover === 'string' && el.matches(':popover-open');

  // ---- Planning a swap: nothing in the page changes until all of it fits

  // A module reads its element's wiring once, when it takes the element over.
  const WIRING = /^data-(?:(?:cui|hui|fui)-|component|island|action)/;

  // aliases names the live id that stands for an id of the new build: its
  // counter started over, so one it counts out may be on the page already.
  let aliases = new Map(), fresh = new Set(), serial = 0;
  const localIds = (s) => (counted ? s.replace(counted, (id) => {
    if (!minted.has(id)) return id;
    if (!aliases.has(id)) {
      let mine = id;
      while (document.getElementById(mine)) mine = id.replace(/\d+(?=\D*$)|[0-9a-z]+$/, () => 1e6 + ++serial);
      minted.add(mine);
      aliases.set(id, mine);
    }
    return aliases.get(id);
  }) : s);

  const make = (n) => {
    const el = document.importNode(n, true), all = el.nodeType === 1 ? [el, ...el.querySelectorAll('*')] : [];
    for (const x of all) {
      for (const name of x.getAttributeNames()) {
        const value = x.getAttribute(name), now = localIds(value);
        if (now !== value) x.setAttribute(name, now);
      }
    }
    linkAll(n, record(el));
    fresh.add(el);
    // The CSP lets a cloned style attribute through; set again, it is judged.
    for (const x of all) {
      const style = x.getAttribute('style');
      if (style === null) continue;
      x.removeAttribute('style');
      x.setAttribute('style', style);
    }
    return el;
  };

  const standFor = (id, mine) => { if (id && mine && id !== mine) aliases.set(id, mine); };
  const carryLinks = (a, b) => both(a, b, (x, y) => {
    const copy = link.get(x), live = liveOf.get(copy);
    if (!copy) return;
    link.set(y, copy);
    if (y.nodeType === 1 && live) standFor(idOf(y), idOf(live));
  });

  // near holds each node of the copy that an edit touches, and all it is in up
  // to <main>; taken those whose content is the new build's already; redone
  // those the page has drawn again.
  let near = new Set(), taken = new Set(), redone = new Set();
  const touch = (copy) => { for (let c = copy; c && !near.has(c); c = c.localName === 'main' ? null : c.parentNode) near.add(c); };

  // retie takes nodes the page drew again, the same, for the ones it was sent.
  const redrew = (live, copy) => kids(copy).some((c) => liveOf.get(c)?.parentNode !== live);
  const retie = (live, copy) => { if (redrew(live, copy) && live.innerHTML === copy.innerHTML) tie(live, copy); };

  // What an edit says is about the record the page shows around it, and that
  // may be named anywhere up to the region the edit is in. So all of it must
  // be what the last build renders and the server sent; only a part the page
  // took out may be missing. A region changes on its own, and answers for the
  // edits in it. PAINTED is what a component's module writes in, and what the
  // user types in outside a field.
  const REGION = 'main, [data-cui-outlet], [data-cui-area], [data-cui-widget], [data-island], [data-cui-poll], [data-cui-live], [data-cui-live-field], [data-cui-signal]:not([data-cui-signal-mode="attr"])';
  const PAINTED = 'output, [role="status"], [role="alert"], [role="log"], [role="timer"], [aria-live], [data-cui-comp="cui-sheet-pill"], [data-hui-resizable-size], [data-hui-reveal], [data-hui-drop-list], [data-hui-tag-input-list], [contenteditable]';
  const NAMES = /^(?:id|href|src|srcset|poster|data|alt|title)$/;
  const SENDS = /^(?:(?:form)?(?:action|method)|data-cui-rpc(?:-method|-body)?|data-param-.*)$/;
  const checkAround = (a) => {
    const copy = link.get(a), live = liveOf.get(copy), was = kids(a), cs = kids(copy);
    // A filter marks what it finds, and the words stay.
    if (live.querySelector(':scope > mark') && live.textContent === copy.textContent && !copy.children.length && print(a) === print(copy)) return;
    retie(live, copy);
    if (was.length !== cs.length || was.some((n, i) => link.get(n) !== cs[i])) drift(live);
    const ls = kids(live), at = cs.map((c) => ls.indexOf(liveOf.get(c)));
    // The runtime keeps nodes of its own in <body>, and moves some of the
    // server's into a dialog.
    const LAYER = 'dialog, [popover], [data-cui-widget]';
    const placed = (l) => (l.nodeType === 1 && l.matches(LAYER)) || (copyOf.has(l) && live.closest('dialog, [popover]'));
    const lost = cs.filter((c, i) => at[i] < 0 && (c.nodeType === 1 || c.data.trim())), here = at.filter((i) => i >= 0);
    const stands = (l) => live !== document.body || lost.some((c) => c.nodeName === l.nodeName && !liveOf.get(c)?.isConnected);
    const news = ls.filter((l) => !cs.includes(copyOf.get(l)) && !placed(l) && stands(l));
    const moved = (l) => l?.isConnected && l.nodeType === 1 && !l.closest(LAYER);
    if (news.some((l) => lost.length || copyOf.has(l) || l.textContent.trim()) || lost.some((c) => moved(liveOf.get(c))) || here.some((n, i) => n < here[i - 1])) clash(spot(live));
    was.forEach((n, i) => {
      const c = cs[i], l = liveOf.get(c);
      if (!l?.isConnected) return;
      if (unlike(n, c).length) drift(n.nodeType === 1 ? l : live);
      if (n.nodeType !== 1) return void (l.data === c.data || near.has(c) || clash(spot(live)));
      if (c.getAttributeNames().some((name) => (NAMES.test(name) || SENDS.test(name)) && l.getAttribute(name) !== c.getAttribute(name) && name !== boundAttr(c))) clash(spot(l));
      if (!n.matches(REGION) && !taken.has(c) && (near.has(c) || !n.matches(PAINTED))) checkAround(n);
    });
  };

  // checkRegions is for an edit in a part the page drew again. That part can
  // be about another record by now and look the same, and the other regions
  // tell.
  const checkRegions = () => {
    const about = (el) => [...says(el).all].join('\n');
    for (const c of redone) {
      const main = c.closest('main');
      for (const o of c.getRootNode().querySelectorAll(REGION)) {
        const live = liveOf.get(o);
        if (o.closest('main') === main && !o.contains(c) && !c.contains(o) && live?.isConnected && about(live) !== about(o)) clash(spot(live));
      }
    }
  };

  // bound names how the signal store writes into an element the page seeds.
  const bound = (el) => (hasOwn(seed(el.ownerDocument), el.getAttribute('data-cui-signal')) ? el.getAttribute('data-cui-signal-mode') || 'text' : '');

  const planAttrs = (a, b, copy, ops) => {
    const live = liveOf.get(copy);
    const signal = bound(b) && boundAttr(b);
    for (const name of changed(a, b)) {
      const now = b.getAttribute(name), is = live.getAttribute(name);
      if (name === signal) continue;
      if (/^(on|srcdoc$)/.test(name)) full(name + ' on ' + spot(live) + ' changed');
      if (name === 'class') {
        const old = [...a.classList].filter((c) => !b.classList.contains(c)), want = [...b.classList].filter((c) => !a.classList.contains(c));
        ops.push(() => { for (const el of [live, copy]) { el.classList.remove(...old); el.classList.add(...want); } });
        continue;
      }
      if (is !== copy.getAttribute(name) && is !== now) clash(name + ' on ' + spot(live) + ' since it loaded');
      ops.push(() => {
        for (const el of [live, copy]) now === null ? el.removeAttribute(name) : el.setAttribute(name, localIds(now));
        // A player reads its <source> once.
        if (live.localName === 'source') live.parentNode.load?.();
      });
    }
  };

  const insert = (now, added, live, copy) => {
    const here = (n) => { const c = link.get(n); return c?.parentNode === copy && liveOf.get(c)?.parentNode === live ? c : null; };
    let at = null;
    now.forEach((n, j) => {
      if (added.has(n)) {
        const next = !at && now.slice(j + 1).map(here).find(Boolean), el = make(n);
        const put = (parent, x, of) => (at ? of(at).after(x) : next ? of(next).before(x) : parent.append(x));
        put(live, el, (c) => liveOf.get(c));
        put(copy, copyOf.get(el), (c) => c);
        paintSignals(el);
      }
      at = here(n) || at;
    });
  };

  // goes refuses to take out a part the page has changed or opened.
  const shut = (live) => {
    if (live.nodeType === 1 && [live, ...live.querySelectorAll('dialog, [popover]')].some((el) => el.matches('dialog[open]') || popped(el))) full('an open dialog or popover is inside what the edit replaces');
  };
  const goes = (live, copy, what) => {
    if (!still(copy, true)) clash(what);
    shut(live);
  };

  // redraw puts the new build's element in the place of the live one. One the
  // page has hidden stays hidden.
  const redraw = (b, live, copy) => {
    const el = make(b);
    if (live.hidden && !copy.hasAttribute('hidden')) el.hidden = live.hidden;
    live.replaceWith(el);
    copy.replaceWith(copyOf.get(el));
    paintSignals(el);
  };

  const showsNow = (live, b) => mask(live.innerHTML) === mask(b.innerHTML);
  const planKids = (a, b, copy, ops) => {
    const live = liveOf.get(copy);
    if (redrew(live, copy)) redone.add(copy);
    retie(live, copy);
    if (redrew(live, copy) && showsNow(live, b)) throw new Clash('');
    const was = kids(a), now = kids(b), became = align(was, now), kept = new Set(became);
    const gone = was.filter((_, i) => became[i] < 0), added = new Set(now.filter((_, j) => !kept.has(j)));
    for (const n of gone) {
      const c = link.get(n), l = liveOf.get(c);
      if (l?.isConnected) goes(l, c, 'what the edit removes from ' + spot(live));
      ops.push(() => { l?.remove(); c?.remove(); });
    }
    for (const n of [...gone, ...added]) {
      if (n.nodeType === 1 && (n.nodeName === 'STYLE' || n.querySelector('style'))) full('a <style> in the page body changed');
      if (n.nodeType === 1 && n.querySelector('template[shadowrootmode]')) full('a shadow root in the page changed');
    }
    if (gone.length || added.size) touch(copy);
    became.forEach((j, i) => {
      if (j < 0) return;
      if (!link.has(was[i])) drift(live);
      plan(was[i], now[j], ops);
    });
    if (added.size) ops.push(() => insert(now, added, live, copy));
  };

  const plan = (a, b, ops) => {
    if (print(a) === print(b)) return void carryLinks(a, b);
    const copy = link.get(a), live = liveOf.get(copy);
    if (!live?.isConnected) clash(a.nodeType === 1 ? 'what the edit touches' : 'the text the edit touches');
    link.set(b, copy);
    if (a.nodeType !== 1) {
      if (live.data !== copy.data && live.data !== b.data) clash('the text the edit touches');
      touch(copy);
      ops.push(() => { live.data = copy.data = b.data; });
      return;
    }
    if (alike(idOf(a), idOf(b))) standFor(idOf(b), idOf(live));
    if (a.nodeName === 'STYLE') full('a <style> in the page body changed');
    const names = changed(a, b);
    if (names.length) touch(copy);
    if (a.nodeName === 'TEMPLATE' || (a.nodeName === 'INPUT' && names.includes('type')) || names.some((n) => WIRING.test(n))) {
      if (live === document.body || widgetOf(a)) full(spot(live) + ' is wired differently');
      goes(live, copy, 'what is inside ' + spot(live));
      ops.push(() => redraw(b, live, copy));
      return;
    }
    planAttrs(a, b, copy, ops);
    if (!/^(attr)?$/.test(bound(b))) return;
    const mark = ops.length;
    try {
      planKids(a, b, copy, ops);
      if (near.has(copy) && (live === document.body || a.matches(REGION))) checkAround(a);
    } catch (err) {
      // The page may show the new markup already, from a server action. A
      // polled region is drawn again, as a load would, and polls from there.
      const shows = showsNow(live, b);
      if (!(err instanceof Clash) || !(shows || a.hasAttribute('data-cui-poll'))) throw err;
      ops.length = mark;
      touch(copy);
      taken.add(copy);
      if (!shows) {
        shut(live);
        ops.push(() => redraw(b, live, copy));
        return;
      }
      redone.delete(copy);
      ops.push(() => {
        copy.replaceChildren(...[...live.childNodes].map(record));
        linkAll(b, copy);
      });
    }
  };

  // ---- What the user typed

  const typedIn = (x) => {
    if (x.localName === 'select') {
      const set = [...x.options].findLastIndex((o) => o.defaultSelected);
      return x.multiple ? [...x.options].some((o) => o.selected !== o.defaultSelected) : x.selectedIndex !== Math.max(set, 0);
    }
    if (TICK.test(x.type)) return x.checked !== x.defaultChecked;
    const copy = copyOf.get(x);
    if (x.type === 'hidden') return !!copy && x.value !== (copy.getAttribute('value') || '');
    // A slider or a color has a value of its own before anyone sets it.
    return !PRESS.test(x.type) && (x.validity.badInput || (x.value !== x.defaultValue && x.value !== copy?.value));
  };
  // restore answers whether the field now has all that was typed.
  const restore = (x, { value, checked, files, picked, partial }) => {
    if (picked) {
      const found = picked.filter((v) => [...x.options].some((o) => o.value === v));
      if (found.length) for (const o of x.options) o.selected = found.includes(o.value);
      return found.length === picked.length;
    }
    if (x.type === 'file') x.files = files;
    else if (TICK.test(x.type)) x.checked = checked;
    else if (!partial) x.value = value;
    return !partial;
  };

  // target lists what the server's markup sends with a field: the addresses
  // and record ids in its form, and the values nobody can type there. drawn
  // names the hidden fields that every render of the build fills anew, such
  // as a CSRF token: two renders have no value in common.
  const drawn = new Set();
  const FIXED = 'input[type="hidden"], button[name], input[type="submit"][name], input[type="image"][name], [readonly][name]';
  const hidden = (root) => [...root.querySelectorAll('input[type="hidden"]')];
  const valuesOf = (doc, name) => hidden(doc).filter((h) => h.getAttribute('name') === name).map((h) => h.getAttribute('value'));
  const learnDrawn = async (doc, read) => {
    if (!hidden(doc).length) return;
    const again = await read();
    for (const name of new Set(hidden(doc).map((h) => h.getAttribute('name')))) {
      const was = valuesOf(again, name);
      if (!valuesOf(doc, name).some((v) => was.includes(v))) drawn.add(name);
    }
  };
  const target = (x) => {
    const form = x.form || x.closest('[data-cui-rpc]');
    if (!form) return [];
    const beside = idOf(form) ? [...document.querySelectorAll('[form="' + CSS.escape(idOf(form)) + '"]')] : [];
    // A form that came with a poll has no copy.
    return [form, ...beside].map((el) => copyOf.get(el) || el).flatMap((el) => [el, ...el.querySelectorAll('*')]).flatMap((el) => {
      const name = el.getAttribute('name');
      const names = el.getAttributeNames().filter((n) => SENDS.test(n));
      if (el.matches(FIXED) && !drawn.has(name) && !unsteady.has(name)) names.push('name', 'value');
      return names.length ? [JSON.stringify(names.map((n) => [n, mask(el.getAttribute(n) || '')]))] : [];
    });
  };
  const reset = (x, form) => {
    if (form) HTMLFormElement.prototype.reset.call(form);
    else if (x.options) for (const o of x.options) o.selected = o.defaultSelected;
    else if (TICK.test(x.type)) x.checked = x.defaultChecked;
    else x.value = (x.type === 'hidden' ? copyOf.get(x)?.getAttribute('value') : x.defaultValue) || '';
  };

  // line lists the parts an element is in, the innermost first, by the
  // server's markup, and heirs finds who took the place of the replaced ones:
  // the same kind of element in the part about the same record.
  const line = (copy) => {
    const out = [];
    for (let p = copy; p; p = p.parentNode) {
      const marks = p.nodeType === 1 && marksOf(p);
      if (marks) out.push({ p, marks });
    }
    return out;
  };
  const inPage = (copy) => !!liveOf.get(copy)?.isConnected;
  // headOf is the heading a field stands under. Its number may be all that
  // names the record: Ticket 12.
  const headOf = (copy) => [...(copy.closest('main') || copy.getRootNode()).querySelectorAll('h1, h2, h3, h4, h5, h6, legend')]
    .findLast((h) => h.compareDocumentPosition(copy) & 4)?.textContent || '';
  const heirs = (lost, sel, key, label) => {
    const made = [...fresh].filter((el) => el.isConnected && el.nodeType === 1);
    const news = lost.length ? made.flatMap((el) => [el, ...el.querySelectorAll('*')].filter((x) => x.matches(sel)).map((x) => ({ x, key: key(copyOf.get(x)), label: label(copyOf.get(x)), top: copyOf.get(el), line: line(copyOf.get(x)) }))) : [];
    const fits = (o, n) => {
      if (o.key !== n.key) return false;
      const gone = o.line.filter(({ p }) => !inPage(p)), stays = o.line.find(({ p }) => inPage(p));
      const came = n.line.filter(({ p }) => n.top.contains(p)), around = n.line.find(({ p }) => !n.top.contains(p));
      return (!stays || !around || stays.p === around.p) && gone.every(({ marks }, i) => same(marks, (came[i] || { p: n.top }).p));
    };
    return (o) => {
      const near = (list) => { const l = list.filter((e) => e.label === o.label); return l.length ? l : list; };
      const to = near(news.filter((n) => fits(o, n))), olds = to.length > 1 ? near(lost.filter((e) => fits(e, to[0]))) : [o];
      return olds.length === to.length ? to[olds.indexOf(o)].x : null;
    };
  };

  // holdViews does for a scrolled box or a <details> what holdState does for
  // a field.
  const holdViews = () => {
    const face = (c) => [c.localName, mask(idOf(c)), c.getAttribute('class')].join(' ');
    const used = (el) => el.scrollTop || el.scrollLeft || (el.localName === 'details' && el.open !== copyOf.get(el).hasAttribute('open'));
    const views = [...document.body.querySelectorAll('*')].filter((el) => copyOf.has(el) && used(el));
    const faces = new Set(views.map((el) => face(copyOf.get(el))));
    const all = !views.length ? [] : [...document.body.querySelectorAll('*')].filter((el) => copyOf.has(el) && faces.has(face(copyOf.get(el)))).map((el) => ({
      el, used: views.includes(el), key: face(copyOf.get(el)), label: '', line: line(copyOf.get(el)), open: el.open, at: { top: el.scrollTop, left: el.scrollLeft, behavior: 'instant' },
    }));
    return () => {
      const lost = all.filter(({ el }) => !el.isConnected), heir = heirs(lost, '*', face, () => '');
      for (const v of lost.filter((v) => v.used)) {
        const to = heir(v);
        if (!to) continue;
        if (to.localName === 'details') to.open = v.open;
        to.scrollTo(v.at);
      }
    };
  };

  // holdTabs keeps the open tab open: a strip knows it by its number, which
  // an edit may have given to another tab, or to none.
  const holdTabs = () => {
    const TAB = '[role="tab"][data-cui-signal-set]';
    const open = (el) => el.getAttribute('aria-selected') === 'true';
    const was = [...document.querySelectorAll(TAB)].filter(open).map((el) => ({ el, list: el.closest('[role="tablist"]'), text: el.textContent }));
    return () => {
      for (const { list, text } of was.filter((w) => w.list?.isConnected)) {
        const tabs = [...list.querySelectorAll(TAB)], now = tabs.find(open);
        if (now?.textContent !== text) (tabs.find((el) => el.textContent === text) || (!now && tabs[0]))?.click?.();
      }
    };
  };

  // holdState notes each field's state and answers the function that puts it
  // back after the swap, in the field that took the place of a replaced one.
  // That one answers the names of the fields whose text found no place, of
  // those whose form or own value the server changed, and of those whose part
  // of the page now shows another record.
  const holdState = () => {
    const showViews = holdViews(), focused = document.activeElement;
    const given = (x) => (x.type === 'hidden' || TICK.test(x.type) || x.type === 'file' || x.localName === 'select' || unsteady.has(x.name) ? '' : (copyOf.get(x) || x).defaultValue);
    const fields = [...document.querySelectorAll(FIELDS)].map((x) => ({ x, typed: typedIn(x), form: x.form, value: x.value, checked: x.checked, files: x.files, partial: x.validity.badInput, picked: x.options && [...x.selectedOptions].map((o) => o.value) }));
    const matter = fields.filter((f) => f.typed || f.x === focused);
    if (matter.length) for (const f of fields) {
      const copy = copyOf.get(f.x) || f.x;
      Object.assign(f, { key: called(copy), label: labelled(copy), line: line(copy) });
    }
    for (const f of matter) Object.assign(f, { sends: target(f.x), given: given(f.x), head: headOf(copyOf.get(f.x) || f.x) });
    let at = [];
    try { at = [focused.selectionStart, focused.selectionEnd]; } catch (_) {}
    return () => {
      const heir = heirs(matter.some((f) => !f.x.isConnected) ? fields.filter((f) => !f.x.isConnected) : [], FIELDS, called, labelled);
      const dropped = [], cleared = [], disowned = [];
      // A field edited into what another beside it was is that other one now.
      const another = (f, to) => {
        const copy = copyOf.get(to) || to, key = called(copy), label = labelled(copy);
        if (key === f.key && label === f.label) return false;
        const named = label !== f.label && label.trim();
        return (TICK.test(to.type) && key !== f.key) || fields.some((o) => o !== f && (named || o.key === key) && o.label === label && o.line[0]?.p === f.line[0]?.p);
      };
      const renumbered = (f, to) => { const now = headOf(copyOf.get(to) || to); return shape(now) === shape(f.head) && !alike(now, f.head); };
      const judge = (f) => {
        const kept = f.x.isConnected, to = kept ? f.x : heir(f);
        if (!to) return [dropped];
        const sends = target(to);
        if (f.sends.some((s) => !sends.includes(s))) return [cleared, to, kept && to.form === f.form && to.form];
        if (given(to) !== f.given) return [cleared, to];
        if (another(f, to) || renumbered(f, to) || !f.line.every(({ p, marks }) => !inPage(p) || same(marks, p))) return [disowned, to];
        return restore(to, f) ? [null, to] : [dropped, to];
      };
      const verdicts = matter.map((f) => [f, ...(f.typed ? judge(f) : [null, f.x.isConnected ? f.x : heir(f)])]);
      for (const [f, list, to, form] of verdicts) {
        if (list && f.x.type !== 'hidden') list.push(f.x.name || f.x.id || f.x.localName);
        if (list && list !== dropped && f.x.isConnected) reset(to, form);
        if (f.x === focused && to && to !== f.x) {
          to.focus({ preventScroll: true });
          try { to.setSelectionRange(...at); } catch (_) {}
        }
      }
      if (focused?.id && !focused.isConnected && !focused.matches(FIELDS)) document.getElementById(focused.id)?.focus({ preventScroll: true });
      showViews();
      return { dropped, cleared, disowned };
    };
  };

  // The head is a list of facts, not a tree: a meta is found by its name.
  const patchHead = (a, b) => {
    const facts = (head) => [...head.querySelectorAll('meta:not([http-equiv]), link:not([rel~="stylesheet"], [rel~="preload"], [rel~="prefetch"], [rel~="modulepreload"])')];
    const metaKey = (n) => n.localName === 'meta' && ['name', 'property', 'media'].map((k) => n.getAttribute(k) || '').join(' ').trim();
    const was = facts(a), now = facts(b), is = facts(document.head);
    const olds = new Set(was.map((n) => n.outerHTML)), news = new Set(now.map((n) => n.outerHTML));
    const kept = new Set(now.map(metaKey).filter(Boolean));
    for (const n of now) {
      if (olds.has(n.outerHTML)) continue;
      const key = metaKey(n), live = key && is.find((x) => metaKey(x) === key);
      if (live) live.setAttribute('content', n.getAttribute('content') || '');
      else document.head.append(document.importNode(n, true));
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

  // served holds the address the server gave a link the swap made.
  const served = new WeakMap();
  const hrefOf = (l) => served.get(l) || l.getAttribute('href') || '';
  const absolute = (href) => new URL(href, location.href).href;
  const untag = (href) => href.replace(/[?&]dev=\d+$/, '');
  const tagged = (url, build) => url + (url.includes('?') ? '&' : '?') + 'dev=' + build;

  // swapSheets links every changed stylesheet next to the one it replaces and
  // waits for all of them. It answers drop, which removes the old ones, and
  // undo, which goes back to them.
  const swapSheets = async (prior, next, edited) => {
    const catalog = window.__gofastr_catalog, made = [], undos = [];
    const undo = () => {
      made.forEach((l) => l.remove());
      undos.forEach((f) => f());
      window.__gofastr_catalog = catalog;
    };
    try {
      const { old, waits } = await linkSheets(prior, next, edited, made, undos);
      if ((await Promise.all(waits)).includes(false)) {
        await appAnswers();
        full('a stylesheet of the new build did not load');
      }
      return { undo, drop: () => old.forEach((el) => el.remove()) };
    } catch (err) {
      undo();
      throw err;
    }
  };

  const linkSheets = async (prior, next, edited, made, undos) => {
    const G = runtime(), old = [], waits = [];
    const isApp = (l) => l.id === 'cui-app-css';
    const hosts = (doc) => [...doc.querySelectorAll('link[rel~="stylesheet"]')].filter((l) => !isApp(l) && !l.dataset.cuiStyle && !l.dataset.cuiBundle);
    // The new link is the old one, with what the page set on it, at href;
    // was and now bring what the edit changed on it.
    const swapLink = (el, href, was, now) => {
      const id = el.id, l = el.localName === 'link' ? el.cloneNode() : document.createElement('link');
      if (el.localName !== 'link') { l.id = id; l.rel = 'stylesheet'; }
      for (const name of was ? changed(was, now) : []) now.hasAttribute(name) ? l.setAttribute(name, now.getAttribute(name)) : l.removeAttribute(name);
      l.setAttribute('href', href);
      served.set(l, now ? now.getAttribute('href') : hrefOf(el));
      undos.push(() => { if (id) el.id = id; });
      el.removeAttribute('id');
      el.after(l);
      old.push(el);
      made.push(l);
      // A disabled link is not fetched, so it never says that it loaded.
      if (!l.disabled) waits.push(loaded(l).then((ok) => { if (el.sheet && l.sheet) l.sheet.disabled = el.sheet.disabled; return ok; }));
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
    was.forEach((l, i) => {
      const at = live.findIndex((x) => hrefOf(x) === l.getAttribute('href')), el = at < 0 ? null : live.splice(at, 1)[0];
      if (!changed(l, now[i]).length) return;
      if (!el) full('the page has changed its stylesheet links');
      const href = now[i].getAttribute('href'), url = absolute(href);
      swapLink(el, edited.includes(url) ? tagged(url, next.build) : href, l, now[i]);
    });
    for (const url of edited) {
      for (const el of sheetLinks()) if (!old.includes(el) && !made.includes(el) && untag(el.href) === url) swapLink(el, tagged(url, next.build));
    }

    const edits = (name) => own(prior.catalog, name)?.version !== own(next.catalog, name)?.version;
    if (prior.adopted.some(edits) && prior.sheet !== await adoptedText(prior.adopted)) {
      full('CSS that arrived with a page change was edited');
    }
    window.__gofastr_catalog = next.catalog;
    const names = new Set();
    for (const el of sheets().filter((x) => sheetNames(x).some(edits))) {
      sheetNames(el).forEach((name) => names.add(name));
      old.push(el);
      for (const a of ['data-cui-style', 'data-cui-bundle', 'data-cui-bundle-href']) {
        const v = el.getAttribute(a);
        if (v === null) continue;
        undos.push(() => el.setAttribute(a, v));
        el.removeAttribute(a);
      }
    }
    const linked = new Set(sheetLinks());
    for (const name of names) G._pendingLinks.delete(name);
    undos.push(() => { for (const name of names) { G._pendingLinks.add(name); G._sheetLinks.delete(name); } });
    if (names.size) G._loadBundleCSS([...names]);
    waits.push(G._cssReady(next.doc.body));
    for (const l of sheetLinks()) if (!linked.has(l)) { made.push(l); waits.push(loaded(l)); }
    return { old, waits };
  };

  // What a page loads from an address that does not say when its content
  // changed: a sum of each build's answer is kept and compared. from is the
  // build the page has the asset from.
  const assets = new Map();
  const readAsset = async (url, cache) => {
    const r = await ask(url, { cache }), bytes = r.ok ? new Uint8Array(await r.arrayBuffer()) : [];
    let sum = r.status;
    for (const byte of bytes) sum = Math.imul(sum ^ byte, 16777619);
    return { sum: sum + ' ' + bytes.length, build: buildOf(r) };
  };
  // The browser lists a preload, an SVG <use> and a poster under other types.
  const LOADS = 'link[rel~="modulepreload"], link[rel~="preload"]:is([as="image"], [as="script"], [as="font"], [as="style"]), use, [poster]';
  const loads = (url) => [...document.querySelectorAll(LOADS)].some((el) => ['href', 'xlink:href', 'poster'].some((a) => el.hasAttribute(a) && absolute(el.getAttribute(a)).split('#')[0] === url));
  const track = (e) => {
    const url = new URL(untag(e.name).split('#')[0]), type = e.initiatorType, ours = url.pathname.startsWith('/__gofastr/');
    const sheet = type === 'link' && sheetLinks().some((l) => untag(l.href) === url.href);
    if (url.origin !== location.origin || assets.has(url.href) || !(sheet || /^(script|css|img|image|input|object)$/.test(type) || loads(url.href))) return;
    if (ours && (type !== 'script' || url.searchParams.has('v'))) return;
    const from = e.serverTiming?.find((s) => s.name === 'gofastr-build')?.description;
    assets.set(url.href, { sheet, from, was: readAsset(url.href, 'force-cache').catch(() => null) });
  };

  const readAssets = async (build) => {
    const edited = [];
    await Promise.all([...assets].map(async ([url, asset]) => {
      if (asset.sheet && !sheetLinks().some((l) => untag(l.href) === url)) return void assets.delete(url);
      const was = await asset.was, now = await readAsset(url, 'reload').catch(() => null);
      if (!now) {
        await appAnswers();
        // One the tab could never read, such as a redirect to a file store or
        // an address that an extension blocks, says nothing about the build.
        if (was) full(new URL(url).pathname + ' could not be read');
        return;
      }
      // The tab first read it after the restart, so the page may show another.
      const unsure = was?.build === build && asset.from !== build;
      if (now.sum === was?.sum && !unsure) return;
      if (asset.sheet) edited.push([url, now]);
      else if (unsure) full(new URL(url).pathname + ' may have changed');
      // One that differs again was drawn for the request, not edited.
      else if ((await readAsset(url, 'reload')).sum === now.sum) full(new URL(url).pathname + ' changed');
    }));
    return edited;
  };

  // ---- Open widgets: panels and dialogs whose markup is not in the page

  const panels = new Map();
  document.addEventListener('fui:widget-open', async ({ detail: { name, root } }) => {
    if (!swapOn || copyOf.has(root)) return;
    const G = runtime(), html = own(G._chromeCache, name + '\0' + (own(G._widgets, name)?.ctx || '')), copy = record(root);
    panels.delete(name);
    if (!html) return;
    try {
      const doc = G._parseDoc(await html);
      forget();
      pair(doc.body.firstElementChild, copy);
      panels.set(name, { root, doc });
    } catch (_) {}
  });

  const readPanels = async (prior, next) => {
    const G = runtime(), out = [];
    const list = await ask(G._lp('/__gofastr/widgets') + '?page=' + encodeURIComponent(G._unlocalize(location.pathname)),
      { headers: { 'X-Gofastr-Widget-Discovery': '1' } }).then((r) => (r.ok && !r.redirected ? r.json().then((l) => l || []) : null));
    for (const [name, { cfg, ctx, root }] of Object.entries(G._widgets || {})) {
      const entry = list?.find((e) => e.cfg.name === name);
      if (JSON.stringify(entry?.cfg) !== JSON.stringify(cfg)) full('the open ' + name + ' widget is set up differently');
      if (prior.doc.querySelector(widgetSel(name))) {
        if (!next.doc.querySelector(widgetSel(name))) full('the open ' + name + ' widget left the page');
        continue;
      }
      const was = panels.get(name);
      if (was?.root !== root) full('the open ' + name + ' widget has nothing to compare with');
      const path = cfg.chromePath || '/core-ui/widget/' + name + '/chrome';
      const read = async () => G._parseDoc(await getText(G._lp(ctx ? path + (path.includes('?') ? '&' : '?') + 'ctx=' + encodeURIComponent(ctx) : path), 'no-store'));
      const doc = await read();
      await learnDrawn(doc, read);
      out.push({ name, root, was: was.doc, now: doc });
    }
    return { list, open: out };
  };

  // redrawn lists the regions that show an answer the server gave after the
  // page loaded.
  const redrawn = () => [...document.querySelectorAll('[data-cui-signal-mode="html"], [data-cui-push][data-island]')]
    .filter((el) => copyOf.has(el) && kids(copyOf.get(el)).concat(kids(el)).some((n) => (liveOf.get(n) || n).parentNode !== el || !(liveOf.has(n) || copyOf.has(n))));

  // ---- The swap

  const swap = async (next) => {
    const t0 = performance.now(), G = runtime(), prior = base;
    if (!prior) full(missing);
    if (!next.ok) full('the new build redirects this page or answers it with an error');
    if (!next.build) full(UNNAMED);
    if (next.url !== prior.url) full('the address changed');
    if (prior.policy !== next.policy) full('the page\'s security headers changed');
    noteIds(next.doc);
    if (G._interceptOpen?.()) full('a page is open over another one');
    if (prior.scripts.join('\n') !== next.scripts.join('\n')) full('the page\'s scripts changed');
    if (prior.wiring !== next.wiring) full('the routes, actions or runtime modules changed');
    if (prior.styles !== next.styles) full('a <style> in the head changed');
    for (const id of new Set([...prior.data.keys(), ...next.data.keys()])) {
      const was = prior.data.get(id), now = next.data.get(id);
      if (id.startsWith('#gofastr-signals')) continue;
      if (was === undefined || now === undefined || !alike(was, now)) full('the data in script ' + id + ' changed');
    }
    const edited = await readAssets(next.build);
    drawn.clear();
    await learnDrawn(next.doc, async () => (await readPage()).doc);
    const { list, open } = await readPanels(prior, next);
    const sheets = await swapSheets(prior, next, edited.map(([url]) => url)), ops = [];
    try {
      if (base !== prior || here() !== prior.url) full('the page moved on while the swap was loading');
      forget();
      aliases = new Map(); fresh = new Set(); near = new Set(); taken = new Set(); redone = new Set();
      for (const p of open) noteIds(p.now);
      planAttrs(prior.doc.documentElement, next.doc.documentElement, copyOf.get(document.documentElement), ops);
      plan(prior.doc.body, next.doc.body, ops);
      for (const p of open) plan(p.was.body.firstElementChild, p.now.body.firstElementChild, ops);
      checkRegions();
    } catch (err) {
      sheets.undo();
      throw err;
    }
    const settle = holdState(), openTabs = holdTabs();
    ops.forEach((op) => op());
    forget();
    openTabs();
    patchHead(prior.doc.head, next.doc.head);
    patchSignals(seed(prior.doc), seed(next.doc));
    sheets.drop();
    const { dropped, cleared, disowned } = settle();
    for (const p of open) panels.set(p.name, { root: p.root, doc: p.now });
    for (const [url, now] of edited) assets.get(url).was = now;
    shown = next.build;
    const mine = base = { ...next, adopted: prior.adopted, sheet: null };
    forget();

    // Screens and panels the page kept from the old build are asked for again.
    G.invalidate?.('*');
    if (G._chromeCache) G._chromeCache = {};
    // Not _catalogPass: it closes a panel whose deep link the URL lacks. A
    // panel the last build had and the page does not show was closed here.
    if (list?.length) await G.loadModule('widgets');
    for (const name of list ? Object.keys(G._widgetCatalog || {}) : []) {
      if (!list.some((e) => e.cfg.name === name)) delete G._widgetCatalog[name];
    }
    for (const item of list || []) {
      const known = hasOwn(G._widgetCatalog, item.cfg.name);
      (G._widgetCatalog ||= {})[item.cfg.name] = item;
      if (!item.hidden && !known) G._mountByName(item.cfg.name);
    }
    mine.sheet = await adoptedText(prior.adopted);
    console.info('[gofastr] swapped the new build in, ' + Math.round(performance.now() - t0) + ' ms');
    if (cleared.length) console.warn('[gofastr] cleared what you had typed, since an address or a value that the server puts in its form changed: ' + cleared.join(', '));
    if (disowned.length) console.warn('[gofastr] cleared what you had typed, since the part around it now shows something else: ' + disowned.join(', '));
    if (dropped.length) console.warn('[gofastr] the edit replaced a field you had typed in: ' + dropped.join(', '));
    const old = redrawn();
    if (old.length) console.info('[gofastr] still from the last build, until the server sends it again: ' + old.map(spot).join(', '));
  };

  // ---- A build that failed

  let failure = null;
  // opened holds the dialogs and popovers in the order they last opened. A
  // dialog says so by its attribute, a popover by an event.
  const opened = [...document.querySelectorAll('dialog, [popover]')];
  const opens = (el) => {
    if (opened.includes(el)) opened.splice(opened.indexOf(el), 1);
    opened.push(el);
  };
  new MutationObserver((l) => l.forEach(({ target }) => opens(target)))
    .observe(document, { subtree: true, attributeFilter: ['open'] });
  document.addEventListener('beforetoggle', ({ target: el, newState }) => { if (newState === 'open') opens(el); }, true);
  const css = (el, props) => { for (const k in props) el.style.setProperty(k, props[k]); return el; };
  const elem = (tag, props, text) => {
    const el = css(document.createElement(tag), props);
    if (text != null) el.textContent = text;
    return el;
  };

  // Outside the top modal dialog everything is inert, so the report goes
  // inside it, and it re-enters the top layer above whatever opened last.
  const raise = () => {
    if (!failure) return;
    const top = opened.findLast((el) => el.matches('dialog:modal')) || document.documentElement;
    // Inside an open popover, a click on the report does not close it.
    const parent = opened.findLast((el) => popped(el) && el.popover !== 'manual' && top.contains(el)) || top;
    if (failure.parentNode !== parent) parent.append(failure);
    if (!failure.showPopover) return;
    if (failure.matches(':popover-open')) failure.hidePopover();
    failure.showPopover();
  };
  // A script may take out the dialog that the report is in.
  const left = new MutationObserver(() => { if (failure && !failure.isConnected) raise(); });
  let from = null;
  const hideFailure = () => {
    if (!failure) return;
    left.disconnect();
    const back = document.activeElement === failure && from;
    failure.remove();
    failure = null;
    if (back) back.focus({ preventScroll: true });
  };
  const showFailure = (doc) => {
    hideFailure();
    const text = (sel) => doc.querySelector(sel)?.textContent.trim() || '';
    failure = css(document.createElement('fui-dev-failure'), {
      position: 'fixed', inset: 'auto 0 0 0', width: 'auto', 'max-width': 'none', margin: '0', padding: '0',
      border: '0', 'border-top': '3px solid #f87171', 'z-index': '2147483647', background: '#18181b', color: '#fafafa',
    });
    failure.setAttribute('popover', 'manual');
    failure.setAttribute('role', 'alert');
    // A modal's Tab containment counts the host as a stop; focus goes on in.
    failure.tabIndex = 0;
    const root = failure.attachShadow({ mode: 'open', delegatesFocus: true });
    failure.addEventListener('focusin', (e) => { from = e.relatedTarget || from; });
    // Nothing outside takes a press on the report for a press outside itself,
    // and only the output takes focus from the page.
    failure.addEventListener('click', (e) => e.stopPropagation());
    failure.addEventListener('mousedown', (e) => { if (!e.composedPath().some((n) => n.localName === 'pre')) e.preventDefault(); });
    const bar = elem('div', { display: 'flex', gap: '16px', 'align-items': 'center', 'justify-content': 'space-between', padding: '12px 16px 0' });
    const hide = elem('button', {
      font: '13px/1 system-ui, sans-serif', padding: '8px 12px', color: '#fafafa', background: '#3f3f46', border: '0', 'border-radius': '6px', cursor: 'pointer',
    }, 'Hide');
    hide.type = 'button';
    hide.addEventListener('click', hideFailure);
    bar.append(elem('strong', { font: '600 15px/1.4 system-ui, sans-serif', color: '#fca5a5' }, text('h1')), hide);
    bar.firstChild.id = 'title';
    root.append(bar, elem('p', { margin: '4px 16px 12px', font: '13px/1.5 system-ui, sans-serif' }, text('main p')));
    if (text('pre')) {
      const pre = elem('pre', {
        margin: '0', padding: '12px 16px', 'max-height': '40vh', overflow: 'auto', 'white-space': 'pre-wrap', 'overflow-wrap': 'anywhere',
        background: '#09090b', font: '13px/1.5 ui-monospace, SFMono-Regular, Menlo, monospace',
      }, text('pre'));
      pre.tabIndex = 0;
      pre.setAttribute('role', 'region');
      pre.setAttribute('aria-labelledby', 'title');
      root.append(pre);
    }
    raise();
    left.observe(document, { childList: true, subtree: true });
  };
  const raiseSoon = (e) => { if (failure && e.target !== failure) setTimeout(raise); };
  // Ahead of the runtime, whose modals wrap Tab and close on Escape.
  window.addEventListener('keydown', (e) => {
    if (!failure || document.activeElement !== failure || !/^(Tab|Escape)$/.test(e.key)) return;
    const stops = [...failure.shadowRoot.querySelectorAll('button, pre')];
    const to = stops[stops.indexOf(failure.shadowRoot.activeElement) + (e.shiftKey ? -1 : 1)];
    if (e.key === 'Tab' && !to) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    if (e.key === 'Tab') to.focus(); else hideFailure();
  }, true);
  document.addEventListener('toggle', raiseSoon, true);
  document.addEventListener('close', raiseSoon, true);
  document.addEventListener('fui:widget-open', raiseSoon);
  document.addEventListener('fui:widget-close', raiseSoon);

  // ---- The stream

  // change answers true when what the page is to show is still to come.
  const change = async (build) => {
    if (build === shown) return;
    if (!swapOn) return reload(build, 'the app restarted');
    if (!runtime()?._parseDoc) return reload(build, 'this page does not run the GoFastr runtime');
    let next;
    try { next = await readPage(); } catch (err) { return failed(build, err); }
    if (next.phase === 'building') return true;
    if (next.phase) return showFailure(next.doc);
    if (next.build === shown) return;
    hideFailure();
    try { await swap(next); } catch (err) { return failed(build, err); }
  };
  // The app may be gone again already: then its next ready event brings the
  // change. While the same build answers, no such event comes.
  const failed = async (build, err) => {
    if (err instanceof Gone && buildOf(await appAnswers().catch(() => new Response())) !== build) return true;
    reload(build, err.message || 'a request of the swap failed');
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
    if (!heard && swapOn) new PerformanceObserver((l) => l.getEntries().forEach(track)).observe({ type: 'resource', buffered: true });
    heard = true;
    shown ??= build;
    if (build !== shown) return then(async () => { waiting = await change(build) === true; });
    waiting = false;
    if (!base) stale();
  }), { down: () => { waiting = true; } });

  let at = here();
  given();
  window.addEventListener('gofastr:navigate', ({ detail }) => { given(detail?.root); stale(); });
  window.navigation?.addEventListener('currententrychange', () => {
    if (here() === at) return;
    at = here();
    stale();
  });
};
