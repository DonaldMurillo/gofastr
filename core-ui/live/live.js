// Live data: syncs [data-cui-live] regions and keeps
// [data-cui-live-field] values fresh. core-ui/live registers this file
// as the `live` behaviour; it requires `sse`, which hands it every
// frame of the one bus. A `live` frame only says which subscriptions
// went stale; the fresh values come back from POST /__gofastr/live,
// read as the viewer. Swapping region HTML is the `live-region`
// behaviour (liveregion.js) and optimistic writes the `live-write`
// behaviour (livewrite.js); both work through the record store and
// subscriptions this module keeps (window.__gofastr._liveW). The wire
// format is framework/docs/content/live-data.md.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.live) return;
  (NS.loadedModules ||= {}).live = true;

  const F = 'data-cui-live-field', ID = 'data-cui-live-id', V = 'data-cui-live-version';
  // WIN: the least time between two syncs. MAX: subscriptions, drops
  // and records per entity one sync holds; ALL: records across entities
  // (the server's bounds). BUD: bytes of a sync body, under the
  // server's 64 KiB; RB: the share of it records may take.
  const WIN = 100, MAX = 256, ALL = 1024, BUD = 60 << 10, RB = 45 << 10;
  const subs = new Map(), dirty = new Set(), drop = new Set(), recs = new Map();
  const seen = new WeakSet(), gone = new WeakSet();
  const L = NS._liveW = {};
  // gen numbers this page's syncs, so every replica orders them.
  let num = new WeakMap(), conn = '', last = 0, seq = 0, gen = 0, all = false, need = false, busy = false, timer = 0, end = 0, retry = 0, lim = MAX, rb = RB, runs = 0;

  // newer: is version a newer than b? "v" or "w" and digits (an
  // updated_at, a version column) order as numbers against the same
  // prefix. Any other pair, a content hash or two prefixes, has no
  // order: one that differs from b is newer.
  const ord = (x) => /^[vw]\d+$/.test(x);
  const newer = (a, b) => !b ? !!a : !!a && a != b && (!ord(a) || !ord(b) || a[0] != b[0] || a.length > b.length || a.length == b.length && a > b);
  const key = (e, id) => e + '#' + id;
  const split = (s) => { const i = s.lastIndexOf('.'); return [s.slice(0, i), s.slice(i + 1)]; };
  const nodes = (r, col) => document.querySelectorAll('[data-cui-live-field="' + CSS.escape(r.e + '.' + col) + '"][data-cui-live-id="' + CSS.escape(r.id) + '"]');
  // A record: v is the newest version known, n counts the times a
  // version arrived from elsewhere, u marks one that arrived while a
  // write was in flight (it may be that write's own), fly is the write
  // in flight, q the unsent writes, s each field's confirmed
  // {c: html, v: version}.
  const rec = (e, id) => {
    const k = key(e, id);
    if (!recs.has(k)) recs.set(k, { e, id, v: '', n: 0, fly: null, q: [], s: new Map() });
    return recs.get(k);
  };
  const slot = (r, col) => r.s.get(col) || r.s.set(col, { err: false }).get(col);
  const pending = (r, col) => [r.fly, ...r.q].filter((w) => w && w.col == col);
  const state = (el, s) => {
    if (!el) return;
    if (s) el.setAttribute('data-state', s); else el.removeAttribute('data-state');
    if (s == 'pending') el.setAttribute('aria-busy', 'true'); else el.removeAttribute('aria-busy');
  };
  // A field shows through the signal store: each bound element carries
  // a signal name, live:<entity>#<id>.<column> unless it brought one.
  const sig = (el) => {
    if (!el.hasAttribute('data-cui-signal')) {
      const [e, col] = split(el.getAttribute(F));
      el.setAttribute('data-cui-signal', 'live:' + key(e, el.getAttribute(ID)) + '.' + col);
      el.setAttribute('data-cui-signal-mode', 'html');
    }
    return el.getAttribute('data-cui-signal');
  };

  // paint shows a field's newest pending prediction, else its confirmed
  // value, on every element bound to it.
  function paint(r, col) {
    const s = slot(r, col), w = pending(r, col).pop(), html = w && w.h != null ? w.h : s.c, els = [...nodes(r, col)];
    if (html != null) for (const n of new Set(els.map(sig))) NS.setSignal(n, html);
    for (const el of els) {
      if (s.v) el.setAttribute(V, s.v);
      state(el, w ? 'pending' : s.err ? 'error' : '');
    }
  }
  // A remote version that arrives during a write stays unseen behind its
  // prediction: p keeps the one the page showed before it.
  const raise = (r, v, remote) => {
    if (!newer(v, r.v)) return;
    if (remote) r.fly ? r.u || (r.u = 1, r.p = r.v) : r.n++;
    r.v = v;
  };

  // adopt reads a field element the page rendered. Newer than what
  // this module confirmed, it becomes the confirmed value; older, or
  // with a write pending, the element is painted over. A different
  // unordered version cannot say which is newer, so the element is
  // painted over and the next sync asks the server.
  function adopt(el) {
    const [e, col] = split(el.getAttribute(F) || ''), id = el.getAttribute(ID);
    if (!e || !col || !id) return;
    sig(el);
    const known = recs.has(key(e, id)), r = rec(e, id), s = slot(r, col), v = el.getAttribute(V) || '';
    const fresh = s.c == null || ord(v) && newer(v, s.v), old = !fresh && v != s.v;
    if (fresh) { s.c = el.innerHTML; s.v = v; raise(r, v, known); }
    if (old || s.err || pending(r, col).length || fresh && nodes(r, col).length > 1) paint(r, col);
    if (!known || old && !ord(v)) need = true;
  }

  // learn takes {v, f} from a sync or a write's answer: a field moves
  // only to a newer version, or with eq (a write's answer) to the same
  // one. The caller paints column skip itself.
  function learn(r, x, remote, eq, skip) {
    if (!x?.v) return;
    for (const [col, html] of Object.entries(x.f || {})) {
      const s = slot(r, col);
      if (typeof html == 'string' && (s.c == null || newer(x.v, s.v) || eq && !newer(s.v, x.v))) {
        s.c = html;
        s.v = x.v;
        s.err = false;
        if (col != skip) paint(r, col);
      }
    }
    raise(r, x.v, remote);
  }

  function scan(root) {
    // Regions that left go first, so their slots free for the new ones.
    unsub();
    const at = root?.querySelectorAll ? root : document;
    const q = (sel) => [...(at.matches?.(sel) ? [at] : []), ...at.querySelectorAll(sel)];
    for (const el of q('[data-cui-live]')) {
      if (num.has(el) || gone.has(el) || subs.size >= MAX) continue;
      num.set(el, ++seq);
      subs.set(seq, { el });
      dirty.add(seq);
      need = true;
    }
    for (const el of q('[data-cui-live-field]')) if (!seen.has(el)) { seen.add(el); adopt(el); }
    kick();
  }

  // unsub forgets regions that left the page; the next sync tells the
  // server.
  function unsub() {
    for (const [n, s] of subs) if (!s.el.isConnected) { subs.delete(n); dirty.delete(n); if (drop.size < MAX) drop.add(n); }
    if (drop.size) need = true;
  }

  // prune forgets regions that left and idle records no element shows.
  function prune() {
    unsub();
    const here = new Set([...document.querySelectorAll('[data-cui-live-field]')].map((el) => key(split(el.getAttribute(F))[0], el.getAttribute(ID))));
    for (const [k, r] of recs) {
      if (here.has(k) || r.fly || r.q.length) continue;
      recs.delete(k);
      for (const col of r.s.keys()) {
        const n = 'live:' + k + '.' + col, x = NS._signals;
        if (x && Object.hasOwn(x, n) && !x[n].listeners?.length) delete x[n];
      }
    }
  }

  const hdr = (h) => {
    const t = document.querySelector('meta[name="csrf-token"]')?.content;
    return { 'Content-Type': 'application/json', ...(t && { 'X-CSRF-Token': t }), ...(conn && { 'X-Gofastr-Live': conn }), ...h };
  };
  const size = (b) => new Blob([JSON.stringify(b)]).size;
  const post = (url, body, h) => NS.fetch((NS._lp || String)(url), { method: 'POST', credentials: 'same-origin', headers: hdr(h), body: JSON.stringify(body) });

  // kick schedules the next sync: at once after a quiet spell, else
  // WIN after the last one ended. One sync is in flight at a time.
  function kick() {
    if (need && !busy && !timer && conn && !document.hidden) timer = setTimeout(sync, Math.max(retry, end + WIN - Date.now(), 0));
  }

  async function sync() {
    timer = 0;
    // A page with regions waits for live-region, which describes them
    // and takes their answers; it syncs everything once loaded.
    if (!need || busy || !conn || document.hidden || subs.size && !L.take) return;
    need = false;
    busy = true;
    runs++;
    prune();
    // At most MAX drops go; the rest wait for the next sync.
    const c = conn, was = all, want = (all ? [...subs.keys()] : [...dirty]).filter((n) => subs.has(n)), left = [...drop].slice(0, MAX);
    all = false;
    dirty.clear();
    for (const n of left) drop.delete(n);
    let held, fields, t, n = ALL, sent = want.slice(0, lim), body;
    const pick = () => {
      const per = {};
      held = {}; fields = {}; t = 0;
      for (const r of recs.values()) {
        if (t >= n || per[r.e] >= MAX) continue;
        per[r.e] = (per[r.e] || 0) + 1;
        t++;
        // A field behind the record (the oldest such version) is refreshed.
        let v = r.v;
        for (const s of r.s.values()) if (s.v && s.v != r.v && newer(v, s.v)) v = s.v;
        (held[r.e] ||= {})[r.id] = v;
        const f = fields[r.e] ||= [];
        for (const col of r.s.keys()) if (!f.includes(col)) f.push(col);
      }
    };
    // live-region describes each region it sends (L.desc).
    const g = ++gen;
    const mk = () => body = { c, g, subs: sent.map((i) => L.desc(i)), recs: held, fields, ...(left.length && { drop: left }) };
    // Records take at most rb bytes (the ones past it go unheld), then
    // regions fill the body up to BUD; those that do not fit wait for
    // the next sync, and one too big to fit alone stays as rendered.
    for (pick(); t > 1 && size({ recs: held, fields }) > rb; pick()) n = t >> 1;
    for (mk(); sent.length && size(body) > BUD; mk()) sent = sent.slice(0, sent.length >> 1);
    for (const x of want.slice(sent.length || 1)) { dirty.add(x); need = true; }
    if (drop.size) need = true;
    try {
      const res = await post('/__gofastr/live', body);
      if (c != conn) return;
      // Over the server's bounds anyway: send half as many regions, or
      // with none, records in half the bytes. A region refused alone
      // stays as rendered.
      if (res.status == 413) {
        if (sent.length > 1) lim = sent.length >> 1;
        else if (!sent.length && t > 1) rb >>= 1;
        else { for (const x of left) drop.add(x); return; }
        throw 0;
      }
      if (!res.ok || res.redirected) {
        if (res.status >= 500 || res.status == 429) throw 0;
        return;
      }
      const d = await res.json();
      if (c == conn) await take(d, c);
      retry = 0;
    } catch {
      if (c == conn) {
        all ||= was;
        for (const n of sent) dirty.add(n);
        for (const n of left) drop.add(n);
        need = true;
        retry = Math.min(1e4, retry * 2 || 250);
      }
    } finally {
      busy = false;
      runs++;
      end = Date.now();
      kick();
    }
  }

  // take applies a sync's answer for connection c; live-region takes
  // the regions' part. Region numbers start again on a new connection,
  // so an answer that outlived its connection is never applied.
  async function take(d, c) {
    for (const [e, ids] of Object.entries(d.recs || {})) {
      for (const [id, x] of Object.entries(ids || {})) if (recs.has(key(e, id))) learn(recs.get(key(e, id)), x, true);
    }
    for (const [e, ids] of Object.entries(d.lost || {})) {
      for (const id of ids || []) {
        for (const el of document.querySelectorAll('[data-cui-live-id="' + CSS.escape(id) + '"][data-cui-live-field]')) if (split(el.getAttribute(F))[0] == e) el.remove();
      }
    }
    await L.take?.(d, () => c == conn);
  }

  function frame(e) {
    const id = +e.lastEventId || 0;
    // A skipped id is a lost frame: every subscription may be stale.
    if (last && id > last + 1) all = need = true;
    if (id) last = id;
    let m;
    if (e.type == 'live') try { m = JSON.parse(e.data); } catch {}
    if (m?.c) {
      // A new connection: its subscriptions are numbered afresh.
      conn = String(m.c);
      last = id;
      subs.clear();
      dirty.clear();
      drop.clear();
      num = new WeakMap();
      seq = 0;
      lim = MAX;
      rb = RB;
      // It syncs at once, whatever the old one's failures backed off to.
      clearTimeout(timer);
      timer = retry = 0;
      all = false;
      need = true;
      scan(document);
    } else if (m?.r) all = need = true;
    // A number this page does not hold still syncs: the records ride along.
    else for (const n of m?.s || []) { if (subs.has(+n)) dirty.add(+n); need = true; }
    kick();
  }

  document.addEventListener('visibilitychange', kick);
  document.addEventListener('gofastr:sse-status', (e) => { if (!e.detail?.connected) conn = ''; });

  // What live-region (liveregion.js) swaps through and the record
  // store live-write (livewrite.js) writes through.
  // reread: the server marks no held record stale for the connection
  // that wrote it (the answer carries it), so a write whose answer did
  // not carry the record syncs the records again; reread(1) syncs every
  // region too. runs: odd while a sync is in flight, and moves with
  // every one.
  Object.assign(L, { subs, gone, scan, recs, rec, slot, paint, learn, raise, newer, ord, post, state, split, reread: (a) => { if (a) all = true; need = true; kick(); }, runs: () => runs });
  (NS._moduleScanners ||= {}).live = scan;
  scan(document);
  NS._live = frame;
  // Frames queued before this module loaded count only while their
  // stream is still open: a closed one's connection is gone.
  if (NS.sseStatus?.connected) for (const e of NS._liveq || []) frame(e);
  NS._liveq = null;
})();
