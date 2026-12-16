// Live writes: a [data-cui-live-m] trigger changes one field of one
// record at once, then the server answers. core-ui/live registers this
// file as the `live-write` behaviour; it requires `live`, whose record
// store (window.__gofastr._liveW) holds what each field confirmed and
// what is pending. The element shows the newest pending prediction,
// HTML the server rendered into the trigger; an ack or a 409 moves the
// confirmed value only to a newer version, so a rejected write never
// reverts a newer one that succeeded.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.['live-write']) return;
  (NS.loadedModules ||= {})['live-write'] = true;
  const { recs, rec, slot, paint, learn, raise, post, state, split, stale } = NS._liveW;

  // A click writes one field. Per field, one write is in flight and one
  // waits; a newer click replaces the waiting one. Per record, one
  // request is in flight.
  function write(t) {
    const a = (n) => t.getAttribute(n), [e, col] = split(a('data-cui-live-set') || ''), id = a('data-cui-live-id'), m = a('data-cui-live-m');
    if (!e || !col || !id || !m) return;
    const r = rec(e, id);
    raise(r, a('data-cui-live-version') || '', false);
    const w = { m, col, val: a('data-cui-live-value') ?? '', h: a('data-cui-live-html'), k: crypto.randomUUID?.() || Date.now().toString(36) + Math.random().toString(36).slice(2), b: r.v, n: r.n, t };
    const i = r.q.findIndex((x) => x.col == col);
    if (i < 0) r.q.push(w);
    else { state(r.q[i].t, ''); r.q[i] = w; }
    state(t, 'pending');
    paint(r, col);
    pump(r);
  }

  // pump sends a record's next write. The base version is the newest
  // known, unless another session's change arrived since the click:
  // then the click's own base goes, and the server answers 409.
  async function pump(r) {
    if (r.fly || !r.q.length) return;
    const w = r.fly = r.q.shift();
    let res, d = {};
    try {
      res = await post('/__gofastr/live/m/' + encodeURIComponent(w.m), { e: r.e, id: r.id, field: w.col, value: w.val, v: r.n == w.n ? r.v : w.b, k: w.k }, { 'Idempotency-Key': w.k });
      d = await res.json();
    } catch {}
    r.fly = null;
    const ok = res?.ok && !res.redirected, conflict = res?.status == 409;
    if (ok || conflict) { learn(r, d, conflict); stale(); }
    slot(r, w.col).err = !ok;
    state(w.t, ok ? '' : 'error');
    paint(r, w.col);
    pump(r);
  }

  document.addEventListener('click', (e) => {
    const t = e.target.closest?.('[data-cui-live-m]');
    if (!t || e.defaultPrevented) return;
    e.preventDefault();
    write(t);
  });
  // Leaving the page drops the writes not yet sent, and shows it; a
  // write in flight settles.
  addEventListener('gofastr:navigate', () => {
    for (const r of recs.values()) {
      for (const w of r.q.splice(0)) { slot(r, w.col).err = true; state(w.t, 'error'); paint(r, w.col); }
    }
  });
  (NS._moduleScanners ||= {})['live-write'] = () => {};
})();
