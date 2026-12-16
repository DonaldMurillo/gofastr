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
  // WIN: the least time between two syncs. MAX: subscriptions and
  // records per entity one connection holds (the server's bounds). ALL:
  // records one sync holds across entities.
  const WIN = 100, MAX = 256, ALL = 1024;
  const subs = new Map(), dirty = new Set(), drop = new Set(), recs = new Map();
  const seen = new WeakSet(), gone = new WeakSet();
  const L = NS._liveW = {};
  // gen numbers this page's syncs, so every replica orders them.
  let num = new WeakMap(), conn = '', last = 0, seq = 0, gen = 0, all = false, need = false, busy = false, timer = 0, end = 0, retry = 0, lim = MAX;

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
  const raise = (r, v, remote) => { if (newer(v, r.v)) { r.v = v; if (remote) r.fly ? r.u = 1 : r.n++; } };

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
  const post = (url, body, h) => NS.fetch((NS._lp || String)(url), { method: 'POST', credentials: 'same-origin', headers: hdr(h), body: JSON.stringify(body) });

  // kick schedules the next sync: at once after a quiet spell, else
  // WIN after the last one ended. One sync is in flight at a time.
  function kick() {
    if (need && !busy && !timer && conn && !document.hidden) timer = setTimeout(sync, Math.max(retry, end + WIN - Date.now(), 0));
  }

  async function sync() {
    timer = 0;
    if (!need || busy || !conn || document.hidden) return;
    need = false;
    busy = true;
    prune();
    // lim: regions per sync, halved after a 413.
    const c = conn, was = all, want = (all ? [...subs.keys()] : [...dirty]).filter((n) => subs.has(n)), sent = want.slice(0, lim), left = [...drop];
    all = false;
    dirty.clear();
    drop.clear();
    for (const n of want.slice(lim)) { dirty.add(n); need = true; }
    const held = {}, fields = {};
    let t = 0;
    for (const r of recs.values()) {
      const h = held[r.e] ||= {}, f = fields[r.e] ||= [];
      if (Object.keys(h).length >= MAX || t++ >= ALL) continue;
      // A field behind the record (the oldest such version) is refreshed.
      let v = r.v;
      for (const s of r.s.values()) if (s.v && s.v != r.v && newer(v, s.v)) v = s.v;
      h[r.id] = v;
      for (const col of r.s.keys()) if (!f.includes(col)) f.push(col);
    }
    // A region holding content it has not swapped in yet names that
    // content's tag, so a change back to what it shows still answers.
    const body = { c, g: ++gen, subs: sent.map((i) => { const s = subs.get(i); return { i, d: s.el.getAttribute('data-cui-live'), tag: s.later ? s.later.tag : s.el.getAttribute('data-cui-live-tag') || '' }; }), recs: held, fields };
    if (left.length) body.drop = left;
    try {
      const res = await post('/__gofastr/live', body);
      if (c != conn) return;
      // Over the server's bounds: sync half as many regions at a time.
      // A region too big to sync alone stays as rendered.
      if (res.status == 413) {
        if (sent.length > 1) { lim = sent.length >> 1; throw 0; }
        for (const n of sent) subs.delete(n);
        for (const n of left) drop.add(n);
        return;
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
      end = Date.now();
      kick();
    }
  }

  // take applies a sync's answer for connection c. Region numbers start
  // again on a new connection, so an answer that outlived its
  // connection, or a region swapped out meanwhile, is never applied.
  async function take(d, c) {
    for (const [e, ids] of Object.entries(d.recs || {})) {
      for (const [id, x] of Object.entries(ids || {})) if (recs.has(key(e, id))) learn(recs.get(key(e, id)), x, true);
    }
    for (const [e, ids] of Object.entries(d.lost || {})) {
      for (const id of ids || []) {
        for (const el of document.querySelectorAll('[data-cui-live-id="' + CSS.escape(id) + '"][data-cui-live-field]')) if (split(el.getAttribute(F))[0] == e) el.remove();
      }
    }
    // A gone region keeps its element but loses what it showed: the viewer
    // may no longer read it.
    for (const n of d.gone || []) { const s = subs.get(+n); if (s) { gone.add(s.el); subs.delete(+n); s.el.replaceChildren(); } }
    const parts = Object.entries(d.subs || {}).map(([n, p]) => [+n, subs.get(+n), p]).filter(([, s, p]) => s && typeof p?.html == 'string');
    if (parts.length) await NS._cssReady?.(parts.map((x) => x[2].html).join(''));
    for (const [n, s, p] of parts) if (c == conn && subs.get(n) == s) s.later = p;
    // live-region swaps them in; until it loads they wait.
    L.flush?.();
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
  // not carry the record syncs the records again.
  Object.assign(L, { subs, scan, recs, rec, slot, paint, learn, raise, newer, ord, post, state, split, reread: () => { need = true; kick(); } });
  (NS._moduleScanners ||= {}).live = scan;
  scan(document);
  NS._live = frame;
  for (const e of NS._liveq || []) frame(e);
  NS._liveq = null;
})();
