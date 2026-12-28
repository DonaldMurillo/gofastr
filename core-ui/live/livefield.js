// Live fields: keeps [data-cui-live-field] values fresh. core-ui/live
// registers this file as the `live-field` behaviour; it requires
// `live`, which follows the page's channels and syncs. A bump naming a
// record's tag (data-cui-live-rt), or naming no record, puts the record
// in the next sync, which answers only the fields whose version moved.
// live-write (livewrite.js) writes through the record store kept here.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.['live-field']) return;
  (NS.loadedModules ||= {})['live-field'] = true;
  const L = NS._liveW;
  const F = 'data-cui-live-field', ID = 'data-cui-live-id', V = 'data-cui-live-version';
  const RT = 'data-cui-live-rt';
  // MAX: records per entity one sync holds; ALL: records across
  // entities (the server's bounds).
  const MAX = 256, ALL = 1024;
  // dRecs: the records the next syncs read, a full reconcile expanded
  // into every one held.
  const recs = new Map(), seen = new WeakSet(), dRecs = new Set();

  // newer: is version a newer than b? "v" or "w" and digits (an
  // updated_at, a version column) order as numbers against the same
  // prefix. Any other pair, a content hash or two prefixes, has no
  // order: one that differs from b is newer.
  const ord = (x) => /^[vw]\d+$/.test(x);
  const newer = (a, b) => !b ? !!a : !!a && a != b && (!ord(a) || !ord(b) || a[0] != b[0] || a.length > b.length || a.length == b.length && a > b);
  const key = (e, id) => e + '#' + id;
  const split = (s) => { const i = s.lastIndexOf('.'); return [s.slice(0, i), s.slice(i + 1)]; };
  const nodes = (r, col) => document.querySelectorAll('[data-cui-live-field="' + CSS.escape(r.e + '.' + col) + '"][data-cui-live-id="' + CSS.escape(r.id) + '"]');
  const recKey = (el) => key(split(el.getAttribute(F))[0], el.getAttribute(ID));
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
  // value, on every element bound to it. Pending and error states come
  // from writes, so live-write sets them (L.state).
  function paint(r, col) {
    const s = slot(r, col), w = pending(r, col).pop(), html = w && w.h != null ? w.h : s.c, els = [...nodes(r, col)];
    if (html != null) for (const n of new Set(els.map(sig))) NS.setSignal(n, html);
    for (const el of els) {
      if (s.v) el.setAttribute(V, s.v);
      L.state?.(el, w ? 'pending' : s.err ? 'error' : '');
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
  // painted over and the next sync asks the server. A record new to the
  // page since a stream was admitted is read once; one a region swap
  // brought, only when fresh(el) says a bump passed it.
  function adopt(el, fresh) {
    const [e, col] = split(el.getAttribute(F) || ''), id = el.getAttribute(ID);
    if (!e || !col || !id) return;
    sig(el);
    const known = recs.has(key(e, id)), r = rec(e, id), s = slot(r, col), v = el.getAttribute(V) || '';
    if ((fresh ? !fresh(el) : !known) && L.rd()) { dRecs.add(key(e, id)); L.want(); }
    const first = s.c == null || ord(v) && newer(v, s.v), old = !first && v != s.v;
    if (first) { s.c = el.innerHTML; s.v = v; raise(r, v, known); }
    if (old || s.err || pending(r, col).length || first && nodes(r, col).length > 1) paint(r, col);
    if (old && !ord(v)) { dRecs.add(key(e, id)); L.want(); }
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
        // A lost write's error stays: this version may be anyone's.
        if (!s.lost) s.err = false;
        if (col != skip) paint(r, col);
      }
    }
    raise(r, x.v, remote);
  }

  function scan(root, fresh) {
    const at = root?.querySelectorAll ? root : document;
    for (const el of [...(at.matches?.('[' + F + ']') ? [at] : []), ...at.querySelectorAll('[' + F + ']')]) if (!seen.has(el)) { seen.add(el); adopt(el, fresh); }
  }

  // prune forgets idle records no element shows and returns the ones
  // still on the page, excluding writes kept only until they settle.
  function prune() {
    const on = new Set([...document.querySelectorAll('[' + F + ']')].map(recKey));
    for (const [k, r] of recs) {
      if (on.has(k) || r.fly || r.q.length) continue;
      recs.delete(k);
      dRecs.delete(k);
      for (const col of r.s.keys()) {
        const n = 'live:' + k + '.' + col, x = NS._signals;
        if (x && Object.hasOwn(x, n) && !x[n].listeners?.length) delete x[n];
      }
    }
    return on;
  }

  // The part of a sync live keeps the records in.
  Object.assign(L, {
    // hit marks the held records a bump's tags r name, every one when r
    // is absent (an unkeyed bump or a reconcile).
    hitRecs(r) {
      if (!r) for (const k of recs.keys()) dRecs.add(k);
      else for (const el of document.querySelectorAll('[' + F + '][' + RT + ']')) if (r.includes(el.getAttribute(RT))) dRecs.add(recKey(el));
    },
    pruneRecs: prune,
    // held picks the records a sync sends, at most ALL, MAX of an entity
    // and their body under b bytes, and takes them off the dirty set, so
    // each sync reads ones the last did not; back puts them on again,
    // behind the others, so one that keeps failing never comes first.
    held(size, b) {
      prune();
      if (!b) return { more: dRecs.size };
      let held, fields, t, n = ALL, keys;
      const pick = () => {
        const per = {};
        held = {}; fields = {}; t = 0; keys = [];
        for (const [k, r] of recs) {
          if (!dRecs.has(k) || t >= n || per[r.e] >= MAX) continue;
          per[r.e] = (per[r.e] || 0) + 1;
          t++;
          keys.push(k);
          // A field behind the record (the oldest such version) is refreshed.
          let v = r.v;
          for (const s of r.s.values()) if (s.v && s.v != r.v && newer(v, s.v)) v = s.v;
          (held[r.e] ||= {})[r.id] = v;
          const f = fields[r.e] ||= [];
          for (const col of r.s.keys()) if (!f.includes(col)) f.push(col);
        }
      };
      for (pick(); t > 1 && size({ recs: held, fields }) > b; pick()) n = t >> 1;
      for (const k of keys) dRecs.delete(k);
      return { recs: held, fields, keys, back: () => { for (const k of keys) { const r = recs.get(k); if (r) { recs.delete(k); recs.set(k, r); dRecs.add(k); } } }, more: dRecs.size };
    },
    // took applies a sync's records: newer versions move, lost records'
    // fields leave the page. stale (a clear came while the sync ran):
    // the records are read again instead of moving.
    took(d, stale) {
      for (const [e, ids] of Object.entries(d.recs || {})) {
        for (const [id, x] of Object.entries(ids || {})) {
          const k = key(e, id);
          if (!recs.has(k)) continue;
          if (stale) { dRecs.add(k); L.want(); } else learn(recs.get(k), x, true);
        }
      }
      for (const [e, ids] of Object.entries(d.lost || {})) {
        for (const id of ids || []) {
          for (const el of document.querySelectorAll('[data-cui-live-id="' + CSS.escape(id) + '"][data-cui-live-field]')) if (split(el.getAttribute(F))[0] == e) el.remove();
        }
      }
    },
    recs, rec, slot, paint, learn, raise, newer, ord, split,
  });
  (NS._moduleScanners ||= {})['live-field'] = scan;
  scan(document);
  // Loaded after the stream's ready frame: reconcile what it missed.
  if (L.rd()) { L.hitRecs(); L.want(); }
})();
