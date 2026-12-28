// Live values: fills store slices from channel values. core-ui/live
// registers this file as the `live-value` behaviour; it requires
// `live`. Each <template data-cui-live-feed> a Feed rendered names an
// address, the key of its value it feeds (empty for the bump counter),
// the slice and the viewer's revision and object. A patch applies only
// on top of the revision it was made from; anything else reads the value
// again through the sync, and a snapshot applies only when it is not
// older than what the page holds.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.['live-value']) return;
  (NS.loadedModules ||= {})['live-value'] = true;
  const L = NS._liveW, FD = 'data-cui-live-feed';
  // S: per address {r: revision (null: none held), o: object, n: bumps,
  // v: carries a value, d: dirty}. feeds: per slice {a, k, el}.
  const S = new Map(), feeds = new Map(), seen = new WeakSet();
  const bad = (k) => k == '__proto__' || k == 'constructor' || k == 'prototype';
  // shape throws on a value holding a key that could reach a prototype,
  // or nested past 16, in objects and arrays alike, as the server's
  // check does; safe says whether v passes.
  const shape = (v, d) => {
    if (d > 16) throw 0;
    if (v && typeof v == 'object') for (const k of Object.keys(v)) { if (bad(k)) throw 0; shape(v[k], d + 1); }
    return v;
  };
  const safe = (v) => { try { return shape(v, 0), 1; } catch {} };
  // merge is RFC 7396 on a copy: null deletes, an object merges, any
  // other value replaces. The patch passed shape first, whole.
  const merge = (t, p) => {
    if (!p || typeof p != 'object' || Array.isArray(p)) return p;
    const nx = new Map(t && typeof t == 'object' && !Array.isArray(t) ? Object.entries(t) : []);
    for (const [k, v] of Object.entries(p)) if (v === null) nx.delete(k); else nx.set(k, merge(nx.get(k), v));
    return Object.fromEntries(nx);
  };
  const st = (a) => S.get(a) || S.set(a, { r: null, o: null, n: 0, v: false, d: false }).get(a);
  // pub shows address a on every slice it feeds; a value is text only.
  const pub = (a) => {
    const s = S.get(a);
    for (const [name, f] of feeds) if (f.a == a) NS.setSignal(name, f.k ? s.o && Object.hasOwn(s.o, f.k) ? s.o[f.k] : null : s.n, { untrusted: true });
  };
  const dirt = (a) => { const s = S.get(a); if (s?.v) { s.d = true; L.want(); } };

  // prune forgets the feeds that left the page, and the values no feed reads.
  const prune = () => {
    const on = new Set();
    for (const [name, f] of feeds) if (f.el.isConnected) on.add(f.a); else feeds.delete(name);
    for (const a of S.keys()) if (!on.has(a)) S.delete(a);
    return S;
  };

  // scan takes the feeds content brought. One new to the page since a
  // stream was admitted reads its value once; one a region swap brought,
  // only when fresh(el) says a bump passed it.
  function scan(root, fresh) {
    for (const [name, f] of feeds) if (!f.el.isConnected) feeds.delete(name);
    for (const el of [...(root.matches?.('[' + FD + ']') ? [root] : []), ...(root.querySelectorAll?.('[' + FD + ']') || [])]) {
      if (seen.has(el)) continue;
      seen.add(el);
      let f;
      try { f = JSON.parse(el.getAttribute(FD)); } catch { continue; }
      const s = st(f.a), r = BigInt(f.v || 0), old = feeds.get(f.s);
      if (f.o) { s.v = true; if (safe(f.o) && (s.r == null || r >= s.r)) { s.o = f.o; s.r = r; } }
      feeds.set(f.s, { a: f.a, k: f.k, el });
      // A feed any swap brought marks its slot fed, as core's _fedScan does.
      NS._fed?.add(f.s);
      // A slice fed from a new address starts from that address's value.
      if (old?.a != f.a) pub(f.a);
      if (!fresh?.(el) && L.rd()) dirt(f.a);
    }
    prune();
  }

  NS._liveV = {
    scan,
    patch(a, pv, v, p) {
      const s = S.get(a);
      if (!s) return;
      try {
        if (s.r != null && s.o && BigInt(pv) == s.r) { s.o = merge(s.o, shape(p, 0)); s.r = BigInt(v); pub(a); return; }
        if (s.r != null && BigInt(v) <= s.r) return;
      } catch {}
      dirt(a);
    },
    // bump counts a bare bump on a and reads its value again; quiet
    // (a newly joined address) only reads it again.
    bump(a, quiet) {
      const s = S.get(a);
      if (!s) return;
      if (!quiet) { s.n++; pub(a); }
      dirt(a);
    },
    // clear drops what the page held for a at once.
    clear(a) {
      const s = S.get(a);
      if (s) { s.o = s.r = null; pub(a); }
    },
    all() { for (const a of S.keys()) dirt(a); },
    prune,
    // want takes up to the sync limit or 64 values, whichever is less.
    want(limit) {
      prune();
      const out = [];
      limit = Math.min(64, limit);
      for (const [a, s] of S) if (s.d) {
        if (out.length >= limit) { out.more = 1; break; }
        s.d = false;
        out.push(a);
      }
      return out;
    },
    // again puts values back to read, behind the others, so one that
    // keeps failing never comes first.
    again(list) { for (const a of list) { const s = S.get(a); if (s) { S.delete(a); S.set(a, s); } dirt(a); } },
    // take applies a sync's values while ok(a) says no clear raced it;
    // a value of a bad shape applies none of it.
    take(d, ok) {
      for (const [a, x] of Object.entries(d.values || {})) {
        const s = S.get(a);
        if (!s || !ok(a) || !safe(x.o)) continue;
        const r = BigInt(x.v);
        if (s.r == null || r >= s.r) { s.o = x.o; s.r = r; pub(a); }
      }
      for (const a of d.denied || []) if (ok(a)) NS._liveV.clear(a);
    },
  };
  (NS._moduleScanners ||= {})['live-value'] = scan;
  scan(document);
  // Loaded after the stream's ready frame: reconcile what it missed.
  if (L.rd()) NS._liveV.all();
})();
