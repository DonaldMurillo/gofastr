// Live writes: a [data-cui-live-m] trigger changes one field of one
// record at once, then the server answers. core-ui/live registers this
// file as the `live-write` behaviour; it requires `live-field`, whose
// record store (window.__gofastr._liveW) holds what each field confirmed
// and what is pending. The element shows the newest pending prediction,
// HTML the server rendered into the trigger; a write's answer moves the
// confirmed value to its version when that is newer or the same, never
// older, so a rejected write never reverts a newer one that succeeded.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};
  if (NS.loadedModules?.['live-write']) return;
  (NS.loadedModules ||= {})['live-write'] = true;
  const L = NS._liveW, { recs, rec, slot, paint, learn, raise, newer, ord, post, split, reread, runs } = L;
  // state marks a field or trigger pending (aria-busy too), failed or
  // neither; live paints fields through it.
  const state = L.state = (el, s) => {
    if (!el) return;
    if (s) el.setAttribute('data-state', s); else el.removeAttribute('data-state');
    if (s == 'pending') el.setAttribute('aria-busy', 'true'); else el.removeAttribute('aria-busy');
  };

  // say shows a failed write as an error toast, which is announced, or
  // with no toast runtime reads it out in the page's polite live region,
  // emptied first so the same words twice are read twice.
  let tm = 0;
  function say(text) {
    if (NS._toastOrFallback) return NS._toastOrFallback({ variant: 'error', title: text, ttl: 6000 });
    let n = document.getElementById('cui-live-status');
    if (!n) {
      n = document.createElement('div');
      n.id = 'cui-live-status';
      n.setAttribute('role', 'status');
      n.setAttribute('aria-live', 'polite');
      n.className = 'cui-visually-hidden';
      document.body.append(n);
    }
    n.textContent = '';
    clearTimeout(tm);
    tm = setTimeout(() => { n.textContent = text; }, 50);
  }

  // A click writes one field. Per field, one write is in flight and one
  // waits; a newer click replaces the waiting one. Per record, one
  // request is in flight.
  function write(t) {
    const a = (n) => t.getAttribute(n), [e, col] = split(a('data-cui-live-set') || ''), id = a('data-cui-live-id'), m = a('data-cui-live-m'), v = a('data-cui-live-version') || '';
    if (!e || !col || !id || !m) return;
    const r = rec(e, id);
    // A trigger's unordered version may be older than what a sync
    // brought since; it counts only for a record this page knows nothing of.
    if (!r.v || ord(v) && ord(r.v)) raise(r, v, false);
    // The base is the version the page shows: one that arrived behind
    // a write's prediction (r.u) has not been seen.
    const w = { m, col, val: a('data-cui-live-value') ?? '', h: a('data-cui-live-html'), b: r.u ? r.p : r.v, n: r.n, t };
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
    const g = runs(), base = r.n == w.n ? r.v : w.b;
    try {
      res = await post('/__gofastr/live/m/' + encodeURIComponent(w.m), { e: r.e, id: r.id, field: w.col, value: w.val, v: base, fs: [...r.s.keys()] });
      d = await res.json();
    } catch {}
    r.fly = null;
    const ok = res?.ok && !res.redirected, conflict = res?.status == 409, own = ok && d.v, c = ok && d.cur;
    // An ack's v is the version this write committed; cur is the record
    // as it reads after. A version a sync brought while the write was in
    // flight, or a cur, past the write's own is another session's
    // change, so a waiting write keeps its own base.
    if (own) raise(r, own, false);
    if (r.u && (!own || newer(r.v, own))) r.n++;
    r.u = 0;
    if (c || conflict) learn(r, c || d, conflict || newer(c.v, own), 1, w.col);
    // No answer, a server failure, or an ack without the record or its
    // own version: the write may have committed unseen, so the records
    // sync again. So does an ack at an unordered version while a sync
    // ran: that sync's older answer may land after it and look newer.
    const lost = !res || res.status >= 500, s = slot(r, w.col);
    if (lost || ok && !(c && own) || own && !ord(own) && (g & 1 || runs() != g)) reread();
    // A write with no answer or a 5xx may have committed, but no version
    // that arrives says by which commit: its answer and receipt are gone,
    // a stream entry's commit id is not tied to this request, and a sync
    // names none. So its error stays (lost keeps learn from clearing it)
    // until a later write of the field is answered.
    s.err = !ok;
    s.lost = lost;
    // A trigger clicked again keeps its pending state; a success clears
    // the error a sibling trigger for the same field shows.
    if (!r.q.some((x) => x.t == w.t)) state(w.t, ok ? '' : 'error');
    if (ok) for (const b of document.querySelectorAll('[data-cui-live-set="' + CSS.escape(r.e + '.' + w.col) + '"][data-cui-live-id="' + CSS.escape(r.id) + '"][data-state=error]')) state(b, '');
    if (!ok) say(d.error || (conflict ? NS.say('live.write_conflict', 'Not saved: someone else changed this first.') : NS.say('live.write_failed', 'Could not save that change.')));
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
