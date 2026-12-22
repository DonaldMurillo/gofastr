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

  // reload runs once per build and address: two servers behind one address, or
  // a cache that keeps answering with an old page, would otherwise reload
  // forever. It answers whether it does.
  const reload = (build, why) => {
    const builds = note().builds || [], once = build + ' ' + here();
    if (builds.includes(once)) {
      console.warn('[gofastr] the page still comes from another build after a reload, so this tab stays as it is');
      return false;
    }
    writeNote({ builds: [...builds, once].slice(-20), why });
    location.reload();
    return true;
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
  // An app that stops can cut off an answer in the middle of its body too.
  const unread = (url) => () => { throw new Gone(url + ' could not be read'); };
  const request = (url, init) => hostFetch(address(url), init).catch(unread(url));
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
    return r.text().catch(unread(url));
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
    const text = await r.text().catch(unread(url));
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
      odd = new WeakMap();
      learnCounters(page.doc);
      forget();
      pair(page.doc.body, copyOf.get(document.body));
      if (navigated) sentAttrs(page.doc.body);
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
  const stem = (s) => s.replace(/-(?=\w*\d|[a-z]{1,2}$)[0-9a-z]+$/, '-*');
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

  // What the page says, and where it links and sends, may hold an id too, of
  // a record. So only an attribute that can point at an element is masked.
  const pictures = (style) => (/url\([^)]*\)/gi.test(style) ? style.match(/url\([^)]*\)/gi).join() : '');
  // An attribute of the app does when it names one the last render counted.
  const refers = (name, v) => name === 'id' || (OWN.test(name) && !RECORD.test(name) && minted.has(v.replace(/^#/, ''))) || (/href$/.test(name) ? v[0] === '#'
    : !(SAYS.test(name) || SENDS.test(name) || KEYS.test(name) || name === 'value'));
  const maskIn = (name, v) => (counted && v !== null && refers(name, v) ? mask(v) : v);
  const changed = (a, b) => [...new Set([...a.getAttributeNames(), ...b.getAttributeNames()])]
    .filter((name) => maskIn(name, a.getAttribute(name)) !== maskIn(name, b.getAttribute(name)));
  const sameId = (x, y) => mask(idOf(x)) === mask(idOf(y));

  // What was worked out about a node holds until its tree changes.
  let prints, words, masked, sayings, groups, parts, aparts;
  const forget = () => { [prints, words, masked, sayings, groups, parts, aparts] = Array.from({ length: 7 }, () => new WeakMap()); };
  forget();
  const once = (map, k, f) => {
    let v = map.get(k);
    if (v === undefined) map.set(k, v = f(k));
    return v;
  };
  const maskAll = (root) => {
    for (const el of root.querySelectorAll?.('*') || []) {
      for (const name of el.getAttributeNames()) {
        const v = el.getAttribute(name), m = maskIn(name, v);
        if (m !== v) el.setAttribute(name, m);
      }
      if (el.content) maskAll(el.content);
    }
    return root;
  };
  // bare answers the element, or a copy of it with every count hidden.
  const bare = (n) => {
    if (!counted || n.nodeType !== 1) return n;
    if (!masked.has(n)) {
      let top = n;
      while (top.parentNode) top = top.parentNode;
      const twin = inert.createElement('div');
      for (const k of top.nodeType === 1 ? [top] : top.childNodes) if (k.nodeType === 1) both(k, twin.appendChild(inert.importNode(k, true)), (x, y) => masked.set(x, y));
      maskAll(twin);
    }
    return masked.get(n);
  };
  const print = (n) => once(prints, n, () => (n.nodeType === 1 ? bare(n).outerHTML : 'text ' + n.data));
  const said = (n) => once(words, n, () => shape(n.textContent.trim()));

  // ---- Which record a part of the page is about

  const FIELDS = 'input, select, textarea';
  const ROW = 'li, tr, article, [role="row"], [role="listitem"], [role="option"], [role="article"]';
  const USES = 'a, button, form, ' + FIELDS + ', [data-cui-rpc]';
  const TICK = /^(?:checkbox|radio)$/, PRESS = /^(?:submit|button|reset|image)$/;
  const SAYS = /^(?:alt|title|aria-label|placeholder)$/;
  const SENDS = /^(?:(?:form)?(?:action|method)|data-cui-rpc(?:-method|-body)?|data-param-.*)$/;
  const OWN = /^data-(?!cui-|hui-|fui-)/, RECORD = /^data-(?!cui-|hui-|fui-)(?:.*-)?(?:id|key|slug)$/;
  const KEYS = /^(?:id|name|href|src|srcset|poster|data|action|formaction|style|data-cui-rpc|data-param-.*|data-(?!cui-|hui-|fui-).*)$/;

  // odd names, for a node, the attributes that every render draws anew, or
  // 'text'. A node of a render also has those of its copy.
  let odd = new WeakMap();
  const isOdd = (n, name) => !!(odd.get(n)?.has(name) || odd.get(link.get(n))?.has(name));
  const markOdd = (n, name) => { if (!odd.has(n)) odd.set(n, new Set()); odd.get(n).add(name); };

  // says lists the words and the keys of a part: addresses, ids, names and
  // values. How long ago something was changes by itself.
  const AGO = /\b(?:just now|yesterday|\d+\s*[a-z]+ ago)\b/gi;
  const split = (s) => { const t = s.replace(AGO, ' ').trim(); return t.match(/[\p{L}\p{N}]+/gu) || (t ? [t] : []); };
  const says = (el) => once(sayings, el, () => {
    const out = [];
    const add = (kind, v) => { for (const w of split(v)) out.push(kind + ' ' + w); };
    for (const n of nodes(el)) {
      if (n.nodeType === 3) {
        if (!n.parentNode.closest('select, textarea, time') && !isOdd(n, 'text')) add('', n.data);
        continue;
      }
      for (const name of n.getAttributeNames().filter((k) => !isOdd(n, k))) {
        const v = n.getAttribute(name);
        if (SAYS.test(name)) add('', v);
        else if (KEYS.test(name)) add(name, name === 'style' ? pictures(v) : maskIn(name, v));
      }
      const value = n.localName === 'textarea' ? n.textContent : n.getAttribute('value');
      if (!value || !n.matches(FIELDS + ', button') || isOdd(n, 'value')) continue;
      add(n.type === 'hidden' || TICK.test(n.type) || PRESS.test(n.type) ? 'value' : '', value);
    }
    return out;
  });

  const tells = (el) => says(el).join();

  // A field's key is what the app calls it, and for a box to tick also what
  // it stands for. Its caption is what the user reads for it.
  const kindOf = (x) => (/^(?:text|email|tel|url|search)$/.test(x.type) ? 'text' : x.type);
  const called = (x) => JSON.stringify([kindOf(x), x.name || '', mask(idOf(x)), TICK.test(x.type) ? x.getAttribute('value') : '']);
  const textIn = (el) => nodes(el).filter((n) => n.nodeType === 3 && !n.parentNode.closest('select, textarea') && !isOdd(n, 'text')).map((n) => n.data).join(' ').trim();
  const caption = (x) => {
    const label = x.getAttribute('aria-label') || [...(x.labels || [])].map(textIn).join(' ') || x.getAttribute('placeholder') || x.getAttribute('title');
    if (label) return label;
    // Without a label, it is the text before the field, or before what the
    // field is in.
    const cell = x.closest('td'), head = cell && cell.closest('table').rows[0]?.cells[cell.cellIndex];
    if (head?.localName === 'th') return textIn(head);
    for (const n of x.parentNode?.matches?.('form, fieldset, main, body, ' + ROW) ? [x] : [x, x.parentNode]) {
      for (let p = n?.previousSibling; p; p = p.previousSibling) {
        if (p.nodeType === 1 && (p.matches(FIELDS) || p.querySelector(FIELDS))) return '';
        const t = p.nodeType === 1 ? textIn(p) : p.nodeType === 3 ? p.data.trim() : '';
        if (t) return t;
      }
    }
    return '';
  };

  // A part is a row, or one of several cards or the like that are built much
  // the same and hold something to use. bones counts the tags in it, up to
  // most: of two tickets, one has many comments and the other none.
  const bones = (el, most) => { const tags = new Map(); for (const x of el.querySelectorAll('*')) tags.set(x.localName, Math.min((tags.get(x.localName) || 0) + 1, most)); return tags; };
  const twinned = (el, other) => {
    const most = el.classList.length ? 1 : Infinity;
    const mine = bones(el, most), its = bones(other, most), count = (tags) => [...tags.values()].reduce((x, y) => x + y, 0);
    return 2 * [...mine].reduce((n, [tag, times]) => n + Math.min(times, its.get(tag) || 0), 0) >= Math.max(count(mine), count(its));
  };
  const groupOf = (el) => {
    const all = once(groups, el.parentNode, () => new Map()), row = el.matches(ROW);
    const kind = el.nodeName + (row ? '' : ' ' + (el.getAttribute('class') || ''));
    if (!all.has(kind)) all.set(kind, kids(el.parentNode).filter((k) => k.nodeName === el.nodeName && (row || [...el.classList].some((c) => k.classList.contains(c)) || !(el.classList.length || k.classList.length))));
    return all.get(kind);
  };
  const isPart = (el) => {
    if (el.parentNode?.nodeType !== 1) return false;
    const group = groupOf(el);
    if (el.matches(ROW)) return group.length > 1 || !el.matches('article, [role="article"]');
    return !!el.querySelector(USES) && group.some((x) => x !== el && twinned(el, x));
  };

  const within = (few, many) => { for (const t of few) if (!many.has(t)) return false; return true; };
  // tell gathers what tells an element from those beside it. A <dd> belongs
  // to the <dt> before it.
  const wordsOf = (el) => {
    let dt = el.nodeName === 'DD' && el.previousElementSibling;
    while (dt && dt.nodeName === 'DD') dt = dt.previousElementSibling;
    return dt ? [...says(dt), ...says(el)] : says(el);
  };
  const keyOf = (x) => (x.name || idOf(x)) + (TICK.test(x.type) ? '=' + x.getAttribute('value') : '');
  const fieldsOf = (el) => [...el.querySelectorAll(FIELDS)].filter((x) => x.type !== 'hidden' && !PRESS.test(x.type) && keyOf(x)).map(keyOf);
  const built = (el) => nodes(el).map((n) => n.nodeName) + ' ' + fieldsOf(el).map(shape);
  // leadsOf ties each row that goes on about the record of a row before it to
  // that row, since it says nothing of its own but the names of its fields.
  // One built like that row is a record too, and column headings are none.
  const leadsOf = (group, tokens) => {
    const leads = new Map(), shapes = group.map(built), times = (i) => shapes.filter((s) => s === shapes[i]).length;
    let head = -1;
    group.forEach((x, i) => {
      if (head >= 0 && shapes[i] !== shapes[head] && !wordsOf(x).some((t) => tokens.get(t) === 1 && !/^(?:name|id) /.test(t))) leads.set(x, group[head]);
      else head = x.querySelector('th') && !x.querySelector('td') && times(i) === 1 ? -1 : i;
    });
    return leads;
  };
  const tally = (lists) => { const out = new Map(); for (const list of lists) for (const t of new Set(list)) out.set(t, (out.get(t) || 0) + 1); return out; };
  const tell = (el) => once(parts, el, () => {
    const part = isPart(el), group = part ? groupOf(el) : [el];
    const all = once(groups, group, () => {
      // What a <dt> says counts once for all of its <dd>, and what the rows
      // of one record say counts once too.
      const words = (x) => (x.nodeName === 'DD' && x.previousElementSibling?.nodeName === 'DD' ? says(x) : wordsOf(x));
      const leads = leadsOf(group, tally(group.map(words))), records = new Map();
      for (const x of group) records.set(leads.get(x) || x, [...(records.get(leads.get(x)) || []), ...words(x)]);
      // The parts of a form have fields of their own each: their names tell
      // them apart, whatever the labels say.
      const names = tally(group.map((x) => fieldsOf(x).map(shape)));
      const mine = (x) => { const f = fieldsOf(x); return f.length > 0 && f.every((n) => names.get(shape(n)) === 1); };
      return { size: records.size, tokens: tally(records.values()), leads, mine, form: group.filter(mine).length > 1 };
    });
    const head = all.leads.get(el), list = [...(head ? wordsOf(head) : []), ...wordsOf(el)];
    return { part, all, seq: list.join('\n'), has: new Set(list), named: all.form && all.mine(el) ? fieldsOf(el) : [], own: new Map() };
  });
  // apart answers what x says and not every part beside it.
  const apart = (x) => once(aparts, x, () => [...tell(x).has].filter((t) => { const { tokens, size } = tell(x).all; return size < 2 || tokens.get(t) !== size; }));
  // ownTo answers what x alone says in its group, apart from what the edit
  // took out of, or put in, several parts at once.
  const ownTo = (x, y) => once(tell(x).own, tell(y).all, () => {
    const { all, has } = tell(x), other = tell(y).all.tokens;
    return new Set([...has].filter((t) => { const n = all.tokens.get(t) || 1; return n < 2 || (n < all.size && other.has(t)); }));
  });

  // ways tells whether x of the last build and y of the new one are about the
  // same record: 1 when y says all that is x's own, 2 the other way, 3 both.
  const ways = (x, y) => {
    const a = tell(x), b = tell(y), mine = ownTo(x, y), its = ownTo(y, x);
    const names = a.named.length ? new Set(fieldsOf(y)) : null;
    if (names && a.named.some((n) => names.has(n))) {
      const keys = (set) => new Set([...set].filter((t) => /^(?:value|data-)/.test(t)));
      return (within(a.named, names) || within(names, new Set(a.named))) && (within(keys(mine), b.has) || within(keys(its), a.has)) ? 3 : 0;
    }
    if (!mine.size && !its.size) return within(apart(x), b.has) || within(apart(y), a.has) ? 3 : 0;
    const fit = mine.size && its.size ? within(mine, b.has) + 2 * within(its, a.has) : 0;
    // Where nothing but words came or went, they are another name: Lamp XL
    // is not Lamp.
    const words = (list, has) => [...list].some((t) => t[0] === ' ' && !has.has(t));
    return fit && (words(mine, b.has) || words(its, a.has)) && built(x) === built(y) ? 0 : fit;
  };
  const same = (x, y) => [0, 1, 1, 2][ways(x, y)];

  // mates pairs each of xs with the one of ys that it fits best. When it fits
  // several, only those that show just the same count, and only when there
  // are as many of them on both sides.
  const mates = (xs, ys, fits, face) => {
    const to = new Map(), of = new Map(), out = new Map();
    const best = (list, fit) => { const marks = list.map((n) => +fit(n)), top = marks.reduce((a, b) => Math.max(a, b), 1); return list.filter((_, i) => marks[i] === top); };
    const fitting = (x) => once(to, x, () => best(ys, (y) => fits(x, y)));
    const fitted = (y) => once(of, y, () => best(xs, (x) => fits(x, y)));
    const twins = (x) => fitting(x).filter((y) => face(y) === face(x));
    const alike = (list) => list.every((n) => face(n) === face(list[0]));
    return (x) => once(out, x, () => {
      let list = twins(x), rivals;
      if (list.length) rivals = fitted(list[0]).filter((o) => face(o) === face(x));
      else {
        list = fitting(x).filter((y) => !fitted(y).some((o) => face(o) === face(y)));
        rivals = list.length ? fitted(list[0]).filter((o) => !twins(o).length) : [];
      }
      return list.length && list.length === rivals.length && alike(list) && alike(rivals) && list[rivals.indexOf(x)] || null;
    });
  };

  // equal also asks a part whether the one it belongs to is the same.
  const equal = (x, y) => print(x) === print(y) && (x.nodeType !== 1 || !tell(x).part || tell(x).seq === tell(y).seq);
  // renamed tells whether y names another record than x, in a data attribute
  // that both have and an element beside one of them has too.
  const renamed = (x, y) => x.getAttributeNames().some((n) => RECORD.test(n) && !isOdd(x, n) && y.hasAttribute(n) && x.getAttribute(n) !== y.getAttribute(n)
    && [x, y].some((el) => [el.previousElementSibling, el.nextElementSibling].some((o) => o?.hasAttribute(n))));
  const likeness = (x, y, mate, again) => {
    if (x.nodeName !== y.nodeName) return 0;
    if (equal(x, y)) return x.nodeType === 1 || x.data.trim() ? 100 : 1;
    if (x.nodeType !== 1) return 1;
    if (x.nodeName === 'OPTION' && x.value !== y.value) return 0;
    // A row of another record is drawn anew, since a script of the page may
    // have tied the old one to its record.
    const part = tell(x).part || tell(y).part;
    if ((part && mate(x) !== y) || (!again && renamed(x, y))) return 0;
    let n = part ? 32 : 2;
    if (x.matches(FIELDS)) {
      const reads = caption(x) === caption(y), one = called(x) === called(y);
      if (!one && (TICK.test(x.type) || !caption(x) || !reads)) return 0;
      n += (reads ? 40 : 0) + (one && (x.name || idOf(x)) ? 40 : 0);
    }
    if (idOf(x) && idOf(y)) return sameId(x, y) ? 60 : 1;
    if (x.getAttribute('class') === y.getAttribute('class')) n += 8;
    else if ([...x.classList].some((c) => y.classList.contains(c))) n += 5;
    const inside = fieldsOf(x).join();
    if (inside && inside === fieldsOf(y).join()) n += 20;
    for (const a of ['name', 'href', 'for', 'data-cui-comp']) {
      if (x.hasAttribute(a) && x.getAttribute(a) === y.getAttribute(a)) n += 10;
    }
    if (said(x) && said(x) === said(y)) n += 20;
    return n;
  };

  // align pairs two child lists in order, keeping the most alike pairs: the
  // answer's i-th entry is the index in ys that xs[i] became, or -1. Again
  // says that both are of one build.
  const align = (xs, ys, again) => {
    const out = xs.map(() => -1);
    let lo = 0, xe = xs.length, ye = ys.length;
    while (lo < xe && lo < ye && equal(xs[lo], ys[lo])) { out[lo] = lo; lo++; }
    while (xe > lo && ye > lo && equal(xs[xe - 1], ys[ye - 1])) out[--xe] = --ye;
    const h = xe - lo, w = ye - lo;
    // Too many pairs to weigh: those that say the same in the same place are
    // kept, and the rest is rendered again.
    if (h * w > 250000) {
      for (let i = lo; i < lo + Math.min(h, w); i++) {
        const [x, y] = [xs[i], ys[i]];
        if (x.nodeName === y.nodeName && x.textContent === y.textContent && (x.nodeType === 3 || !tell(x).part || same(x, y))) out[i] = i;
      }
      return out;
    }
    const isElement = (n) => n.nodeType === 1;
    const mate = mates(xs.slice(lo, xe).filter(isElement), ys.slice(lo, ye).filter(isElement),
      (x, y) => x.nodeName === y.nodeName && (tell(x).part || tell(y).part) && same(x, y), (n) => tell(n).seq);
    const sum = Array.from({ length: h + 1 }, () => new Float64Array(w + 1));
    const pair = Array.from({ length: h }, (_, i) => Float64Array.from({ length: w }, (_, j) => likeness(xs[lo + i], ys[lo + j], mate, again)));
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

  const redrew = (live, copy) => kids(copy).some((c) => liveOf.get(c)?.parentNode !== live);
  const refill = (copy, live) => copy.replaceChildren(...[...live.childNodes].map(record));

  // filled records the outlets that a navigation, or a part of the page that
  // came later, has filled.
  const filled = () => {
    for (const el of swapOn ? document.querySelectorAll('[data-cui-outlet], [data-cui-area]') : []) {
      const copy = copyOf.get(el);
      if (copy && (redrew(el, copy) || kids(el).some((k) => !copyOf.has(k)))) refill(copy, el);
    }
  };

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
    align(xs, ys, true).forEach((j, i) => {
      if (j < 0) return;
      const [x, y] = [xs[i], ys[j]];
      if (x.nodeType !== 1 || !idOf(x) || !idOf(y) || sameId(x, y)) pair(x, y);
    });
  };

  // unlike names what a render says otherwise than its copy, the render the
  // page was given: attributes, or 'text'. A client navigation moves the
  // class and the aria-current of a link, and a live region reports its own
  // changes. A style counts when it shows a picture.
  const nodes = (n) => [n, ...kids(n).flatMap(nodes)];
  const unlike = (a, b) => (a.nodeType === 1
    ? changed(a, b).filter((n) => (n === 'style' ? pictures(a.getAttribute(n) || '') !== pictures(b.getAttribute(n) || '') : !/^(?:class|nonce|aria-current|data-cui-live.*)$/.test(n)))
    : a.data === b.data ? [] : ['text']);

  // After a client navigation the copy also has what the modules wrote before
  // the client could look, and a kept layout what an earlier address showed:
  // role, aria-expanded, open. sentAttrs puts what the server says there, for
  // an attribute that does not tell which record it is.
  let navigated = false;
  const sentAttrs = (body) => {
    for (const a of nodes(body)) {
      const c = a.nodeType === 1 && link.get(a);
      for (const name of c ? unlike(a, c) : []) {
        if (KEYS.test(name) || SAYS.test(name) || SENDS.test(name) || name === 'value') continue;
        a.hasAttribute(name) ? c.setAttribute(name, a.getAttribute(name)) : c.removeAttribute(name);
      }
    }
  };

  // steady takes a third render of the build, which tells what every render
  // draws anew, such as a clock or a counted id, from what changed since the
  // page was loaded. The last build's render then says there what the page
  // was given, so the next build's is an edit.
  const steady = async (body) => {
    const copy = copyOf.get(document.body), root = copyOf.get(document.documentElement);
    const strays = () => nodes(body).filter((a) => link.has(a) && unlike(a, link.get(a)).length);
    // A region may hold more, or less, than it did.
    const regions = () => nodes(body).filter((a) => a.nodeType === 1 && a.matches(REGION) && link.has(a) && tells(a) !== tells(link.get(a)));
    let stray = strays();
    if (!stray.length && !families.size && !regions().length) return;
    // A clock that shows seconds has moved on by then.
    if (stray.length || regions().length) await new Promise((done) => setTimeout(done, 1100));
    // Another build's render will do: it draws the same parts anew.
    const page = await readPage(), third = page.ok ? page.doc : null;
    const again = newKinds(third ? idsOf(third) : [], idsOf(body), idsOf(root));
    if ([...families].some((f) => !again.has(f))) {
      for (const f of families) if (!again.has(f)) families.delete(f);
      maskFamilies(body, root);
      forget();
      nodes(body).forEach((a) => link.delete(a));
      pair(body, copy);
      stray = strays();
    }
    if (!third) return;
    const second = new Map(stray.map((a) => [link.get(a), a])), told = new Map(regions().map((a) => [link.get(a), tells(a)]));
    pair(third.body, copy);
    for (const b of nodes(third.body)) {
      const c = link.get(b), a = second.get(c);
      if (told.has(c) && told.get(c) !== tells(b)) markOdd(c, 'all');
      for (const name of a ? unlike(a, b) : []) {
        if (name === 'text') a.data = c.data;
        else if (c.hasAttribute(name)) a.setAttribute(name, c.getAttribute(name));
        else a.removeAttribute(name);
        markOdd(c, name);
      }
    }
    forget();
  };
  // A form's token is new in every render too.
  const hidden = (root) => [...root.querySelectorAll('input[type="hidden"]')];
  const sent = (h) => h.getAttribute('name') + '=' + h.getAttribute('value');
  const learnTokens = async (doc, read) => {
    if (!hidden(doc).length) return;
    const again = new Set(hidden(await read()).map(sent));
    for (const h of hidden(doc)) if (!again.has(sent(h))) markOdd(h, 'value');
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
  let aliases = new Map(), serial = 0;
  const localIds = (name, s) => (counted && s !== null && refers(name, s) ? s.replace(counted, (id) => {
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
        const value = x.getAttribute(name), now = localIds(name, value);
        if (now !== value) x.setAttribute(name, now);
      }
    }
    linkAll(n, record(el));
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
    became.set(x, y);
    if (!copy) return;
    link.set(y, copy);
    if (y.nodeType === 1 && live) standFor(idOf(y), idOf(live));
  });

  // near holds each node of the copy that an edit touches, and all it is in up
  // to <main>; taken those whose content is the new build's already; redone
  // those the page has drawn again.
  let near = new Set(), taken = new Set(), redone = new Set();
  // drawn holds those that showed the new build before the tab swapped it in.
  const drawn = new WeakSet();
  // became ties each node of the last build's render to what the new build
  // makes of it, where the element stays in the page.
  let became = new Map();
  const touch = (copy) => { for (let c = copy; c && !near.has(c); c = c.localName === 'main' ? null : c.parentNode) near.add(c); };

  // retie takes nodes the page drew again, the same, for the ones it was sent.
  const retie = (live, copy) => { if (redrew(live, copy) && live.innerHTML === copy.innerHTML) tie(live, copy); };

  // What an edit says is about the record the page shows around it, and that
  // may be named anywhere up to the region the edit is in. So all of it must
  // be what the last build renders and the server sent; only a part the page
  // took out may be missing. A region changes on its own, and answers for the
  // edits in it. PAINTED is what a component's module writes in, and what the
  // user types in outside a field.
  const REGION = 'main, [data-cui-outlet], [data-cui-area], [data-cui-widget], [data-island], [data-cui-poll], [data-cui-live], [data-cui-live-field], [data-cui-signal]:not([data-cui-signal-mode="attr"])';
  const READOUT = 'output, [role="status"], [role="alert"], [role="log"], [role="timer"], [aria-live]';
  const PAINTED = READOUT + ', [data-cui-comp="cui-sheet-pill"], [data-hui-resizable-size], [data-hui-reveal], [data-hui-drop-list], [data-hui-tag-input-list], [contenteditable]';
  const NAMES = /^(?:id|href|src|srcset|poster|data|alt|title)$/;
  const ADDED = /^(?:href|src|srcset|action|formaction|data-cui-rpc)$/;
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
    const placed = (l) => (l.nodeType === 1 && l.matches(LAYER)) || (copyOf.has(l) && !lost.length && live.closest('dialog, [popover]'));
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
      const differs = (name) => name !== boundAttr(c) && l.getAttribute(name) !== c.getAttribute(name);
      if (c.getAttributeNames().some((name) => (NAMES.test(name) || RECORD.test(name) || SENDS.test(name)) && differs(name)) || l.getAttributeNames().some((name) => ADDED.test(name) && differs(name))) clash(spot(l));
      if (pictures(l.getAttribute('style') || '') !== pictures(c.getAttribute('style') || '')) clash(spot(l));
      if (taken.has(c)) return;
      if (!n.matches(REGION) && (near.has(c) || !n.matches(PAINTED))) checkAround(n);
      // What it shows now is its own affair. What the server sent there is not.
      else if (!isOdd(n, 'all') && tells(n) !== tells(c)) drift(l);
    });
  };

  // checkRegions is for an edit in a part the page drew again. That part can
  // be about another record by now and look the same, and the other regions
  // tell.
  const checkRegions = () => {
    for (const c of redone) {
      const main = c.closest('main');
      for (const o of c.getRootNode().querySelectorAll(REGION + ', ' + READOUT + ', [data-cui-signal]')) {
        const live = o.matches('[role="timer"]') ? null : liveOf.get(o);
        if (o.closest('main') === main && !o.contains(c) && !c.contains(o) && live?.isConnected && tells(live) !== tells(o)) clash(spot(live));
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
        for (const el of [live, copy]) now === null ? el.removeAttribute(name) : el.setAttribute(name, localIds(name, now));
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

  const showsNow = (live, b) => bare(live).innerHTML === bare(b).innerHTML;
  const planKids = (a, b, copy, ops) => {
    const live = liveOf.get(copy);
    if (redrew(live, copy) || drawn.has(copy)) redone.add(copy);
    retie(live, copy);
    if (redrew(live, copy) && showsNow(live, b)) throw new Clash('');
    const was = kids(a), now = kids(b), turned = align(was, now), kept = new Set(turned);
    const gone = was.filter((_, i) => turned[i] < 0), added = new Set(now.filter((_, j) => !kept.has(j)));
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
    // What the edit puts beside a part is about that part.
    const blank = (n) => added.has(n) || (n.nodeType === 3 && !n.data.trim());
    for (const n of added) {
      const j = now.indexOf(n), beside = [now.slice(0, j).findLast((x) => !blank(x)), now.slice(j + 1).find((x) => !blank(x))];
      for (const x of n.nodeType === 1 || n.data.trim() ? beside.filter(Boolean) : []) {
        const c = link.get(was[turned.indexOf(now.indexOf(x))]);
        if (c && !liveOf.get(c)?.isConnected) clash(spot(live));
      }
    }
    turned.forEach((j, i) => {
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
    became.set(a, b);
    if (a.nodeType !== 1) {
      if (live.data !== copy.data && live.data !== b.data) clash('the text the edit touches');
      touch(copy);
      ops.push(() => { live.data = copy.data = b.data; });
      return;
    }
    if (sameId(a, b)) standFor(idOf(b), idOf(live));
    if (a.nodeName === 'STYLE') full('a <style> in the page body changed');
    const names = changed(a, b);
    if (names.length || a.nodeName === 'TEMPLATE') touch(copy);
    // An element that shows a signal may show another record than the edit.
    if (names.some((n) => n !== 'class') && bound(b) && boundAttr(b) === null && tells(live) !== tells(copy)) clash(spot(live));
    if (a.nodeName === 'TEMPLATE' || (a.nodeName === 'INPUT' && names.includes('type')) || names.some((n) => WIRING.test(n))) {
      if (live === document.body || widgetOf(a)) full(spot(live) + ' is wired differently');
      goes(live, copy, 'what is inside ' + spot(live));
      became.delete(a);
      ops.push(() => redraw(b, live, copy));
      return;
    }
    planAttrs(a, b, copy, ops);
    if (!/^(attr)?$/.test(bound(b))) return;
    const mark = ops.length, stayed = became.size;
    try {
      planKids(a, b, copy, ops);
      if (near.has(copy) && (live === document.body || a.matches(REGION))) checkAround(a);
    } catch (err) {
      // The page may show the new markup already, from a server action. A
      // polled region is drawn again, as a load would, and polls from there.
      const shows = showsNow(live, b);
      const entered = () => [...live.querySelectorAll(FIELDS)].some((x) => copyOf.has(x) && typedIn(x));
      if (!(err instanceof Clash) || !(shows || (a.hasAttribute('data-cui-poll') && (still(copy) || !entered())))) throw err;
      ops.length = mark;
      for (const n of [...became.keys()].slice(stayed)) became.delete(n);
      touch(copy);
      taken.add(copy);
      if (!shows) {
        shut(live);
        became.delete(a);
        ops.push(() => redraw(b, live, copy));
        return;
      }
      redone.delete(copy);
      ops.push(() => {
        refill(copy, live);
        linkAll(b, copy);
        drawn.add(copy);
      });
    }
  };

  // ---- What the user typed

  // preset is the option a <select> shows before anyone picks one.
  const preset = (x) => [...x.options].findLast((o) => o.defaultSelected) || (x.size > 1 ? null : [...x.options].find((o) => !o.disabled && !o.parentNode.disabled)) || null;
  const typedIn = (x) => {
    if (x.options) return x.multiple ? [...x.options].some((o) => o.selected !== o.defaultSelected) : (x.selectedOptions[0] || null) !== preset(x);
    if (TICK.test(x.type)) return x.checked !== x.defaultChecked;
    const copy = copyOf.get(x);
    if (x.type === 'hidden') return !!copy && x.value !== (copy.getAttribute('value') || '');
    // A slider or a color has a value of its own before anyone sets it.
    return !PRESS.test(x.type) && (x.validity.badInput || (x.value !== x.defaultValue && x.value !== copy?.value));
  };
  const untype = (x) => {
    const set = x.options && preset(x);
    if (x.options) for (const o of x.options) o.selected = x.multiple ? o.defaultSelected : o === set;
    else if (TICK.test(x.type)) x.checked = x.defaultChecked;
    else if (x.type !== 'file') x.value = x.defaultValue;
  };
  // restore answers whether the field now has all that was typed.
  const restore = (to, { x, value, checked, files, picked, partial }) => {
    if (picked) {
      const found = picked.filter((v) => [...to.options].some((o) => o.value === v));
      if (found.length || !picked.length) for (const o of to.options) o.selected = found.includes(o.value);
      return found.length === picked.length;
    }
    if (partial) return to === x;
    if (to.type === 'file') to.files = files;
    else if (TICK.test(to.type)) to.checked = checked;
    else to.value = value;
    return true;
  };

  // sends lists what the server's markup sends with a field: the addresses
  // and record ids in its form, the values nobody can type there, and those
  // it puts in the other fields, apart from the fields of another record.
  const FIXED = 'input[type="hidden"], button[name], input[type="submit"][name], input[type="image"][name], [readonly][name]';
  const moves = (x) => (x.matches(FIELDS) ? nodes(x) : [x]).some((n) => ['value', 'selected', 'checked', 'text'].some((k) => isOdd(n, k)));
  const put = (x) => (x.options ? [...x.options].filter((o) => (x.multiple ? o.defaultSelected : o === preset(x))).map((o) => o.value) : TICK.test(x.type) ? [x.value, x.defaultChecked] : x.type === 'file' ? '' : x.defaultValue);
  const sends = (x) => {
    const form = x.form || x.closest('form, [data-cui-rpc]');
    if (!form) return [];
    const beside = idOf(form) ? [...x.getRootNode().querySelectorAll('[form="' + CSS.escape(idOf(form)) + '"]')] : [];
    const ours = (el) => chain(el).every((p) => p.contains(x) || tell(p).named.length);
    return [form, ...beside].flatMap((el) => [el, ...el.querySelectorAll('*')]).flatMap((el) => {
      const names = el.getAttributeNames().filter((n) => SENDS.test(n)), name = el.getAttribute('name'), fixed = el.matches(FIXED);
      const open = !fixed && !!name && name !== x.name && el.matches(FIELDS) && ours(el);
      if (fixed) names.push('name', 'value');
      return names.length || open ? [{ el, name, open, key: JSON.stringify([names.map((n) => [n, el.getAttribute(n) || '']), open && [name, put(el)]]) }] : [];
    });
  };
  const sendsAlike = (x, y) => {
    const to = sends(y);
    return sends(x).every(({ el, name, key, open }) => {
      const its = to.filter((o) => o.name === name);
      return moves(el) || to.some((o) => o.key === key) || its.some((o) => moves(o.el)) || (open && !its.length);
    });
  };
  const presets = (x) => (x.type === 'hidden' || TICK.test(x.type) || x.type === 'file' || x.options || moves(x) ? '' : x.defaultValue);

  // around lists the numbers in the headings a field stands under, in its
  // caption, its name and its id, and the ids and data attributes of the app
  // that it is inside of. A heading ends the sections of its own rank and
  // below.
  const around = (x) => {
    const before = [...(x.closest('main') || x.getRootNode()).querySelectorAll('h1, h2, h3, h4, h5, h6, legend')]
      .filter((h) => h.compareDocumentPosition(x) & 4 && chain(h).every((p) => p.contains(x)));
    const heads = before.filter((h, i) => !before.slice(i + 1).some((o) => o.localName[0] === 'h' && o.localName <= h.localName));
    // What tells its part from those beside it is about the part.
    const shared = (t) => chain(x).every((p) => { const { all, named } = tell(p); return named.length || (all.size > 1 && all.tokens.get(t) === all.size); });
    const ofField = Object.entries({ '': caption(x), name: x.name || '', id: mask(idOf(x)) }).flatMap(([kind, v]) => split(v).map((w) => kind + ' ' + w)).filter(shared);
    const numbers = [...heads.flatMap(says).filter((t) => t[0] === ' '), ...ofField].filter((t) => /\d/.test(t));
    const keys = [];
    for (let p = x; p?.nodeType === 1; p = p.parentNode) {
      for (const name of p.getAttributeNames()) if ((OWN.test(name) || (name === 'id' && p !== x)) && !isOdd(p, name)) keys.push([name, maskIn(name, p.getAttribute(name))]);
    }
    return { numbers, keys };
  };
  const sameAround = (x, y) => {
    const was = around(x), now = around(y);
    const only = (a, b, name) => a.keys.some(([k, v]) => k === name && !b.keys.some(([l, w]) => l === k && w === v));
    return was.numbers.every((n) => now.numbers.includes(n)) && !was.keys.some(([name]) => only(was, now, name) && only(now, was, name));
  };
  // chain lists the parts an element is in, the innermost first.
  const chain = (n) => {
    const out = [];
    for (let p = n; p?.nodeType === 1; p = p.parentNode) if (tell(p).part) out.push(p);
    return out;
  };

  // holdState works out where all that the user entered goes, before the page
  // changes: it stays, or goes to the element that takes the place of its own
  // in the part about the same record. It reloads the page when a field with
  // something in it stands for something else in the new build. The function
  // it answers puts the state back after the swap, and answers the names of
  // the fields that found no place.
  const holdState = (pairs) => {
    const olds = [], news = [], from = new Map(), known = new Set(), kept = new Map([...became].map(([a, b]) => [b, a])), memo = new WeakMap();
    for (const [a, b] of pairs) {
      for (const n of nodes(a)) {
        from.set(link.get(n), n);
        if (n.nodeType === 1 && liveOf.get(link.get(n))?.isConnected) olds.push(n);
      }
      for (const n of nodes(b)) if (n.nodeType === 1 && !kept.has(n)) news.push(n);
      for (const t of says(a)) known.add(t);
    }
    const about = (n) => once(memo, n, () => ({ chain: chain(n), key: n.matches(FIELDS) && called(n), caption: n.matches(FIELDS) ? caption(n) : '', says: n.matches(FIELDS) ? [...says(n), ...split(caption(n)).map((w) => ' ' + w)] : [] }));
    // place tells how well y fits the part about the record that x is in. The
    // parts around the two stand for each other in order. One that is there in
    // one build only says nothing that the other does not say there.
    const meet = (p, q) => (p.nodeName === q.nodeName ? ways(p, q) : +(ownTo(p, q).size > 0 && within(ownTo(p, q), tell(q).has)));
    const place = (x, y) => {
      const ps = about(x).chain, qs = about(y).chain;
      if (ps.some((p) => became.has(p) && !became.get(p).contains(y)) || qs.some((q) => kept.has(q) && !kept.get(q).contains(x))) return 0;
      const was = ps.filter((p) => !became.has(p)), now = qs.filter((q) => !kept.has(q));
      const there = new Set([...about(y).says, ...now.flatMap((q) => [...tell(q).has])]);
      const go = (i, j) => {
        if (i === was.length && j === now.length) return 3;
        const met = i < was.length && j < now.length && meet(was[i], now[j]);
        return met ? met & go(i + 1, j + 1) : Math.max(
          i < was.length && within(apart(was[i]), there) && go(i + 1, j) & 1,
          j < now.length && within(apart(now[j]), known) && go(i, j + 1));
      };
      return [0, 1, 1, 2][go(0, 0)];
    };
    const face = (n) => about(n).caption + about(n).chain.map((p) => '\0' + tell(p).seq).join('');

    const lost = olds.filter((n) => !became.has(n)), oldFields = olds.filter((n) => n.matches(FIELDS));
    const newFields = pairs.flatMap(([, b]) => [...b.querySelectorAll(FIELDS)]);
    // A field edited into what another beside it was is that other one now.
    const beside = (list, x, key) => list.some((o) => o !== x && about(o).key === key && about(o).chain[0] === about(x).chain[0]);
    const another = (x, y) => (about(x).caption !== about(y).caption && !!about(y).caption && oldFields.some((o) => o !== x && about(o).caption === about(y).caption))
      || (about(x).key !== about(y).key && (beside(oldFields, x, about(y).key) || beside(newFields, y, about(x).key)));
    const heir = mates(lost.filter((n) => n.matches(FIELDS)), news.filter((n) => n.matches(FIELDS)),
      (x, y) => about(x).key === about(y).key && !another(x, y) && place(x, y), face);

    const focused = document.activeElement, nameOf = (x) => x.name || x.id || x.localName;
    let at = [];
    try { at = [focused.selectionStart, focused.selectionEnd]; } catch (_) {}
    const fields = [...document.querySelectorAll(FIELDS)].map((x) => ({
      x, a: from.get(copyOf.get(x)), typed: typedIn(x), value: x.value, checked: x.checked, files: x.files, partial: x.validity.badInput, picked: x.options && [...x.selectedOptions].map((o) => o.value),
    }));
    for (const f of fields.filter((f) => f.a && (f.typed || f.x === focused))) {
      f.to = became.get(f.a) || heir(f.a);
      if (!f.to || !f.typed) continue;
      const typed = (why) => full('you had typed in ' + nameOf(f.x) + ', and ' + why);
      if (!sendsAlike(f.a, f.to)) typed('the edit changes what its form sends, or where');
      if (presets(f.a) !== presets(f.to) && f.value !== presets(f.to)) typed('the server now puts another value there');
      if (became.has(f.a) && another(f.a, f.to)) typed('it is another field now');
      if (!sameAround(f.a, f.to)) typed('the page around it is about something else now');
    }
    // Files, tags and formatted text are not in a field.
    for (const a of olds.filter((n) => became.has(n) && n.matches('form, [data-cui-rpc], [contenteditable]'))) {
      const copy = link.get(a), live = liveOf.get(copy), b = became.get(a), editor = a.matches('[contenteditable]');
      if (!(editor || live.querySelector(FIELDS)) || still(copy, true)) continue;
      const changed = (why) => full('the page has changed what is inside ' + spot(a) + ', and ' + why);
      if (!sendsAlike(a, b)) changed('the edit changes what it sends, or where');
      if (editor && !sameAround(a, b)) changed('the page around it is about something else now');
    }

    const looks = (n) => [n.localName, mask(idOf(n)), n.getAttribute('class')].join(' ');
    const used = (el) => el.scrollTop || el.scrollLeft || (el.localName === 'details' && el.open !== copyOf.get(el).hasAttribute('open'));
    const views = [...document.body.querySelectorAll('*')].filter((el) => copyOf.has(el) && used(el)).map((el) => ({ a: from.get(copyOf.get(el)), open: el.open, at: { top: el.scrollTop, left: el.scrollLeft, behavior: 'instant' } }))
      .filter(({ a }) => a && !became.has(a));
    if (views.length) {
      const wanted = new Set(views.map(({ a }) => looks(a)));
      const xs = lost.filter((n) => wanted.has(looks(n))), ys = news.filter((n) => wanted.has(looks(n)));
      const next = mates(xs, ys, (x, y) => looks(x) === looks(y) && place(x, y), face);
      for (const v of views) v.to = next(v.a);
    }

    return () => {
      const now = (b) => liveOf.get(link.get(b)), dropped = [];
      for (const { x, a, typed } of fields) if (a && !typed && x.isConnected && typedIn(x)) untype(x);
      for (const f of fields) {
        const to = f.a ? f.to && now(f.to) : f.x.isConnected && f.x;
        if (f.typed && !(to && restore(to, f)) && f.x.type !== 'hidden') dropped.push(nameOf(f.x));
        if (f.x !== focused || !to || to === f.x) continue;
        to.focus({ preventScroll: true });
        try { to.setSelectionRange(...at); } catch (_) {}
      }
      const radios = [...document.querySelectorAll('input[type="radio"]')];
      for (const r of radios) if (r.defaultChecked && !radios.some((o) => o.checked && o.name === r.name && o.form === r.form)) r.checked = true;
      if (focused?.id && !focused.isConnected && !focused.matches(FIELDS)) document.getElementById(focused.id)?.focus({ preventScroll: true });
      for (const { to, open, at: offset } of views) {
        const el = to && now(to);
        if (!el) continue;
        if (el.localName === 'details') el.open = open;
        el.scrollTo(offset);
      }
      return dropped;
    };
  };

  // holdTabs keeps the open tab open: a strip knows it by its number, which
  // an edit may have given to another tab, or to none.
  const holdTabs = () => {
    const TAB = '[role="tab"][data-cui-signal-set]';
    const LIST = '[role="tablist"]';
    const open = (el) => el.getAttribute('aria-selected') === 'true';
    const lists = [...document.querySelectorAll(LIST)];
    const was = lists.flatMap((list) => [...list.querySelectorAll(TAB)].filter(open).map((el) => ({ list, text: el.textContent })));
    return () => {
      const news = [...document.querySelectorAll(LIST)].filter((l) => !lists.includes(l));
      for (const { list, text } of was) {
        const named = (l) => [...l.querySelectorAll(TAB)].find((el) => el.textContent === text), heirs = news.filter(named);
        const strip = list.isConnected ? list : heirs.length === 1 && heirs[0];
        if (!strip) continue;
        const tabs = [...strip.querySelectorAll(TAB)], now = tabs.find(open);
        if (now?.textContent !== text) (named(strip) || (!now && tabs[0]))?.click?.();
      }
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
    const r = await ask(url, { cache }), bytes = r.ok ? new Uint8Array(await r.arrayBuffer().catch(unread(url))) : [];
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
    if (url.origin !== location.origin || assets.has(url.href) || !(sheet || /^(script|css|img|image|input|object)$/.test(type) || (type === 'other' && /\.m?js$/.test(url.pathname)) || loads(url.href))) return;
    if (ours && (type !== 'script' || url.searchParams.has('v'))) return;
    const from = e.serverTiming?.find((s) => s.name === 'gofastr-build')?.description;
    assets.set(url.href, { sheet, from, picture: /^(img|input)$/.test(type), was: readAsset(url.href, 'force-cache').catch(() => null) });
  };

  const readAssets = async (build) => {
    const edited = [];
    await Promise.all([...assets].map(async ([url, asset]) => {
      if (asset.sheet && !sheetLinks().some((l) => untag(l.href) === url)) return void assets.delete(url);
      // A picture of a page that the tab has left counts when it is back.
      if (asset.picture && ![...document.querySelectorAll('img, input[type="image"]')].some((el) => absolute(el.currentSrc || el.src).split('#')[0] === url)) return;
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
    const url = G._lp('/__gofastr/widgets') + '?page=' + encodeURIComponent(G._unlocalize(location.pathname));
    const list = await ask(url, { headers: { 'X-Gofastr-Widget-Discovery': '1' } })
      .then((r) => (r.ok && !r.redirected ? r.json().then((l) => l || [], unread(url)) : null));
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
      await learnTokens(doc, read);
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
    const baseOf = ({ doc }) => doc.querySelector('base')?.getAttribute('href');
    if (baseOf(prior) !== baseOf(next)) full('the <base> of the page changed');
    // A part that a field shows or hides reads it once, and then hears clicks.
    const chosen = ({ doc }, name) => [...doc.querySelectorAll('[name="' + CSS.escape(name) + '"]')].map((x) => (TICK.test(x.type) && !x.checked ? '' : x.value)).join('\n');
    for (const name of new Set([...next.doc.querySelectorAll('[data-hui-when]')].map((el) => el.getAttribute('data-hui-when')))) {
      if (chosen(prior, name) !== chosen(next, name)) full('the field ' + name + ', which shows or hides a part of the page, starts with another value');
    }
    noteIds(next.doc);
    if (G._interceptOpen?.()) full('a page is open over another one');
    if (prior.scripts.join('\n') !== next.scripts.join('\n')) full('the page\'s scripts changed');
    if (prior.wiring !== next.wiring) full('the routes, actions or runtime modules changed');
    if (prior.styles !== next.styles) full('a <style> in the head changed');
    for (const id of new Set([...prior.data.keys(), ...next.data.keys()])) {
      const was = prior.data.get(id), now = next.data.get(id);
      if (id.startsWith('#gofastr-signals')) continue;
      if (was === undefined || now === undefined || mask(was) !== mask(now)) full('the data in script ' + id + ' changed');
    }
    const edited = await readAssets(next.build);
    await learnTokens(next.doc, async () => (await readPage()).doc);
    const { list, open } = await readPanels(prior, next);
    const sheets = await swapSheets(prior, next, edited.map(([url]) => url)), ops = [];
    let settle;
    try {
      if (base !== prior || here() !== prior.url) full('the page moved on while the swap was loading');
      forget();
      aliases = new Map(); became = new Map(); near = new Set(); taken = new Set(); redone = new Set();
      for (const p of open) noteIds(p.now);
      planAttrs(prior.doc.documentElement, next.doc.documentElement, copyOf.get(document.documentElement), ops);
      plan(prior.doc.body, next.doc.body, ops);
      for (const p of open) plan(p.was.body.firstElementChild, p.now.body.firstElementChild, ops);
      checkRegions();
      settle = holdState([[prior.doc.body, next.doc.body], ...open.map((p) => [p.was.body.firstElementChild, p.now.body.firstElementChild])]);
    } catch (err) {
      sheets.undo();
      throw err;
    }
    const openTabs = holdTabs();
    ops.forEach((op) => op());
    forget();
    openTabs();
    patchHead(prior.doc.head, next.doc.head);
    patchSignals(seed(prior.doc), seed(next.doc));
    sheets.drop();
    const dropped = settle();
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
    // One more failure does not take the focus off the report.
    const read = document.activeElement === failure && failure?.shadowRoot.activeElement?.localName;
    hideFailure();
    const text = (sel) => doc.querySelector(sel)?.textContent.trim() || '';
    failure = css(document.createElement('fui-dev-failure'), {
      position: 'fixed', inset: 'auto 0 0 0', width: 'auto', 'max-width': 'none', margin: '0', padding: '0',
      border: '0', 'border-top': '3px solid #f87171', 'z-index': '2147483647', background: '#18181b', color: '#fafafa',
    });
    failure.setAttribute('popover', 'manual');
    failure.setAttribute('role', 'region');
    failure.setAttribute('aria-label', text('h1'));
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
    // A screen reader speaks the title, not all of the output.
    bar.firstChild.setAttribute('role', 'alert');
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
    if (read) (root.querySelector(read) || hide).focus({ preventScroll: true });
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
    if (build === shown) return false;
    if (!swapOn) return reload(build, 'the app restarted');
    if (!runtime()?._parseDoc) return reload(build, 'this page does not run the GoFastr runtime');
    let next;
    try { next = await readPage(); } catch (err) { return failed(build, err); }
    if (next.phase === 'building') return true;
    if (next.phase) return showFailure(next.doc);
    if (next.build === shown) return false;
    hideFailure();
    try { await swap(next); } catch (err) { return failed(build, err); }
    return false;
  };
  // The app may be gone again already: then its next ready event brings the
  // change. While the same build answers, no such event comes.
  const failed = async (build, err) => {
    if (err instanceof Gone && buildOf(await appAnswers().catch(() => new Response())) !== build) return true;
    return reload(build, err.message || 'a request of the swap failed');
  };

  let work = Promise.resolve(), timer = 0;
  const then = (f) => { work = work.then(f).catch((err) => console.error('[gofastr] livereload', err)); };
  // The page's address or content moved on, so base no longer describes it.
  const stale = () => {
    base = null;
    clearTimeout(timer);
    timer = setTimeout(() => then(snapshot), 100);
  };

  // A stream that drops while a change is under way brings one more.
  let drops = 0;
  follow('/__livereload', (es) => es.addEventListener('ready', ({ data: build }) => {
    if (!build) return;
    if (!heard && swapOn) new PerformanceObserver((l) => l.getEntries().forEach(track)).observe({ type: 'resource', buffered: true });
    heard = true;
    shown ??= build;
    const seen = drops;
    if (build !== shown) return then(async () => { const more = await change(build); if (drops === seen) waiting = more === true; });
    waiting = false;
    if (!base) stale();
  }), { down: (again) => { drops++; waiting = again; } });

  let at = here();
  given();
  window.addEventListener('gofastr:navigate', ({ detail }) => { navigated = true; given(detail?.root); filled(); stale(); });
  window.addEventListener('gofastr:fill', () => { filled(); stale(); });
  window.navigation?.addEventListener('currententrychange', () => {
    if (here() === at) return;
    at = here();
    stale();
  });
};
