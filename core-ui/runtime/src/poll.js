// GoFastr runtime module, Poll
// Attributes: data-cui-poll, data-cui-poll-src, data-cui-comp.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  const MIN_MS = 5000;
  // setTimeout delays are 32-bit: a value above ~24.8 days wraps and
  // fires IMMEDIATELY, turning a long poll into a tight loop. Cap every
  const MAX_DELAY = 2147483647;
  const arm = (fn, ms) => setTimeout(fn, Math.min(Math.max(0, ms), MAX_DELAY));
  // sameValue: every response decodes a structured value into a fresh
  // object, so an unchanged one is compared by its JSON, the form it
  const sameValue = (prev, next) => {
    if (prev === next) return true;
    if (!prev || !next || typeof prev !== 'object' || typeof next !== 'object') return false;
    try { return JSON.stringify(prev) === JSON.stringify(next); } catch (_) { return false; }
  };
  const stateByEl = new WeakMap();
  const active = new Set();

  // NEAR is how close to the viewport a region counts as on screen, so
  // a region scrolled to is fresh by the time it arrives.
  const NEAR = '200px';
  let seen = null;
  // watch observes el's distance from the viewport. A browser without
  // IntersectionObserver keeps polling as if every region were on screen.
  function watch(el, s) {
    if (typeof IntersectionObserver !== 'function') return;
    if (!seen) {
      seen = new IntersectionObserver((entries) => {
        for (const e of entries) {
          const st = stateByEl.get(e.target);
          if (!st || st.stopped) continue;
          st.offscreen = !e.isIntersecting;
          if (!st.offscreen && st.parked) { st.parked = false; st.tick(true); }
        }
      }, { rootMargin: NEAR });
    }
    seen.observe(el);
  }

  // parseGoDuration parses a Go-style duration string into milliseconds.
  // Supports ns, us, µs, ms, s, m, h, fractions ("1.5m"), and compounds
  function parseGoDuration(s) {
    if (!s) return NaN;
    if (s[0] === '+') s = s.slice(1);
    const re = /(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)/y;
    const MUL = { ns: 1e-6, us: 1e-3, 'µs': 1e-3, 'μs': 1e-3, ms: 1, s: 1000, m: 60000, h: 3600000 };
    let total = 0;
    let consumed = 0; // exec resets lastIndex to 0 on its final miss
    let m;
    while ((m = re.exec(s)) !== null) {
      total += Number(m[1]) * MUL[m[2]];
      consumed = re.lastIndex;
    }
    return consumed === s.length && consumed > 0 ? total : NaN;
  }

  // _clampedMs is the test surface for the clamp rule: parse a
  // data-cui-poll attribute value and return the effective interval
  NS._pollClampedMs = function (raw) {
    const ms = parseGoDuration(raw);
    if (!isFinite(ms) || ms <= 0) return NaN;
    return Math.max(MIN_MS, ms);
  };

  // pollTicked bumps the shared liveness observable (poll analog of
  // sseStatus): one object mutated in place, shared by page + widget
  function pollTicked() {
    const ps = NS.pollStatus || (NS.pollStatus = { ticks: 0, lastTickAt: 0 });
    ps.ticks++;
    ps.lastTickAt = Date.now();
  }

  // isStop: a poll response signals "terminal, stop polling" via the
  // X-Gofastr-Poll-Stop header (truthy: 1/true/yes/on). Empty/0/false
  function isStop(v) {
    return /^(1|true|yes|on)$/i.test((v || '').trim());
  }

  function teardown(el) {
    const s = stateByEl.get(el);
    if (!s) return;
    s.stopped = true;
    if (s.timer) { clearTimeout(s.timer); s.timer = null; }
    if (s.onVisible) document.removeEventListener('visibilitychange', s.onVisible);
    if (seen) seen.unobserve(el);
    stateByEl.delete(el);
    active.delete(el);
    // A region reclaimed because it left the page is unmarked, so the
    // same element polls again if it is re-inserted (wireOne skips a
    if (!el.isConnected) el.__fuiPollWired = false;
  }

  // MAX_HELD is how many ticks in a row a region may be held for the
  // person inside it before it is brought up to date anyway: a status
  const MAX_HELD = 6;

  // within returns the focused element when it is a descendant of el.
  // Focus on el itself does not count: a region made focusable so it
  function within(el) {
    const a = document.activeElement;
    return a && a !== el && a !== document.body && el.contains(a) ? a : null;
  }

  // occupied reports whether someone is working inside el: keyboard
  // focus on one of its descendants, a caret in one of its fields, or
  function occupied(el) {
    const a = within(el);
    if (a) {
      const tag = a.tagName;
      if (tag === 'TEXTAREA' || tag === 'SELECT' || a.isContentEditable) return true;
      if (tag === 'INPUT' && !/^(button|submit|reset|checkbox|radio|image|file|range|color)$/i.test(a.type)) return true;
      try { if (a.matches(':focus-visible')) return true; } catch (_) { return true; }
    }
    const sel = window.getSelection && window.getSelection();
    if (sel && !sel.isCollapsed && sel.rangeCount > 0) {
      return el.contains(sel.anchorNode) || el.contains(sel.focusNode);
    }
    return false;
  }

  // refocus puts focus back on what held it before a swap, when the new
  // markup has the same thing: an element with the same id, else a link
  function refocus(el, was) {
    if (!was) return;
    let to = null;
    try {
      if (was.id) to = el.querySelector('#' + CSS.escape(was.id));
      else if (was.tagName === 'A' && was.getAttribute('href')) {
        const href = was.getAttribute('href');
        for (const a of el.querySelectorAll('a[href]')) if (a.getAttribute('href') === href) { to = a; break; }
      }
      if (to) to.focus({ preventScroll: true });
    } catch (_) { /* a selector the browser refuses: leave focus be */ }
  }

  // A static export has no server to answer a poll, so no timer starts.
  const onStaticHost = () => document.documentElement.hasAttribute('data-cui-static');

  function wireOne(el) {
    if (!el || !el.getAttribute || el.__fuiPollWired || onStaticHost()) return;
    const raw = el.getAttribute('data-cui-poll') || '';
    const src = el.getAttribute('data-cui-poll-src') || '';
    if (!src) return;
    const parsed = parseGoDuration(raw);
    if (!isFinite(parsed) || parsed <= 0) return;
    const base = Math.max(MIN_MS, parsed);
    el.__fuiPollWired = true;
    const s = {
      base, cap: base * 5, current: base,
      timer: null, stopped: false, onVisible: null, tick: null, held: 0,
      offscreen: false, parked: false,
    };
    stateByEl.set(el, s);
    active.add(el);
    // urgent: a refresh the user is looking at (tab regained) fetches at
    // the default priority; a cadence tick is background and yields.
    s.tick = (urgent) => {
      if (s.stopped) return;
      // Self-teardown: element was removed (island swap, SPA nav,
      // or manual removal) without the scanner catching it. The
      if (!el.isConnected) { teardown(el); return; }
      if (document.hidden) return; // visibility handler resumes
      // Far off-screen: no fetch and no re-arm. The observer ticks
      // once the region nears the viewport again.
      if (s.offscreen) { s.parked = true; return; }
      // Single-chain guard: a hidden→visible flip while a fetch is
      // pending must not start a second chain, both would reach
      if (s.inFlight) return;
      s.inFlight = true;
      if (!NS._originOK?.(src)) { s.inFlight = false; return; }
      NS.fetch(NS._lp?.(src) ?? src, {
        headers: { 'Accept': 'text/html', 'X-Gofastr-Poll': '1' },
        credentials: 'same-origin',
        ...(urgent === true ? {} : { priority: 'low' }),
      })
        .then((r) => {
          // An HTTP error must reach .catch so back-off applies,
          // a bare `null` return would skip both success and catch,
          if (!r.ok || r.redirected) throw new Error('poll: HTTP ' + r.status);
          // #192: the server ends the poll by setting
          // X-Gofastr-Poll-Stop on the terminal response. Capture it
          const stop = isStop(r.headers.get('x-gofastr-poll-stop'));
          return r.text().then((html) => ({ html, stop }));
        })
        .then(({ html, stop }) => {
          if (s.stopped || html == null) return;
          s.current = s.base; // success resets any prior back-off
          // Reuse the same per-region swap pattern setSignal uses
          // for html-mode (innerHTML + scanAndLoadCSS): one innerHTML
          // Attributes: data-cui-comp.
          if (!stop && html === s.lastHTML && s.dom !== undefined && el.innerHTML === s.dom) { s.held = 0; pollTicked(); return; }
          if (!stop && (el.querySelector('[data-cui-confirming]') || occupied(el) && s.held < MAX_HELD)) { s.held++; pollTicked(); return; }
          const was = within(el);
          s.held = 0;
          s.lastHTML = html;
          el.innerHTML = NS._html?.(html) ?? html;
          const live = (NS._navBase || NS.currentPath || location.pathname).split('?')[0];
          NS.invalidate?.(NS._unlocalize?.(live) ?? live);
          if (NS.scanAndLoadCSS) NS.scanAndLoadCSS(el);
          refocus(el, was);
          // What the region holds once the modules that dress new
          // markup have run: the next tick compares against it.
          s.dom = undefined;
          setTimeout(() => { if (!s.stopped && s.lastHTML === html) s.dom = el.innerHTML; }, 50);
          pollTicked();
          // Terminal: the body is applied, now end the cadence.
          // teardown sets s.stopped so the .finally below short-circuits
          if (stop) teardown(el);
        })
        .catch(() => {
          // Double the interval, capped at 5× base; the next
          // success resets to base. Network drop → gentle back-off
          s.current = Math.min(s.cap, s.current * 2);
        })
        .finally(() => {
          s.inFlight = false;
          if (s.stopped) return;
          if (!el.isConnected) { teardown(el); return; }
          // ±10% jitter so a page full of polls doesn't synchronise
          // into a thundering herd on every tick.
          const jitter = s.current * (0.9 + Math.random() * 0.2);
          if (s.timer) clearTimeout(s.timer);
          s.timer = arm(s.tick, jitter);
        });
    };
    s.onVisible = () => {
      if (document.hidden) return;
      if (s.timer) { clearTimeout(s.timer); s.timer = null; }
      s.tick(true); // immediate refresh on regain, cadence resumes after
    };
    document.addEventListener('visibilitychange', s.onVisible);
    watch(el, s);
    const firstJitter = base * (0.9 + Math.random() * 0.2);
    s.timer = arm(s.tick, firstJitter);
  }

  function wireAll(root) {
    const scope = root && root.querySelectorAll ? root : document;
    if (scope.matches && scope.matches('[data-cui-poll]')) wireOne(scope);
    if (scope.querySelectorAll) {
      scope.querySelectorAll('[data-cui-poll]').forEach(wireOne);
    }
  }

  // reclaimAndWire: tear down timers for elements that have left the
  // DOM (SPA nav, island swap), then wire any freshly-arrived polls.
  // it on gofastr:navigate and on MutationObserver-added-node batches.
  function reclaimAndWire(root) {
    for (const el of Array.from(active)) {
      if (!el.isConnected) teardown(el);
    }
    wireAll(root);
  }


  // _widgetPoll: the widget-level poll loop (Builder.Poll). It lives in
  // this demand-loaded module, not widgets.js, so widget-bearing pages
  NS._widgetPoll = (cfg, entry) => {
    if (!entry || entry.pollStop || onStaticHost()) return; // already wired (or gone)
    // Math.trunc, NOT `| 0`: bitwise coercion is 32-bit signed, so a
    // legitimate long interval (e.g. Poll(30*24*time.Hour) → 2.59e9 ms)
    const requested = Number(cfg.pollMs);
    if (!Number.isFinite(requested) || requested <= 0) return;
    const base = Math.max(100, Math.trunc(requested));
    const CAP = base * 5;
    let current = base;
    let timer = null;
    let stopped = false;
    let inFlight = false;
    let queued = false; // pollNow landed mid-fetch → re-tick immediately
    // urgent: pollNow after the user's own write, or a regained tab,
    // fetches at the default priority; a cadence tick yields.
    const tick = (urgent) => {
      if (stopped) return;
      if (document.hidden) return; // visibility handler resumes
      // Single-chain guard: a visibility flip (or pollNow) while a
      // fetch is pending must not arm a second timer chain.
      if (inFlight) return;
      inFlight = true;
      if (!NS._originOK?.(cfg.statePath)) { inFlight = false; return; }
      NS.fetch(NS._lp?.(cfg.statePath) ?? cfg.statePath, { headers: { 'X-FUI-Widget': cfg.name, 'X-Gofastr-Poll': '1' }, ...(urgent === true ? {} : { priority: 'low' }) })
        .then((r) => {
          // HTTP errors, and a followed 3xx (another URL's state),
          // must reach .catch so back-off applies.
          if (!r.ok || r.redirected) throw new Error('poll ' + r.status);
          // #192: the server ends the poll by setting
          // X-Gofastr-Poll-Stop on the terminal /state response.
          const stop = isStop(r.headers.get('x-gofastr-poll-stop'));
          return r.json().then((state) => ({ state, stop }));
        })
        .then(({ state, stop }) => {
          if (stopped || !state) return; // dismissed mid-flight: drop
          current = base; // success resets any prior back-off
          for (const k in state) {
            if (!Object.prototype.hasOwnProperty.call(state, k)) continue;
            const prev = Object.prototype.hasOwnProperty.call(NS._signals, k) ? NS._signals[k] : null;
            const next = state[k];
            if (prev && sameValue(prev.value, next)) continue; // skip no-op write
            NS.setSignal(k, next);
          }
          pollTicked();
          // Terminal: the final state is applied, now end the cadence.
          // entry.pollStop sets stopped=true so the .finally below
          if (stop) entry.pollStop();
        })
        .catch(() => {
          // Double the interval, capped at 5x base; reset on next success.
          current = Math.min(CAP, current * 2);
        })
        .finally(() => {
          inFlight = false;
          if (stopped) return;
          if (timer) clearTimeout(timer);
          if (queued) {
            // A mutation's pollNow landed while this fetch was in
            // flight, its response may predate the write. Re-fetch
            queued = false;
            timer = arm(() => tick(true), 0);
            return;
          }
          // ±10% jitter so a page full of polling widgets doesn't
          // synchronise into a thundering herd on every tick.
          const jitter = current * (0.9 + Math.random() * 0.2);
          timer = arm(tick, Math.max(100, jitter));
        });
    };
    const onVisible = () => {
      if (document.hidden) return;
      if (timer) { clearTimeout(timer); timer = null; }
      tick(true); // immediate refresh on regain, then cadence resumes
    };
    document.addEventListener('visibilitychange', onVisible);
    entry.pollStop = () => {
      stopped = true;
      if (timer) { clearTimeout(timer); timer = null; }
      document.removeEventListener('visibilitychange', onVisible);
    };
    // pollNow: immediate authoritative re-fetch, used by dispatchRPC
    // after a successful mutation so the widget reflects its own
    entry.pollNow = () => {
      if (stopped) return;
      if (inFlight) { queued = true; return; } // coalesce; finally re-ticks
      if (timer) { clearTimeout(timer); timer = null; }
      tick(true); // cadence resumes via the tick's own finally
    };
    // Seed the cycle. The initial mount-hydration fetch already ran in
    // widgets.js; this is the first scheduled re-fetch.
    const firstJitter = base * (0.9 + Math.random() * 0.2);
    timer = arm(tick, Math.max(100, firstJitter));
  };

  ((NS._moduleScanners ||= {})).poll = reclaimAndWire;
  (NS.loadedModules ||= {}).poll = true;
  wireAll(document);
})();
