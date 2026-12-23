// GoFastr runtime module, SSE island stream
//
// Connects to the framework's server-side SSE bus declared on the
// page via <meta name="gofastr-sse" content="<url>"> and reflects
// "island" events into matching [data-cui-push][data-island] regions. The transport
// is one long-lived EventSource per session; the bus multiplexes
// updates by event type so multiple islands share one connection.
//
// ON DEMAND, not always: the meta means "SSE is available", never
// "open it". The stream opens only while the live document holds a
// PUSH TARGET, and closes when the last one leaves — an open stream
// holds one of the browser's six HTTP/1.1 connections per host, so a
// page that takes no pushes must not hold one. A push target is:
//   - an explicit [data-cui-push] subscriber for background updates.
//   - the offline banner ([data-hui-system-offline], the connection
//     banner built from NetworkRetryBanner): it reads the sseStatus
//     this module mirrors, so it needs the stream to have a state.
// The scan (demand below) runs at module load, after every navigation
// apply (the kernel's scanner hook fires on gofastr:navigate — cached
// replays included), when a deferred part lands (gofastr:fill — a
// part can carry the page's only island), on DOM insertion (the
// kernel's MutationObserver runs the same scanner hook), and on DOM
// removal while the stream is open (this module's own observer).
//
// Connection state is mirrored onto window.__gofastr.sseStatus
// ({ connected, lastEventAt, retryCount }), one object mutated in
// place so holders (NetworkRetryBanner, app code) keep a live
// reference. Transitions (connect / disconnect) announce a
// `gofastr:sse-status` CustomEvent on document; per-frame updates
// only touch lastEventAt silently. The banner reads lastEventAt to
// spot a silent link and listens for the event to re-probe health
// on reconnect.
//
// Loads on demand:
//   - core looks for a [data-cui-push] subscriber or offline banner
//     at boot and after every apply; if one is
//     present, idle-loads this module.
//   - reconnects on transport error with capped, jittered exponential backoff.
//   - shares one transport between the tabs of a session: one tab holds
//     it and passes its frames on to the others (sse-tabs).
//     A page with a [data-cui-push] island or presence holds its own.
//   - closes the transport on pagehide and re-establishes it on a
//     bfcache restore (pageshow.persisted). See the lifecycle block.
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
  // onerror can't see the 401 that handleSSE returns, so a purely idle
  // page, one that never navigates, would otherwise reconnect-loop
  // forever on the dead stream id. POST /__gofastr/session mints a fresh
  // token (Set-Cookie) and returns its bare id; we rewrite the stream
  // meta so the next connect() uses an id that matches the new cookie.
  // Same-origin + credentials so the cookie round-trips. Best-effort.
  // A followed 3xx is another URL's JSON, never a minted id.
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
  // presence has none of, since presence counts the page itself. A pushed
  // island cannot read again what a change of holder drops. deaf: this
  // browser cannot share.
  let deaf = !window.BroadcastChannel;
  const address = () => document.querySelector('meta[name="gofastr-sse"]')?.content;
  const solo = () => {
    const url = address();
    return deaf || !!document.querySelector('[data-cui-push]') || !/[?&]tab=[^&]/.test(url) || url == NS._tabs?.moved;
  };

  // open starts a stream joining the channel addresses core-ui/live
  // names (again: beside the open one). The newest stream to answer
  // replaces the one it was opened beside, so a change of what the page
  // follows never leaves a gap (make-before-break); until then the open
  // one keeps delivering, and island frames from both apply.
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
        // would otherwise re-target the write to an unintended element,
        // or throw an invalid-selector error that silently drops the
        // legitimate island's update. Matches the CSS.escape pattern in
        // widgets.js / headless-feedback.
        const el = document.querySelector('[data-cui-push][data-island="' + CSS.escape(String(island)) + '"]');
        if (!el) return;
        el.innerHTML = NS._html?.(html) ?? html;
        // A server-pushed island can introduce a [data-cui-comp] the
        // page hadn't carried, load its component CSS, same as every
        // other innerHTML swap path (nav/signals/poll/widgets).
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
      // retry timer; with the open one gone too, the page reconnects.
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
      // other failure past the 2nd, so a genuine outage doesn't hammer
      // /session). The rewrite lands on the meta; the reconnect below
      // picks it up on this or the next cycle. Reconnect timing is NOT
      // blocked on the re-mint (a hung fetch must not stall recovery).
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
    // opening, must not orphan it.
    if (source || next || away) return;
    if (!solo() && !NS._tabs) return void NS.loadModule('sse-tabs').catch(() => { deaf = true; }).then(demand);
    clearTimeout(retryTimer);
    retryTimer = 0;
    source = open();
  }

  // rejoin opens the stream for what the page now follows beside the
  // open one, in place of a rejoin waiting to try again; with none open,
  // demand decides.
  function rejoin() {
    if (!source) return demand();
    clearTimeout(retryTimer);
    retryTimer = 0;
    next?.close();
    next = open(1);
  }

  // The push-target selector, kept in one place with the kernel's
  // marker row (frag/boot.js) and the preload mirror (preload.go):
  // explicit subscribers plus the offline banner that reads sseStatus.
  // A new stream-status reader is a new push target and belongs here AND
  // there — a target the selector misses is a page whose stream never
  // opens. The live-data markers are the exception: core-ui/live
  // requires this module, so loading it loads this one, and content that
  // follows a channel ([data-cui-live-ch]) counts only once that module
  // can name what the stream joins.
  const PUSH_TARGETS = '[data-cui-push],[data-hui-system-offline]';
  const want = () => !away && (document.querySelector(PUSH_TARGETS) || NS._liveJ && document.querySelector('[data-cui-live-ch]'));

  // demand is the open/close decision: the stream exists only while
  // the live document holds a push target. Called at module load,
  // after every navigation apply (through the scanner hook the kernel
  // runs on gofastr:navigate — cached replays included), when a
  // deferred part lands (gofastr:fill), and on DOM insertion (the
  // kernel's MutationObserver runs the same hook). Always scans the
  // DOCUMENT, never the passed root: a navigation can REMOVE the last
  // target anywhere in the tree, so no region-scoped answer is sound.
  // A deliberate close cancels the pending reconnect and clears
  // retryCount, so a later reopen starts from a clean slate (a stale
  // retry count plus connected:false would read as an outage to a
  // banner arriving on the reopening page).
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
  // and fires for no scanner, so it gets its own listener here (a
  // deferred part can carry the page's only island).
  NS._moduleScanners ||= {};
  NS._moduleScanners.sse = demand;
  window.addEventListener('gofastr:fill', demand);
  // The kernel's MutationObserver hands only ADDED nodes to the
  // scanners, so a removal-only change (a dismissed widget holding the
  // page's only island, a region emptied to text) never reached demand
  // and the stream stayed open. Removals are watched here, and only
  // while a stream is open or reconnecting: closing is the one
  // decision a removal can change.
  new MutationObserver((ms) => {
    if ((source || retryTimer) && ms.some((m) => m.removedNodes.length)) demand();
  }).observe(document.documentElement, { childList: true, subtree: true });

  // bfcache lifecycle. On a hard navigation Chrome puts the outgoing
  // page into the back/forward cache WITHOUT closing its EventSource:
  // the dead page's stream keeps hoarding one of the tab's ~6 per-host
  // HTTP/1.1 connections until the cache entry is evicted, so six
  // SSE-bearing navigations starve the tab and the seventh page never
  // loads. Close the transport when the page is hidden (pagehide fires
  // on both bfcache entry and real unload; closing is correct for
  // either), and re-establish it when the page comes back out of the
  // cache (pageshow.persisted). demand() re-reads the stream meta, so
  // a session re-mint that landed before hiding is honored, and its
  // onopen resets retryCount/lastEventAt and re-announces the status.
  // The retry timer is cleared so a bfcached page's pending reconnect
  // can't fire on restore alongside pageshow's own demand.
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
  // no idle re-mint — recovers a dead session through the next
  // navigation instead: the navigator's session rollover rewrites the
  // stream meta from the X-Gofastr-Session header on every navigation
  // answer (and a whole-document fetch copies the fresh head's meta),
  // so the id is already current when a later page reopens the
  // stream. No timer is added for this: a page that never navigates
  // and never takes pushes has nothing to recover for.
  //
  // Connect through demand(), never blindly: the kernel loaded this
  // module because a push target was on the page, but an idle-slot
  // delay or a fast navigation may have removed it by now.
  NS.connectSSE = connect;
  NS.sseRejoin = rejoin;
  demand();

  (NS.loadedModules ||= {}).sse = true;
})();
