// GoFastr runtime module, loading
// Attributes: data-cui-loading, data-cui-after, data-cui-min, data-cui-loadstate.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  const _liveLoading = [];
  const findLoadingTpl = (addr) => {
    if (!addr) return null;
    for (const el of document.querySelectorAll('template[data-cui-loading]')) {
      if (el.getAttribute('data-cui-loading') === addr) return el;
    }
    return null;
  };
  const _showLoading = (e) => {
    if (!e.el.isConnected) return;
    // A superseded navigation's entry can still show on this region (its
    // fetch has not settled). Its park holds the region's original nodes
    const prev = _liveLoading.find((p) => p.el === e.el && p.shown);
    if (prev) {
      e.park = prev.park;
      prev.park = null;
      prev.shown = false;
      _liveLoading.splice(_liveLoading.indexOf(prev), 1);
      e.el.replaceChildren();
    } else {
      e.park = document.createElement('div');
      e.park.hidden = true;
      document.body.appendChild(e.park);
      while (e.el.firstChild) e.park.appendChild(e.el.firstChild);
    }
    e.el.appendChild(e.tpl.content.cloneNode(true));
    if (NS.scanAndLoadCSS) NS.scanAndLoadCSS(e.el);
    e.el.setAttribute('data-cui-loadstate', 'shown');
    e.shownAt = performance.now();
    e.shown = true;
    _liveLoading.push(e);
  };
  // Success settle: the apply already replaced the region's children;
  // drop the park and the state mark.
  const _settleLoading = (e) => {
    if (e.timer) { clearTimeout(e.timer); e.timer = 0; }
    const i = _liveLoading.indexOf(e);
    if (i >= 0) _liveLoading.splice(i, 1);
    if (!e.shown) return;
    if (e.park) { e.park.remove(); e.park = null; }

    if (e.el.isConnected) e.el.removeAttribute('data-cui-loadstate');
    e.shown = false;
  };
  // Failure/supersede restore: the parked nodes come back EXACTLY —
  // same nodes, so input values, listeners and island state survive.
  const _restoreLoading = (e) => {
    if (e.timer) { clearTimeout(e.timer); e.timer = 0; }
    const i = _liveLoading.indexOf(e);
    if (i >= 0) _liveLoading.splice(i, 1);
    if (!e.shown) return;
    if (e.park) {
      if (e.el.isConnected) e.el.replaceChildren(...e.park.childNodes);
      e.park.remove();
      e.park = null;
    }
    if (e.el.isConnected) e.el.removeAttribute('data-cui-loadstate');
    e.shown = false;
  };
  // P9-ANIM helpers shared by the loading apply paths: claimEntry
  // retires a region's PENDING entry (its After timer never fired
  const claimEntry = (e) => {
    if (!e) return;
    if (e.timer) { clearTimeout(e.timer); e.timer = 0; }
    _settleLoading(e);
  };
  // P9-ANIM: set the exit state and wait for its animation. The cap
  // (400ms) covers author CSS with no exit animation (animationend
  const _exitLoading = (e) => new Promise((res) => {
    if (!e.el.isConnected) { res(); return; }
    let done = false;
    const fin = (ev) => {
      if (ev && ev.target !== e.el) return;
      if (done) return;
      done = true;
      clearTimeout(timer);
      e.el.removeEventListener('animationend', fin);
      res();
    };
    e.el.addEventListener('animationend', fin);
    const timer = setTimeout(fin, 400);
    e.el.setAttribute('data-cui-loadstate', 'exit');
  });
  const holdExit = async (e) => {
    if (!e || !e.shown) return;
    const hold = e.min - (performance.now() - e.shownAt);
    if (hold > 0) await new Promise((r) => { setTimeout(r, hold); });
    await _exitLoading(e);
    _settleLoading(e);
  };

  NS._navHooks.loading = {
    // The parts module's regions ride the same machinery.
    show: _showLoading,
    settle: _settleLoading,
    restore: _restoreLoading,
    claim: claimEntry,
    holdExit,

    // Seam (frag/nav.js busy block): schedule every marked region's
    // loading content. Outlets (by outlet address), areas (by area
    schedule(o) {
      const { marks, path, epoch, parts } = o;
      const P = NS._navHooks.parts;
      const m = NS._navHooks.envelope?.manifest(path);
      const en = (m && m.entry) || {};
      // The manifest's loading projection: raw fields, normalized
      // here (kernel passes the route table through untouched).
      const rl = en.loading ? { html: en.loading, after: en.loadingAfter || 0, min: en.loadingMin || 0 } : null;
      const shows = [];
      for (const el of marks) {
        const isSlot = !!el.getAttribute('data-cui-layout-slot');
        let tpl = findLoadingTpl(el.getAttribute('data-cui-outlet')
          || el.getAttribute('data-cui-area')
          || el.getAttribute('data-cui-layout-slot'));
        let after = tpl ? (+tpl.getAttribute('data-cui-after') || 0) : 0;
        let min = tpl ? (+tpl.getAttribute('data-cui-min') || 0) : 0;
        if (parts && tpl && P) {
          const a = el.getAttribute('data-cui-outlet');
          if (a && parts.addrs.includes(a)) {
            P.claimEntry(parts, a, { el, tpl, after: Math.max(0, after), min: Math.max(0, min), epoch });
            continue;
          }
        }
        if (!tpl && isSlot && rl && rl.html) {
          tpl = document.createElement('template');
          tpl.innerHTML = NS._html?.(rl.html) ?? rl.html;
          after = rl.after || 0;
          min = rl.min || 0;
        }
        if (!tpl) continue;
        shows.push({
          el, tpl,
          after: Math.max(0, after),
          min: Math.max(0, min),
          epoch, timer: 0, shown: false, park: null,
        });
      }
      for (const e of shows) {
        e.timer = setTimeout(() => { if (NS._navLive(e.epoch)) _showLoading(e); }, e.after);
      }
      const st = {
        shows,
        // The regions this navigation's apply REPLACED (the slot and
        // the fill targets it wrote). A commit may apply
        applied: new Set(),
        // P9-A/P9-ANIM: honor Min across every shown loading region —
        // ONE hold for the whole apply transaction (the seed merge is
        async wait() {
          let hold = 0;
          for (const e of shows) {
            if (e.shown) hold = Math.max(hold, e.min - (performance.now() - e.shownAt));
          }
          if (hold > 0) {
            await new Promise((r) => { setTimeout(r, hold); });
          }
          if (shows.some((e) => e.shown)) {
            await Promise.all(shows.filter((e) => e.shown).map(_exitLoading));
          }
        },
        // The apply sweep: a shown entry settles when the apply
        // REPLACED its region and restores otherwise. A region the
        sweep() {
          for (const e of _liveLoading.slice()) {
            if (st.applied.has(e.el)) _settleLoading(e);
            else _restoreLoading(e);
          }
        },
        // Every entry still shown restores: failure, abort, and a
        // superseded navigation, whose region still holds its clone
        finish() {
          for (const e of shows) _restoreLoading(e);
        },
      };
      return st;
    },
  };
  (NS.loadedModules ||= {}).loading = true;
})();
