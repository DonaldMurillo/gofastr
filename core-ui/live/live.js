// Live data: follows the channels the page's content names and keeps it
// fresh. core-ui/live registers this file as the `live` behaviour; it
// requires `sse`, which hands it every frame of the one bus and asks it
// (NS._liveJ) which addresses a new stream joins. A `live` frame only
// says which addresses moved; regions, fields and values read their
// fresh content back from POST /__gofastr/live, as the viewer. Swapping
// region HTML is `live-region` (liveregion.js), fields `live-field`
// (livefield.js), channel values `live-value` (livevalue.js) and
// optimistic writes `live-write` (livewrite.js); all work through
// window.__gofastr._liveW. The wire format is
// framework/docs/content/live-data.md.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.live) return;
  (NS.loadedModules ||= {}).live = true;

  const CH = 'data-cui-live-ch';
  const RT = 'data-cui-live-rt';
  const RG = '[data-cui-live]';
  // WIN: the most time between two syncs. MAX: regions one sync holds
  // (the server's bound). BUD: bytes of a sync body, under the server's
  // 64 KiB, RB of them records. JN, JB: addresses one stream joins and
  // the bytes of their encoding. XS, XT: commit effects remembered, and
  // for how long.
  const WIN = 100, MAX = 256, BUD = 60 << 10, RB = BUD >> 1, JN = 64, JB = 4096, XS = 1024, XT = 6e4;
  const dirty = new Set(), xs = new Map(), last = new WeakMap(), cut = new Map(), seen = new WeakSet();
  const L = NS._liveW = {};
  // pj: what the newest stream asked to join. denied: addresses refused
  // or cleared; sk: those past the join bounds, which no stream carries.
  // cg counts clears, gen the streams admitted. lim (regions and values)
  // and rb (record bytes) bound a sync until the next stream, and so
  // does solo, set when each kind goes alone (the next is solo % 3).
  let pj = [], denied = new Set(), sk = new Set(), allR = false, need = false, busy = false, timer = 0, end = 0, retry = 0, lim = MAX, rb = RB, solo = 0, runs = 0, setT = 0, setG = false, setP = 0, cg = 0, gen = 0;

  // Staleness. st: the addresses the stream says wait for a check that got
  // no answer; bad: regions whose last sync failed. A region in either
  // carries data-cui-live-stale; NS.liveStatus mirrors the state, mutated
  // in place, and gofastr:live-status fires on document when it changes.
  // The page refreshes on its own once the server answers.
  const ST = 'data-cui-live-stale', st = new Set(), bad = new Set();
  const fv = new Set(), fr = new Set(); // the values and records whose last sync failed
  const LS = NS.liveStatus = { stale: false, addresses: [], syncFailing: false };
  function keep(failed, present) {
    for (const k of failed) if (!present.has(k)) failed.delete(k);
  }
  function mark() {
    for (const el of bad) if (!el.isConnected) bad.delete(el);
    if (fv.size) keep(fv, NS._liveV.prune());
    if (fr.size) keep(fr, L.pruneRecs());
    for (const el of document.querySelectorAll(RG)) el.toggleAttribute(ST, bad.has(el) || chs(el).some((a) => st.has(a)));
    const a = [...st].sort(), f = fv.size + fr.size + bad.size > 0, was = JSON.stringify([LS.addresses, LS.syncFailing]);
    Object.assign(LS, { stale: a.length > 0 || f, addresses: a, syncFailing: f });
    // The app's words for a viewer who lost every channel the page follows.
    for (const n of document.querySelectorAll('[data-cui-live-lost]')) n.hidden = !denied.size || here().some((x) => !denied.has(x));
    if (JSON.stringify([a, f]) != was) document.dispatchEvent(new CustomEvent('gofastr:live-status', { detail: LS }));
  }
  const chs = (el) => (el.getAttribute(CH) || '').split(' ').filter(Boolean);
  const enc = (a) => btoa(JSON.stringify(a)).replace(/\+/g, '-').replace(/\//g, '_').replace(/=+$/, '');

  // here is every address the page's content follows, in document order.
  const here = () => {
    const a = new Set();
    for (const el of document.querySelectorAll('[' + CH + ']')) for (const x of chs(el)) a.add(x);
    return [...a];
  };
  // The first JN addresses whose encoding fits JB join; the rest are
  // skipped and refresh on reconnect, focus and the page's own writes.
  const fit = (a) => {
    const j = [];
    let n = 1;
    for (const x of a.slice(0, JN)) {
      if ((n += 1 + JSON.stringify(x).length) * 4 > JB * 3) break;
      j.push(x);
    }
    return [j, j[0] ? enc(j) : ''];
  };

  // differ compares the joinable addresses with what the newest stream
  // asked for: [grew, shrank].
  const differ = () => {
    const a = fit(here())[0];
    return [a.some((x) => !pj.includes(x)), pj.some((x) => !a.includes(x))];
  };
  const fire = () => { setT = 0; if (differ().some(Boolean)) NS.sseRejoin?.(); };
  // setChange, after a DOM change: a new address rejoins after 25 ms, a
  // set that only shrank after 2 s, the same set not at all.
  const setChange = () => setP ||= setTimeout(() => {
    setP = 0;
    const [g, s] = differ();
    if (!g && !s || setT && (setG || !g)) return;
    clearTimeout(setT);
    setG = g;
    setT = setTimeout(fire, g ? 25 : 2e3);
  }, 0);

  // NS._liveJ is the j parameter of a new stream.
  NS._liveJ = () => {
    const [j, s] = fit(here());
    pj = j;
    return s;
  };

  // scan, after content came in: a region new to the page since a stream
  // was admitted is read once, as it may have been rendered before a
  // change the stream already brought; one a region swap brought is read
  // only when fresh(el) says a bump passed it, and one following an
  // address the next stream adds is read by that stream's ready.
  function scan(root, fresh) {
    let add;
    for (const el of [...(root?.matches?.(RG) ? [root] : []), ...(root?.querySelectorAll?.(RG) || [])]) {
      if (seen.has(el)) continue;
      seen.add(el);
      add ||= fit(here())[0].filter((x) => !pj.includes(x));
      if (gen && !fresh?.(el) && !chs(el).some((x) => add.includes(x))) { dirty.add(el); need = true; }
    }
    if (st.size) mark(); // a region that came in follows an address still stale
    setChange();
    kick();
  }
  // A removal can only shrink the set: look again in 2 s, and drop the
  // regions that left.
  new MutationObserver((ms) => {
    if (!ms.some((m) => m.removedNodes.length)) return;
    for (const el of dirty) if (!el.isConnected) dirty.delete(el);
    if (LS.syncFailing) mark();
    if (!setT) { setG = false; setT = setTimeout(fire, 2e3); }
  }).observe(document.documentElement, { childList: true, subtree: true });

  const hdr = () => {
    const t = document.querySelector('meta[name="csrf-token"]')?.content;
    return { 'Content-Type': 'application/json', ...(t && { 'X-CSRF-Token': t }) };
  };
  const size = (b) => new Blob([JSON.stringify(b)]).size;
  // raw: a sync, which writes nothing, so it skips the write path below.
  const post = (url, body, raw) => (raw ? f0 : NS.fetch)((NS._lp || String)(url), { method: 'POST', credentials: 'same-origin', headers: hdr(), body: JSON.stringify(body) });

  // kick schedules the next sync: at once after a quiet spell, else as
  // long after the last one ended as that one took, at most WIN. One
  // sync is in flight at a time.
  function kick() {
    if (need && !busy && !timer && !document.hidden) timer = setTimeout(sync, Math.max(retry, Math.min(end - Date.now(), WIN), 0));
  }

  // all reconciles everything the page shows.
  const all = () => { allR = need = true; L.hitRecs?.(); NS._liveV?.all(); };

  async function sync() {
    timer = 0;
    // A page with regions waits for live-region, which describes them
    // and takes their answers; it syncs everything once loaded.
    if (!need || busy || document.hidden || !L.take && document.querySelector(RG)) return;
    need = false;
    busy = true;
    runs++;
    // end: when this sync started, then when it ended plus how long it took.
    end = Date.now();
    // Only a sync in flight reads cut, and none is.
    cut.clear();
    const c0 = cg, g = gen, want = (allR ? [...document.querySelectorAll(RG)] : [...dirty]).filter((el) => el.isConnected);
    allR = false;
    dirty.clear();
    const grp = L.grp?.(want, (el) => dirty.add(el)) || [];
    // Pick the kind before taking any work. Rotating a skipped queue
    // can leave the same item first every time its turn comes around.
    const k = solo ? solo++ % 3 : -1;
    const vals = NS._liveV?.want(k < 0 || k == 1 ? lim : 0) || [];
    const h = L.held?.(size, k < 0 || k == 2 ? rb : 0) || {}, nrec = h.keys?.length || 0;
    // Records take up to rb bytes, then regions fill the body up to BUD.
    let regs = k > 0 ? [] : grp.slice(0, lim), body;
    const mk = () => body = { regions: regs.map((x, i) => ({ i, ...L.desc(x) })), recs: h.recs, fields: h.fields, values: vals };
    for (mk(); regs.length > 1 && size(body) > BUD; mk()) regs = regs.slice(0, regs.length >> 1);
    for (const el of grp.slice(regs.length).flat()) dirty.add(el);
    need ||= dirty.size || h.more || vals.more;
    // fail: what this sync carried stays stale, retried or not.
    // ok: no new stream and no clear of a since this sync began.
    const ok = (a) => g == gen && !(cut.get(a) > c0);
    const fail = () => {
      for (const el of regs.flat()) if (chs(el).every(ok)) bad.add(el);
      for (const a of vals) if (ok(a)) fv.add(a);
      for (const k of h.keys || []) fr.add(k);
    };
    try {
      // Nothing to read: a bump only regions and records elsewhere hear.
      if (!regs.length && !vals.length && !nrec) return;
      const res = await post('/__gofastr/live', body, 1), s = res.status;
      if (g != gen) return;
      // A sync can exceed a bound (413), miss its deadline (503) or
      // fail on a single unanswered join (500). Halve the regions and
      // values, then the record bytes, then send each kind alone.
      // Only a lone 413 stops retrying.
      if (s == 413 || s == 500 || s == 503) {
        const n = Math.max(regs.length, vals.length);
        if (n > 1) lim = n >> 1;
        else if (nrec > 1) rb = size({ recs: h.recs, fields: h.fields }) >> 1;
        else if (!!regs.length + !!vals.length + !!nrec > 1) solo = 3;
        else if (s == 413) return fail();
        throw 0;
      }
      if (!res.ok || res.redirected) {
        if (res.status >= 500 || res.status == 429) throw 0;
        return fail();
      }
      // An address cleared while the sync ran takes nothing from it, and
      // after a stream admitted since, whose viewer may differ, nothing does.
      // A record follows no address: after any clear its answer is read
      // again, and only what it lost applies.
      const d = await res.json();
      if (ok()) L.took?.(d, cg != c0);
      NS._liveV?.take(d, ok);
      await L.take?.(d, regs, (el) => ok() && chs(el).every(ok));
      retry = 0;
      // An answer a new stream made moot settles nothing.
      if (g == gen) {
        for (const el of regs.flat()) bad.delete(el);
        for (const a of vals) fv.delete(a);
        if (cg == c0) for (const k of h.keys || []) fr.delete(k);
      }
    } catch {
      if (g != gen) return;
      fail();
      // What failed goes behind what waits of its kind, so one region,
      // value or record that keeps failing holds up none of the rest.
      for (const el of regs.flat()) dirty.add(el);
      h.back?.();
      NS._liveV?.again(vals);
      need = true;
      retry = Math.min(1e4, retry * 2 || 250);
    } finally {
      mark();
      busy = false;
      runs++;
      end = 2 * Date.now() - end;
      kick();
    }
  }

  // hit marks what a bump on address k re-reads: every region that
  // follows k, unless it shows one record whose tag r leaves out, and the
  // held records r names, every one when r is absent (an unkeyed bump).
  function hit(k, r) {
    L.log?.(k, r);
    for (const el of document.querySelectorAll(RG + '[' + CH + '~="' + CSS.escape(k) + '"]')) if (!r || !el.hasAttribute(RT) || r.includes(el.getAttribute(RT))) dirty.add(el);
    L.hitRecs?.(r);
    need = true;
  }

  // batch applies a batch frame's entries, or a write's receipt. An
  // effect is a commit's bump of one address, or its patch to one
  // revision there; an entry whose effects all applied already (through
  // the other path) is skipped.
  function batch(list) {
    const now = Date.now();
    for (const [x, t] of xs) if (now - t > XT) xs.delete(x);
    for (const it of list || []) {
      const x = (it.x == null ? [] : [].concat(it.x)).map((c) => c + ' ' + it.k + (it.p ? ' ' + it.v : ''));
      if (x.length && x.every((c) => xs.has(c))) continue;
      for (const c of x) { xs.delete(c); xs.set(c, now); if (xs.size > XS) xs.delete(xs.keys().next().value); }
      if (it.p) NS._liveV?.patch(it.k, it.pv, it.v, it.p);
      else NS._liveV?.bump(it.k, it.q); // q: a patch sent without its data, read again and not counted
      hit(it.k, it.r);
    }
  }

  // clear empties, at once, everything that follows an address the
  // viewer lost, a dirty form included, and reads every held record
  // again: a field outside the regions follows no address.
  function clear(list) {
    cg++;
    for (const a of list) {
      st.delete(a);
      fv.delete(a);
      denied.add(a);
      cut.set(a, cg);
      L.log?.(a);
      for (const el of document.querySelectorAll(RG + '[' + CH + '~="' + CSS.escape(a) + '"]')) { dirty.delete(el); bad.delete(el); L.empty?.(el); }
      NS._liveV?.clear(a);
    }
    L.hitRecs?.();
    need = true;
  }

  // ready starts a stream, a rejoin beside the open one included: the
  // old stream may have held a bump it never sent, and the viewer may
  // have changed, so the page reads everything again at once, whatever
  // failed syncs backed off or shrank to, and an answer read before it applies
  // nothing. What the stream refused empties at once.
  function ready(m) {
    const a = here(), j = fit(a)[0], skip = a.filter((x) => !j.includes(x));
    gen++;
    st.clear();
    sk = new Set([...(m.skipped || []), ...skip]);
    denied = new Set();
    clear(m.denied || []);
    if (skip.length) console.warn('[gofastr] live: past the join bounds, not followed:', skip);
    clearTimeout(timer);
    timer = retry = solo = 0;
    lim = MAX;
    rb = RB;
    all();
    setChange();
  }

  // redo re-reads everything, and joins the refused addresses again: a
  // lost frame or a reset may have hidden a grant.
  const redo = () => { all(); if (denied.size) NS.sseRejoin?.(); };

  function frame(e, es) {
    const id = +e.lastEventId || 0, l = last.get(es);
    // A skipped id on this stream is a lost frame: everything may be stale.
    if (l && id > l + 1) redo();
    if (id) last.set(es, id);
    let m;
    if (e.type == 'live') try { m = JSON.parse(e.data); } catch {}
    if (m?.clear) clear(m.clear);
    if (m?.ready) ready(m);
    if (m?.b) batch(m.b);
    if (m?.r || m?.recheck) redo();
    if (m?.stale) { st.clear(); for (const a of m.stale) st.add(a); }
    if (m?.fresh) st.clear();
    if (m?.clear || m?.ready || m?.stale || m?.fresh) mark();
    kick();
  }

  // stale re-reads what follows an address past the join bounds, which
  // no stream carries.
  const stale = () => { for (const a of sk) { hit(a); NS._liveV?.bump(a, 1); } };

  // Writes carry the page's addresses, and their answers what the
  // write's commits bumped on them, applied before the stream's frame.
  // The addresses past the join bounds have no receipt: a write re-reads
  // them.
  const f0 = NS.fetch;
  NS.fetch = (u, o) => {
    const m = String(o?.method || 'GET').toUpperCase(), j = /^(GET|HEAD)$/.test(m) || o.headers instanceof Headers || new URL(u.url || u, location.href).origin != location.origin ? '' : fit(here())[1];
    if (!j) return f0(u, o);
    return f0(u, { ...o, headers: { ...o.headers, 'X-Gofastr-Live-Want': j } }).then((r) => {
      try {
        const d = JSON.parse(r.headers.get('X-Gofastr-Live-Changes') || '{}');
        if (d.r) all();
        batch(d.b);
      } catch {}
      stale();
      kick();
      return r;
    });
  };

  document.addEventListener('visibilitychange', () => { if (!document.hidden) stale(); kick(); });

  // What live-region, live-value and live-write work through.
  // rd: a stream was admitted, so a module loading later reconciles
  // what it holds. reread: a write whose answer did not carry the record
  // syncs the records again; reread(1) syncs every region too. runs: odd while a
  // sync is in flight, and moves with every one.
  Object.assign(L, { post, chs, kick, rd: () => gen, want: () => { need = true; kick(); }, reread: (a) => { if (a) allR = true; L.hitRecs?.(); need = true; kick(); }, runs: () => runs });
  (NS._moduleScanners ||= {}).live = scan;
  NS._live = frame;
  scan(document);
  // The stream opens once this module can name what it joins.
  NS._moduleScanners.sse?.();
})();
