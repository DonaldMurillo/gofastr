// GoFastr runtime module, Widgets
//
// The widget runtime: mountWidget (chrome + dismiss + modal stack),
// openWidget / closeWidget / _mountByName / chrome cache, the
// fui:widget-open / fui:widget-close lifecycle events (#409), and the
// post-swap reattach that keeps app-wide roots alive across shell
// swaps. The
// per-widget data-cui-* primitives now live in demand-loaded sibling
// modules: widgethelpers (charcount, persist-storage, fill-input,
// clear-on-esc, submit-on-enter, disable-when-invalid, tick-elapsed),
// widgetfocus (Escape + Tab focus trap), widgetlinks (deep-link
// push/strip), textarea (autogrow), shortcut (chords). mountWidget
// demand-loads them; re-wiring on remount/poll-swap happens through
// the core rescan loops (each module registers a _moduleScanners entry
// and sets loadedModules).
//
// Loads on demand:
//   - core's marker scanner picks up [data-cui-widget] (SSR-inlined
//     auto-mount widgets) and [data-cui-open] (click triggers) and
//     idle-loads this module.
//   - core's data-cui-open click delegator awaits loadModule('widgets')
//     before calling openWidget.
//   - core's auto-mount loop (the catalog fetch) awaits loadModule('widgets')
//     before iterating mounts.
//
// State stays on window.__gofastr, _widgets, _modalStack,
// _popoverStack, _signals, _focusSel, so the popover module and
// core can still read them.
(() => {
  'use strict';
  // Open order across the modal and popover stacks: widgetfocus.js lets
  // Escape close a popover only when it opened above the top modal.
  let openSeq = 0;
  const _wEv = (t, d) => {
    const { root, name } = d;
    root.id ||= name;
    for (const trigger of document.querySelectorAll('[data-cui-open="' + CSS.escape(name) + '"]')) {
      trigger.setAttribute('aria-controls', root.id);
      trigger.setAttribute('aria-expanded', t === 'fui:widget-open');
    }
    document.dispatchEvent(new CustomEvent(t, { detail: d }));
  };
  // #409: widget lifecycle events are dispatched on document (fui: is
  // the widget-UI family; gofastr: stays reserved for window-level
  // navigation events). One shared dispatch spelling: three inline
  // CustomEvent constructions pushed the module past its gzip budget.
  const NS = window.__gofastr ||= {};

  NS._chromeCache = NS._chromeCache || {};

  // The epoch of the last navigation that committed (set on
  // gofastr:navigate below). An open is stale once a navigation that
  // BEGAN after it commits: that reader left the page they opened it
  // on. A navigation already in flight when the open was issued is not
  // that: the URL already named its destination and the trigger lives
  // in chrome both pages share, so its commit lands the open on the
  // page it was asked on. Comparing chrome-cache objects (the earlier
  // test) read every commit as a leave and dropped those opens
  // silently. Epochs only grow, and both navigators bump the shared
  // slot synchronously at entry, so "began after" is one comparison.
  let navAt = NS._navEpoch || 0;
  const left = e => navAt > e;
  // name -> (epoch + URL) of an open that has not written its deep
  // link yet. _syncDeepLinks run by the commit of the navigation the
  // open was issued during (widgets-boot's catalog re-fetch) reads a
  // URL that does not carry the open's key YET — the widgetlinks
  // module is still loading — which is not the URL saying "closed", so
  // it must not close the widget. The pass holds only while both the
  // epoch and the URL are the ones the open was issued under: a Back,
  // a query-only popstate or a newer navigation closes it as before.
  const pend = new Map();
  const here = () => NS._navEpoch + location.href;
  // The epoch an open was issued under, on its registry entry: the
  // navigate listener below closes a modal unless its open was issued
  // during the navigation now committing.
  // A registry read as an own property: an attribute-borne name like
  // "constructor" must not resolve to an Object.prototype member.
  const own = n => Object.hasOwn(NS._widgets, n) ? NS._widgets[n] : null;
  const stamp = (name, e, layer) => { const r = own(name); if (r) { r.ep = e; r.layer = layer; } };
  const layerCurrent = (layer, generation) => !layer || layer.isConnected && layer._cuiGen === generation;

  NS._closeInterceptWidgets = (layer) => {
    for (const name of [...NS._modalStack].reverse()) if (own(name)?.layer === layer) NS.closeWidget(name);
  };

  const catalogEntry = name => NS._widgetCatalog && Object.hasOwn(NS._widgetCatalog, name) && NS._widgetCatalog[name];

  NS.openWidget = async function (name, opts) {
    const entry = catalogEntry(name);
    if (!entry) {
      // Static export + the target widget isn't registered (e.g. a note-only
      // showcase demo whose modal was never mounted). Don't fail silently,
      // tell the visitor why nothing opened. _fallbackToast is synchronous
      // and already on NS, so no module fetch / async wait.
      if (document.documentElement.hasAttribute('data-cui-static') && NS._fallbackToast) {
        NS._fallbackToast({ title: NS.say('runtime.needs_server', 'Needs the Go server.') });
      }
      return;
    }
    const o = opts || {};
    const origin = o.btn || o.origin || document.activeElement;
    const layer = origin?.closest('[data-cui-intercept-as]') || Object.values(NS._widgets).find((w) => w.root?.contains(origin))?.layer;
    const generation = layer?._cuiGen;
    // #321: the open trigger may carry context (data-cui-ctx). It is
    // opaque to the runtime: forwarded on the chrome fetch and keyed in
    // the client cache, never parsed. The chrome render authorises it
    // server-side.
    // No trigger, no opinion: a programmatic or deep-link open keeps
    // whatever context is mounted (undefined), a trigger names its own.
    const ctx = o.btn && (o.btn.getAttribute('data-cui-ctx') || '');
    const cfg = entry.cfg;
    // A navigation begun after this open committing while the chrome
    // loads: the reader left the page this open belongs to, so its
    // deep link must not land on the next one (_mountByName skips the
    // mount). See `left` above.
    const epoch = NS._navEpoch;
    const m = here();
    pend.set(name, m);
    await NS._mountByName(name, ctx, layer, origin);
    if (!layerCurrent(layer, generation)) return;
    if (!left(epoch) && ((cfg.deepLinkParams || []).length || o.pushUrl && cfg.deepLinkKey && cfg.deepLinkValue)) {
      if (!NS._deepLinkOpen) await NS.loadModule('widgetlinks');
      // The module load is a second wait the reader can navigate during.
      if (!left(epoch) && layerCurrent(layer, generation)) NS._deepLinkOpen(cfg, o);
    }
    // A later open of the same name owns the entry. One left behind by a
    // throw is harmless: the next navigation or URL change voids it.
    if (pend.get(name) === m) pend.delete(name);
  };

  NS._mountByName = async function (name, ctx, layer, origin) {
    if (layer && !layer.isConnected) return;
    const generation = layer?._cuiGen;
    const entry = catalogEntry(name);
    if (!entry) return;
    const m = own(name);
    if (m) {
      // Already mounted. A trigger for another entity (#321 ctx: row
      // 2's while row 1's chrome is open) replaces it; the outside-click
      // handler leaves every trigger of the widget to this path.
      if (ctx == null || ctx === m.ctx) return;
      m.dismiss();
    }
    // The newest open of this widget, marked on its catalog entry: an
    // earlier open whose chrome lands later mounts nothing.
    const tok = entry.tok = {};
    const cfg = entry.cfg;
    const epoch = NS._navEpoch;
    const existing = document.querySelector('[data-cui-widget="' + CSS.escape(name) + '"]');
    if (existing) {
      // #321: SSR-inlined chrome is ctx-less by construction — the
      // server inlines on a deep-link URL match, where no trigger
      // exists to carry data-cui-ctx. Hydrating it for a ctx-carrying
      // trigger would show chrome for the wrong entity. Drop the node
      // and fall through to the (name, ctx)-keyed fetch below.
      //
      // Removing it cannot flash, but NOT because a visible widget
      // "returned above" — nothing orders those. A deep-link arrival is
      // mounted by the catalog boot pass (widgets-boot) before any pointer
      // event can run, and this path is reached only from a trigger
      // click on a catalog-gated widget. So whatever is still in the DOM
      // here is un-mounted chrome nobody is looking at.
      if (ctx) existing.remove();
      else { NS.mountWidget(cfg, null, existing, ctx, origin); stamp(name, epoch, layer); return; }
    }
    if (cfg.backdrop) loadStyle(cfg);
    const path = cfg.chromePath || ('/core-ui/widget/' + name + '/chrome');
    // #321: key by (name, ctx) so triggers carrying different contexts
    // fetch distinct chromes while a repeat of the same ctx hits the
    // cache. '\0' cannot survive HTML attribute parsing, so name+ctx
    // pairs cannot collide.
    const key = name + '\0' + (ctx || '');
    const cache = NS._chromeCache;
    const cached = cache[key];
    if (cached) {
      // LRU refresh: delete + re-insert moves the key to the recency
      // tail (plain-object key order is insertion order).
      delete cache[key];
      cache[key] = cached;
    } else {
      // Capture the cache object this fetch starts against: a
      // gofastr:navigate mid-flight swaps NS._chromeCache for a fresh
      // object, and the failure path below must not delete from the
      // new one — that would evict the new page's entry for the same
      // key and cost it a refetch on its next open.
      cache[key] = (async () => {
        try {
          const url = ctx
            ? path + (path.includes('?') ? '&' : '?') + 'ctx=' + encodeURIComponent(ctx)
            : path;
          if (!NS._originOK?.(url)) throw new Error('cross-origin chrome');
          // no-store: the HTTP cache runs one request per URL at a time,
          // so a held fetch for this chrome would stall a second open of
          // it for up to 20s; the runtime's own cache above dedupes.
          const r = await NS.fetch(NS._lp?.(url) ?? url, { cache: 'no-store' });
          // A followed 3xx is another URL's markup, never this chrome.
          if (!r.ok || r.redirected) throw new Error('chrome fetch ' + r.status);
          return await r.text();
        } catch (err) {
          delete cache[key];
          // #347: report HERE, not in the awaiters' catch below. Every
          // click that joined this in-flight promise runs its own catch,
          // so reporting there gave one toast per click for a single
          // failed request — the dedup covered the fetch and not the
          // telling. This runs exactly once per fetch.
          //
          // #339/#345: only if the user is still on the page they
          // clicked on: a navigation begun after this open committed
          // means they walked away (see `left`) — and in the worst case
          // they re-opened the panel successfully after navigating, and
          // the toast would deny an open panel.
          console.error('[gofastr] widget chrome fetch failed', err);
          if (!left(epoch)) {
            NS._toastOrFallback?.({ variant: 'error', title: NS.say('runtime.panel_failed', 'Could not open that panel.'), ttl: 6000 });
          }
          throw err;
        }
      })();
      // Cap distinct contexts per document: a 200-row page with a
      // delete dialog per row would otherwise cache 200 chromes. Evict
      // the least recently used; an evicted entry refetches on its next
      // open, which is the same request its first open made.
      const ks = Object.keys(cache);
      if (ks.length > 32) delete cache[ks[0]];
    }
    let html;
    // Reporting lives in the fetch's own catch above, so this one stays
    // silent: it runs per awaiter, and a shared in-flight promise can have
    // several. Rethrowing here would surface an unhandled rejection for a
    // failure already reported once.
    // Same page check as the failure toast above: a navigation begun
    // after this open committed while the chrome loaded, and mounting
    // the answer now opens the panel on a page the reader never opened
    // it on. The cached branch awaits a promise too, so both are
    // covered.
    try { html = await cache[key]; } catch (_) { return; }
    const current = () => !left(epoch) && entry.tok === tok && layerCurrent(layer, generation);
    if (!html || !current()) return;
    const chrome = parseChrome(html);
    if (cfg.backdrop) await NS._sheetsFor?.(chrome, name);
    if (current()) { NS.mountWidget(cfg, chrome, null, ctx, origin); stamp(name, epoch, layer); }
  };

  NS.closeWidget = function (name, blur) {
    own(name)?.dismiss?.(blur);
  };

  // Open/close widgets to match the URL's query. Derived straight from
  // the catalog: core used to maintain a parallel key -> entries index,
  // built once at boot and again after every SPA navigation, purely to
  // save a walk over an object the runtime already has. Deriving it here
  // deletes both copies from the core bundle, which is where bytes are
  // scarce, and removes the class of bug where the two disagree.
  // Answers a promise that settles when the opens it started settle.
  NS._syncDeepLinks = function () {
    const opens = [];
    const cat = NS._widgetCatalog || {};
    const url = new URL(location.href);
    for (const name in cat) {
      const cfg = cat[name].cfg;
      if (!cfg.deepLinkKey || !cfg.deepLinkValue) continue;
      // openWidget's pushUrl defaults to falsy, so syncing FROM the URL
      // cannot write back to it, no explicit opt-out needed.
      const hit = url.searchParams.get(cfg.deepLinkKey) === cfg.deepLinkValue;
      const mounted = !!own(name);
      if (hit !== mounted) {
        if (hit) opens.push(NS.openWidget(name));
        else if (pend.get(name) !== here()) NS.closeWidget(name);
      }
    }
    return Promise.allSettled(opens);
  };

  // One page's catalog pass, after core fetched the list and loaded
  // this module: merge the entries into the catalog, mount every
  // non-hidden widget (_mountByName is idempotent, and hydrates an
  // SSR-inlined root), then open or close what the URL's deep link
  // names. Hidden widgets (Modal / Drawer / Popover) wait for
  // openWidget. The deep-link sync runs at once, with the mounts in
  // flight; the answer settles when every mount and open it started
  // has, so gofastr:widgets-synced means the page's widgets are in.
  // Core's boot and navigate passes both end here, so the loop lives
  // once, in the module, not twice in core.
  NS._catalogPass = function (list) {
    const cat = NS._widgetCatalog = NS._widgetCatalog || {};
    const mounts = [];
    for (const item of list) {
      cat[item.cfg.name] = item;
      if (!item.hidden) mounts.push(NS._mountByName(item.cfg.name));
    }
    return Promise.allSettled(mounts.concat(NS._syncDeepLinks()));
  };

  function loadStyle(cfg) {
    if (cfg.stylePath && !document.querySelector('link[data-cui-style="' + CSS.escape(cfg.name) + '"]')) {
      const link = document.createElement('link');
      link.rel = 'stylesheet';
      link.href = cfg.stylePath;
      link.onerror = () => link.remove();
      link.setAttribute('data-cui-style', cfg.name);
      // Before the app stylesheet (the kernel's helper), so a host
      // override wins ties; appended last where the helper is absent.
      NS._insertSheet ? NS._insertSheet(link) : document.head.appendChild(link);
    }
  }

  function parseChrome(html) {
    const container = document.createElement('div');
    container.innerHTML = NS._html?.(html) ?? html;
    return container;
  }

  NS.mountWidget = function (cfg, html, existing, ctx, origin) {
    if (own(cfg.name)) return;
    const w = existing || (typeof html === 'string' ? parseChrome(html) : html)?.firstElementChild;
    if (!w) return;
    const reg = NS._widgets[cfg.name] = { cfg, ctx: ctx || '', root: w, hydrated: !!existing };
    if (existing) w.removeAttribute('hidden');
    const isModal = !!cfg.backdrop;
    if (!isModal || existing || typeof html === 'string') loadStyle(cfg);
    // A default-chrome modal is a <dialog> (#701): showModal() gives it
    // the top layer, ::backdrop, an inert page and the close requests
    // (Escape, the back gesture), so it needs no backdrop div; widgetfocus
    // only wraps Tab inside it. Everything outside the top dialog is inert, so a
    // panel opened over one mounts inside it.
    const dlg = isModal && w.tagName == 'DIALOG';
    const t = own(NS._modalStack.at(-1))?.root;
    if (!isModal && t?.tagName == 'DIALOG') t.append(w);
    else if (!existing) NS.doc.appendBody(w);
    let backdrop = null;
    if (isModal && !dlg) {
      backdrop = document.querySelector('[data-cui-backdrop="' + CSS.escape(cfg.name) + '"]');
      if (!backdrop) {
        backdrop = document.createElement('div');
        backdrop.className = 'cui-backdrop overlay-backdrop';
        backdrop.setAttribute('data-cui-backdrop', cfg.name);
        NS.doc.appendBody(backdrop);
      }
    }
    reg.backdrop = backdrop;
    // A hydrated root is re-hidden on close and mounted again on reopen,
    // so the root's listeners belong to this mount and go with it.
    const ac = new AbortController();
    const on = { signal: ac.signal };
    NS.scanAndLoadCSS(w);
    if (w.querySelector('[data-cui-fill-input],[data-cui-tick-elapsed],[data-cui-persist-storage],[data-cui-charcount-source],[data-cui-clear-on-esc],form[data-cui-submit-on-enter],form[data-cui-disable-when-invalid]')) NS.loadModule('widgethelpers');
    if (cfg.closeOnEscape || cfg.backdrop) NS.loadModule('widgetfocus');
    if (cfg.deepLinkKey) NS.loadModule('widgetlinks');

    const a = document.activeElement, pf = isModal ? (a?.tabIndex >= 0 ? a : origin?.tabIndex >= 0 ? origin : null) : null;
    if (dlg) {
      // The SSR copy carries open (non-modal); showModal needs it closed.
      w.open = false;
      w.showModal();
    }
    if (isModal) {
      // Owner-refcounted viewport lock (NS.doc), the lock releases only
      // when the LAST owner unlocks, so a second locker (a media
      // viewer or a drawer) can't release a modal's lock early. NS.doc locks <html>,
      // not <body>: overflow:hidden on <body> turns the body into a
      // clipped scroll container, which breaks any position:sticky
      // descendant (a docs nav rail scrolls off-screen on a scrolled
      // page). The root element locks the viewport just as well while
      // leaving sticky elements pinned. Scroll position is preserved.
      NS.doc.lockScroll('widget:' + cfg.name);
      NS._modalStack.push(cfg.name);
      reg.seq = ++openSeq;
      Promise.resolve().then(() => {
        // Prefer an explicit [autofocus] element if the slot author
        // marked one, that's how ui.ConfirmAction opts into focusing
        // the Confirm button instead of Cancel. We also strip the
        // attribute after focusing so the platform's native autofocus
        // pass (which runs when the element next enters the DOM, e.g.
        // after re-open) doesn't race with this focus() call. Chrome
        // logs "Autofocus processing was blocked because a document
        // already has a focused element" when both fire.
        // preventScroll: a modal/drawer is fixed/centred and already in
        // view, so focusing its first control must NOT scroll the document.
        // Without this, focus races the demand-loaded position:fixed CSS and
        // scrolls the page to the element's transient in-flow position
        // (a tall drawer jumps the page by its own height on open).
        // A drawn [autofocus] target wins; otherwise the first Tab
        // stop, which skips hidden controls.
        const explicit = w.querySelector('[autofocus]');
        const target = explicit && NS._rendered(explicit) ? explicit : NS._firstStop(w) || explicit;
        explicit?.removeAttribute('autofocus');
        target?.focus({ preventScroll: true });
      });
    }
    function dismiss(blur) {
      // A stale mount's dismiss (an earlier open of the same root) is
      // spent: only the live mount closes.
      if (NS._widgets[cfg.name] !== reg) return;
      ac.abort();
      w.__fuiW = 0;
      // #409: the close twin of fui:widget-open, dispatched before any
      // teardown so a listener can match detail.root against what it
      // bound. Every close path funnels through here (closeWidget, the
      // chrome's own close button, backdrop click, deep-link strip), so
      // this is the single announce point.
      _wEv('fui:widget-close', { name: cfg.name, root: w });
      const {anchorResize: ar, anchorScroll: as, anchorTrigger: at} = reg;
      if (ar) window.removeEventListener('resize', ar);
      if (as) window.removeEventListener('scroll', as, { capture: true });
      if (at) {
        at.classList.remove('is-popover-trigger-active');
        at.removeAttribute('data-cui-popover-trigger');
      }
      reg.pollStop?.();
      for (const prop of ['left', 'top', 'right', 'bottom', 'position', '--ui-popover-arrow-x', '--ui-popover-arrow-y']) w.style.removeProperty(prop);
      w.removeAttribute('data-cui-popover-side');
      const had = w.contains(document.activeElement);
      if (dlg) {
        // Panels held inside this dialog go back to <body> with it.
        for (const n in NS._widgets) {
          const r = NS._widgets[n].root;
          if (r != w && w.contains(r)) NS.doc.appendBody(r);
        }
        w.close();
      }
      if (existing) w.hidden = true;
      else w.remove();
      backdrop?.remove();
      delete NS._widgets[cfg.name];
      const stack = isModal ? NS._modalStack : NS._popoverStack;
      const index = stack?.indexOf(cfg.name);
      if (index >= 0) stack.splice(index, 1);
      if (isModal) {
        NS.doc.unlockScroll('widget:' + cfg.name);
        // Native dialog.close() restores focus to its previously focused
        // element — on iOS Safari, tapping a trigger inside a tabindex="-1"
        // landmark (<main>/<article>/.layout-content) focused that landmark,
        // painting a blue :focus-visible ring around the whole page.
        // Keyboard and close-button closes return focus to a live
        // non-landmark trigger; backdrop and drag closes blur page focus
        // without stripping focus from an underlying open modal or a newly
        // focused SPA swap target.
        try {
          const b = blur === true, rem = own(stack.at(-1))?.root;
          if (rem) {
            if (!b || had) {
              if (pf?.isConnected && rem.contains(pf)) pf.focus({ preventScroll: true });
              if (!rem.contains(document.activeElement)) (NS._firstStop(rem) || rem).focus({ preventScroll: true });
            }
          } else {
            if (!b && pf?.isConnected) pf.focus({ preventScroll: true });
            const a = document.activeElement;
            if (a && a !== document.body && (b ? had : a !== pf && a.tabIndex < 0)) a.blur();
          }
        } catch (_) {}
      }
      // mountWidget starts the widgetlinks load for every deep-linkable
      // widget, so the strip helper is only absent inside the module's
      // initial in-flight window (milliseconds after an auto-open),
      // an accepted race; the URL then simply keeps the deep link the
      // user navigated to.
      if (cfg.deepLinkKey && cfg.deepLinkValue && NS._deepLinkStripUrl) NS._deepLinkStripUrl(cfg);
    }
    reg.dismiss = dismiss;

    // Initial state hydration, only when the widget declared signals.
    if (cfg.statePath && NS._originOK?.(cfg.statePath)) {
      NS.fetch(NS._lp?.(cfg.statePath) ?? cfg.statePath, { headers: { 'X-FUI-Widget': cfg.name } })
        // A followed 3xx answered for another URL: no state to apply.
        .then((r) => (r.ok && !r.redirected ? r.json() : {}))
        .then((state) => {
          for (const k in state) {
            const existing = NS._signals[k];
            if (existing?.value !== undefined) continue;
            NS.setSignal(k, state[k]);
          }
        })
        .catch(() => {});
    }

    // Polling freshness, when the widget declares BOTH a statePath
    // (it has signals) AND a pollMs (Builder.Poll), the runtime
    // re-fetches statePath on the cadence and overwrites each
    // declared signal with the fresh value. Mount hydration above
    // skips already-set signals; polling intentionally does NOT,
    // the whole point is to replace stale values. We still skip the
    // DOM write when setSignal would be a no-op (value unchanged)
    // so bound nodes don't flash/re-layout on every tick.
    //
    // Semantics shared with data-cui-poll (src/poll.js):
    //   - ±10% jitter per interval (desynchronise multi-widget polls)
    //   - pause while document.hidden; on visibilitychange → fetch
    //     immediately and resume
    //   - on fetch failure: double the interval, cap at 5× base,
    //     reset to base on the next success
    if (cfg.pollMs && cfg.statePath) {
      // The poll implementation lives in the demand-loaded poll module
      // (shared cadence/back-off/pollStatus machinery with data-cui-poll)
      // so widget-bearing pages that never poll don't ship it. _widgetPoll
      // installs pollStop/pollNow on the widget entry.
      NS.loadModule('poll').then(() => {
        NS._widgetPoll?.(cfg, NS._widgets[cfg.name]);
      }).catch(() => {});
    }

    // Widget roots stop at their scoped listener while the document bridge
    // skips them. Both paths go through the kernel's _rpc: the same RPC
    // module Promise, then its single dispatchRPC implementation, unless a
    // navigation committed another page meanwhile. This keeps a cold-cache
    // click from racing module registration without adding a second
    // document listener.

    // Widget-scoped click + submit. __fuiW tells the document bridge
    // (frag/boot.js) this root's listener is live; dismiss clears it.
    w.__fuiW = 1;
    w.addEventListener('click', (e) => {
      // A signal mutation wins over data-cui-rpc on the same click, as on
      // the document bridge; the document signal delegate applies it.
      const sig = NS._E('closest', e.target, '[data-cui-signal-set],[data-cui-signal-inc],[data-cui-signal-toggle]');
      const btn = !sig && NS._E('closest', e.target, '[data-cui-rpc]');
      if (btn && w.contains(btn) && !NS._isF(btn) && NS._E('getAttribute', btn, 'data-cui-rpc-trigger') !== 'input') {
        // An open tab can hold an older build's boot, without _rpcClick.
        if (NS._rpcClick) NS._rpcClick(e, btn);
        else {
          if (!/^(checkbox|radio)$/.test(btn.type)) { e.preventDefault(); }
          NS._rpc(btn);
        }
        return;
      }
      const close = NS._E('closest', e.target, '[data-cui-action="close"]');
      if (close && w.contains(close)) {
        e.preventDefault();
        dismiss();
      }
    }, on);
    w.addEventListener('submit', async (e) => {
      // Same confirm gate as the document bridge (which respects this
      // listener's preventDefault): submitter first, then the form, including a plain
      // native form too, not just form[data-cui-rpc].
      const form = NS._isF(e.target) ? e.target : NS._E('closest', e.target, 'form');
      if (!form || !w.contains(form) || form._cuiNativeSubmit === true) return;
      const sub = e.submitter;
      const msg = sub?.getAttribute('data-cui-confirm') || NS._E('getAttribute', form, 'data-cui-confirm');
      if (msg && !NS._ok?.has(form)) {
        e.preventDefault();
        // The page generation rides to the confirm module, taken before
        // it loads (see the document bridge in frag/boot.js).
        const g = NS._navShown;
        NS.loadModule('confirm').then(() => NS.confirm(form, sub, g));
        return;
      }
      if (!NS._E('hasAttribute', form, 'data-cui-rpc')) return;
      e.preventDefault();
      const o = { confirmed: true, submitter: sub };
      try { await NS._rpc(form, null, o); } catch (_) { NS._rpcFormFallback?.(form, sub, o); }
    }, on);

    if (cfg.closeOnClick && backdrop) backdrop.addEventListener('click', () => dismiss(true), on);
    if (isModal) reg.closeOnEscape = !!cfg.closeOnEscape;
    if (dlg) {
      // A close request the keyboard module did not take: the back
      // gesture, or an Escape before that module loads. A popover opened
      // above this modal owns it, as in widgetfocus.
      w.addEventListener('cancel', e => {
        e.preventDefault();
        const p = own((NS._popoverStack || []).at(-1));
        if (reg.closeOnEscape && !(p?.seq > reg.seq)) dismiss();
      }, on);
      // The browser closed it anyway (a repeated cancel without a user
      // activation is not cancelable): tear down the same way.
      w.addEventListener('close', dismiss, on);
      // A click on the dialog box itself is a click on the backdrop. The
      // press must start there too, so a text selection dragged out of
      // the panel does not close it.
      let down;
      w.addEventListener('pointerdown', e => { down = e.target; }, on);
      if (cfg.closeOnClick) w.addEventListener('click', e => { e.target == w && down == w && dismiss(true); }, on);
    }

    if (!isModal && (cfg.closeOnEscape || cfg.closeOnClick)) {
      reg.closeOnEscape = !!cfg.closeOnEscape;
      reg.closeOnClickOutside = !!cfg.closeOnClick;
      (NS._popoverStack ||= []).push(cfg.name);
      reg.seq = ++openSeq;
      if (cfg.closeOnClick) {
        const oh = (e) => {
          if (w.contains(e.target) || e.target.closest('[data-cui-open="' + CSS.escape(cfg.name) + '"]')) return;
          dismiss();
        };
        // Added after the opening click finishes bubbling, under this
        // mount's signal: dismiss's abort removes it, and a dismiss
        // that ran first (in the same task as the mount) makes the
        // late add a no-op instead of a listener nobody removes.
        setTimeout(() => document.addEventListener('click', oh, on), 0);
      }
    }

    // #409: chrome insertion is observable. Both mount paths (fetched
    // chrome appended to <body>, SSR-inlined chrome hydrated in place)
    // and every re-open land here with the root in the DOM and wired,
    // the moment consumers that bind into widget chrome (per-language
    // strings, section selects) could only guess at with whole-document
    // MutationObservers. Re-insertion after a shell swap re-announces
    // through _reattachWidgets below with reinserted: true.
    _wEv('fui:widget-open', { name: cfg.name, root: w, hydrated: reg.hydrated, reinserted: false });
  };
  // #329: chrome renders per-principal (serveChrome renders with the
  // request context), but this cache lives on window and SPA navigation
  // keeps the document. A sign-in / sign-out that happens without a full
  // page load (intercepted form, RPC + navigate) leaves the previous
  // principal's chrome cached under the same key otherwise. There is no
  // client-visible principal to key on (session cookies are HttpOnly),
  // so clear on every gofastr:navigate: the destination render always
  // happens under the current session. Cost: the first open of a
  // previously-opened widget per navigation refetches its chrome once, a
  // no-store GET identical to its first open. A navigation-free (RPC
  // only) principal flip is outside this guarantee — nothing fires
  // gofastr:navigate, so chrome cached before the flip survives it; see
  // framework/docs/content/widgets.md § Chrome context.
  // The same event records the committed epoch `left` reads: a
  // navigation commits under its own live epoch (both navigators check
  // _navLive before the swap that dispatches this).
  //
  // And it closes the open modals: toasts and panels (non-backdrop'd
  // widgets) survive, they are page-independent UI like build-progress
  // banners, but a modal opened on the page being left must not sit
  // over the next one. A modal whose open was issued WHILE this
  // navigation was in flight belongs to the page it lands on, the same
  // rule `left` applies to an open still loading, so it stays: closing
  // it would depend on whether its chrome happened to land before the
  // commit or after. (Core's boot fragment owned this loop before; only
  // this module mounts modals.)
  window.addEventListener('gofastr:navigate', () => {
    NS._chromeCache = {};
    navAt = NS._navEpoch;
    for (const name of [...NS._modalStack]) if (own(name)?.ep !== navAt) NS.closeWidget(name, true);
    // A trigger says what the registry holds: a page that Back replays
    // from the screen cache was saved before this close, with its
    // trigger still expanded, and a freshly fetched trigger for a panel
    // still open arrives with no aria-expanded at all.
    for (const t of document.querySelectorAll('[data-cui-open]')) t.setAttribute('aria-expanded', !!own(t.dataset.cuiOpen));
  });

  // #409: app-wide widget roots survive the SPA full-shell swap. A
  // root the runtime fetched is appended to <body> and the swap never
  // touches it, but a host layout can wrap SSR-inlined chrome INSIDE
  // the shell element, and swapShell replaces that element wholesale:
  // the registered root is torn out of the document while _widgets
  // still lists it, which strands the widget AND wedges the next open
  // (_mountByName's "already mounted" early return, openWidget's
  // trigger included). nav.js calls doc.reattach() right after every
  // swap, so this rides the same hook. Wrapping NS.doc.reattach here
  // instead of calling out from kernel.js keeps the call out of the
  // core bundle, whose gzip budget has single-digit bytes of headroom;
  // the widget DOM is this module's to own.
  NS._reattachWidgets = () => {
    for (const name in NS._widgets) {
      const r = NS._widgets[name];
      if (!r?.root) continue;
      const f = document.querySelector('[data-cui-widget="' + CSS.escape(name) + '"]');
      if (f && f !== r.root) {
        // The swapped-in shell SSR-inlined its own copy of this widget
        // (host layouts that nest chrome in the shell inline it on
        // every page). Drop the stale instance (dismiss announces
        // fui:widget-close and stops the poll / outside handlers) and
        // the navigate catalog pass hydrates the fresh node, which
        // announces fui:widget-open. Dismiss's hydrated branch only
        // re-hides, so lift the leftover root out explicitly (remove()
        // is a no-op on an already-detached node).
        r.dismiss();
        r.root.remove();
        continue;
      }
      if (r.root.isConnected) continue;
      // Backdrops are runtime-created on <body> (mountWidget), so the
      // swap never detaches one; only the root can ride inside a shell.
      NS.doc.appendBody(r.root);
      _wEv('fui:widget-open', { name, root: r.root, hydrated: r.hydrated, reinserted: true });
    }
  };
  const layers = () => openSeq + NS._modalStack + '|' + (NS._popoverStack || []);
  document.addEventListener('keydown', e => {
    const at = layers();
    if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229 || NS._wEsc || at == openSeq + '|') return;
    NS.loadModule('widgetfocus').then(() => layers() == at && NS._wEsc?.(e));
  });
  const _kr = NS.doc.reattach;
  NS.doc.reattach = () => { _kr(); NS._reattachWidgets(); };
  (NS.loadedModules ||= {}).widgets = true;
})();
