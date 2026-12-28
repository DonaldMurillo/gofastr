// GoFastr runtime module, SSE island stream
// apply (the kernel's scanner hook fires on gofastr:navigate — cached
// Attributes: data-cui-push.
(() => {
  'use strict';
  const NS = window.__gofastr ||= {};

  // The live transport and any pending reconnect timer, held at module
  // scope so the pagehide handler below can tear them down.
  let source = null, next = null, rj = 0;
  // away: between pagehide and pageshow nothing opens a stream, or the
  // kernel's scan of a late DOM insertion would reopen the one just closed.
  let retryTimer = 0, away = 0;

  // One live status object. Mutated in place, never reassigned, so
  // every reference (banner poll, app listener) sees updates.
  const status = NS.sseStatus = { connected: false, lastEventAt: 0, retryCount: 0 };
  const emit = () => document.dispatchEvent(new CustomEvent('gofastr:sse-status', { detail: status }));

  // remintSession recovers an idle page whose session token died under
  // it (server restart, key rotation, or 30-day expiry). An EventSource
  function remintSession() {
    return NS.fetch('/__gofastr/session', { method: 'POST', credentials: 'same-origin' })
      .then((r) => (r.ok && !r.redirected ? r.json() : null))
      .then((j) => {
        if (!j?.sessionId) return;
        const m = document.querySelector('meta[name="gofastr-sse"]');
        if (m) m.content = m.content.replace(/([?&]session=)[^&]*/, (_, p) => p + j.sessionId);
      })
      .catch(() => {});
  }

  // The live-data module (core-ui/live) gets every frame of the stream
  // it reads, with that stream, for its ids, and reads the live ones.
  const live = (e, es) => NS._live?.(e, es);

  // solo: this page holds its own stream. Tabs share one (sse-tabs) only
  // under the tag the server gave their viewer (tab=), which a page with
  let deaf = !window.BroadcastChannel;
  const address = () => document.querySelector('meta[name="gofastr-sse"]')?.content;
  const solo = () => {
    const url = address();
    return deaf || !!document.querySelector('[data-cui-push]') || !/[?&]tab=[^&]/.test(url) || url == NS._tabs?.moved;
  };

  // open starts a stream joining the channel addresses core-ui/live
  // names (again: beside the open one). The newest stream to answer
  function open(again) {
    const sseUrl = address();
    if (!sseUrl) return null;
    const j = NS._liveJ?.(again);
    const es = !solo() && NS._tabs?.(sseUrl, j) || new EventSource(sseUrl + (j ? '&j=' + j : ''));
    const on = () => es == source;

    es.onopen = () => {
      if (!on()) return;
      status.connected = true;
      status.retryCount = 0;
      status.lastEventAt = Date.now();
      emit();
    };

    es.addEventListener('island', (event) => {
      if (!on() && es != next) return;
      // Refresh on every frame; no event dispatch (too chatty).
      status.lastEventAt = Date.now();
      if (on()) live(event, es);
      try {
        const { island, html } = JSON.parse(event.data);
        if (island === undefined || html === undefined) return;
        // Escape the server-supplied island name before it enters the
        // CSS attribute selector, a crafted name (e.g. `x"], [data-…`)
        const el = document.querySelector('[data-cui-push][data-island="' + CSS.escape(String(island)) + '"]');
        if (!el) return;
        el.innerHTML = NS._html?.(html) ?? html;
        // A server-pushed island can introduce a [data-cui-comp] the
        // page hadn't carried, load its component CSS, same as every
        NS.scanAndLoadCSS?.(el);
        el.classList.add('island-updated');
        setTimeout(() => el.classList.remove('island-updated'), 1000);
      } catch { /* ignore malformed SSE frames */ }
    });
    es.addEventListener('live', (e) => {
      // A rejoined stream's first frame retires the one it replaces, or
      // takes over from one that failed meanwhile: no reconnect is owed.
      if (es == next) {
        source?.close();
        source = es;
        next = null;
        rj = 0;
        clearTimeout(retryTimer);
        retryTimer = 0;
        status.connected || es.onopen();
      }
      if (!on()) return;
      status.lastEventAt = Date.now();
      live(e, es);
    });

    es.onerror = () => {
      // The error belongs to THIS stream: close it. A rejoin that failed
      // beside the open stream tries again, later each time, on the one
      es.close();
      if (es == next) {
        next = null;
        if (source) return void (retryTimer = setTimeout(rejoin, rj = Math.min(6e4, rj * 2 || 2e3)));
      } else if (!on()) return;
      status.connected = false;
      status.retryCount++;
      emit();
      source = null;
      // A rejoin still opening takes over when it answers.
      if (next) return;
      // After repeated failures the cause is more likely a dead token
      // than a flapping network, attempt a re-mint (throttled to every
      if (status.retryCount >= 2 && status.retryCount % 2 === 0) remintSession();
      const retryCeiling = Math.min(60000, 3000 * 2 ** Math.min(status.retryCount - 1, 5));
      clearTimeout(retryTimer);
      retryTimer = setTimeout(connect, Math.round(retryCeiling * (0.5 + Math.random() / 2)));
    };
    return es;
  }

  function connect() {
    // One stream at a time: a connect while one is open (a rescan
    // racing the retry timer), or while a rejoin that will take over is
    if (source || next || away) return;
    if (!solo() && !NS._tabs) return void NS.loadModule('sse-tabs').catch(() => { deaf = true; }).then(demand);
    clearTimeout(retryTimer);
    retryTimer = 0;
    source = open();
  }

  // rejoin opens the stream for what the page now follows beside the
  // open one, in place of a rejoin waiting to try again; with none open,
  function rejoin() {
    if (!source) return demand();
    clearTimeout(retryTimer);
    retryTimer = 0;
    next?.close();
    next = open(1);
  }

  // The push-target selector, kept in one place with the kernel's
  // marker row (frag/boot.js) and the preload mirror (preload.go):
  // Attributes: data-cui-live-ch.
  const PUSH_TARGETS = '[data-cui-push],[data-hui-system-offline]';
  const want = () => !away && (document.querySelector(PUSH_TARGETS) || NS._liveJ && document.querySelector('[data-cui-live-ch]'));

  // demand is the open/close decision: the stream exists only while
  // the live document holds a push target. Called at module load,
  // runs on gofastr:navigate — cached replays included), when a
  function demand() {
    if (want()) {
      // The page's last pushed island left, or its first came in, or an
      // answer named another viewer for the page.
      if (source && (!source.shared != solo() || source.shared && source.shared != address())) {
        next?.close();
        source.close();
        source = next = null;
      }
      if (!source && !retryTimer) connect();
      return;
    }
    clearTimeout(retryTimer);
    retryTimer = 0;
    next?.close();
    next = null;
    if (source) {
      source.close();
      source = null;
    }
    if (status.connected || status.retryCount) {
      status.connected = false;
      status.retryCount = 0;
      emit();
    }
  }

  // The kernel runs every LOADED module's scanner after each apply and
  // on DOM insertion; gofastr:fill is the parts module's landing event
  NS._moduleScanners ||= {};
  NS._moduleScanners.sse = demand;
  window.addEventListener('gofastr:fill', demand);
  // The kernel's MutationObserver hands only ADDED nodes to the
  // scanners, so a removal-only change (a dismissed widget holding the
  new MutationObserver((ms) => {
    if ((source || retryTimer) && ms.some((m) => m.removedNodes.length)) demand();
  }).observe(document.documentElement, { childList: true, subtree: true });

  // bfcache lifecycle. On a hard navigation Chrome puts the outgoing
  // page into the back/forward cache WITHOUT closing its EventSource:
  addEventListener('pagehide', () => {
    clearTimeout(retryTimer);
    retryTimer = 0;
    away = 1;
    next?.close();
    next = null;
    if (source) {
      source.close();
      source = null;
    }
    // Silent: the page is going away, holders re-learn the state from
    // onopen's emit after the pageshow reconnect.
    status.connected = false;
  });
  addEventListener('pageshow', (e) => {
    away = 0;
    if (e.persisted && !source) demand();
  });

  // remintSession runs only while the stream is open (it is the
  // onerror recovery path), so a page with NO push target — no stream,
  NS.connectSSE = connect;
  NS.sseRejoin = rejoin;
  demand();

  (NS.loadedModules ||= {}).sse = true;
})();
