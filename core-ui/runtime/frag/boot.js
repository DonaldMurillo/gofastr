// boot.js: kernel boot tail (always composed LAST, after every other fragment).
// These declarations run AFTER nav/signals/widgets-boot have loaded because
// _initialPass() is invoked synchronously here, probes nav's loadPage, and
// calls _injectSignalAria (signals). Function declarations (loadModule,
// _scanForModules, _prefetch, _installEagerWidgetDelegators) are hoisted into
// the shared IIFE scope so earlier fragments can reference them at event time.

  // Event delegation: [data-action]
  document.addEventListener('click', (e) => {
    const target = _E('closest', e.target, '[data-action]');
    const at = _E('getAttribute', target, 'data-action-type');
    if (!target || (at && at !== 'click')) return;

    const action = _E('getAttribute', target, 'data-action');
    const name = closestAttr(e.target, 'data-component')
      ?? closestAttr(e.target, 'data-widget');

    if (name && action) {
      e.preventDefault();
      window.__gofastr.trigger(name, action, collectParams(target));
    }
  });

  // Event delegation: [data-action-type]
  for (const eventType of ['input', 'change', 'submit']) {
    document.addEventListener(eventType, (e) => {
      if (e.defaultPrevented) return;
      const target = _E('closest', e.target, `[data-action-type="${eventType}"], [data-action-${eventType}]`);
      if (eventType === 'submit') {
        const form = _isF(e.target) ? e.target : _E('closest', e.target, 'form');
        if (form && !document.__fuiStaticDispatch && !_ok.has(form) &&
            (e.submitter?.getAttribute('data-cui-confirm') || _E('getAttribute', form, 'data-cui-confirm'))) return;
      }

      const action = _E('getAttribute', target, `data-action-${eventType}`) || _E('getAttribute', target, 'data-action');
      const name = closestAttr(e.target, 'data-component')
        ?? closestAttr(e.target, 'data-widget');

      if (name && action) {
        e.preventDefault();
        window.__gofastr.trigger(name, action, { ...collectParams(target), value: e.target.value ?? '', eventType });
      }
    });
  }

  // Two-way binding: [data-bind]
  document.addEventListener('input', (e) => {
    const target = _E('closest', e.target, '[data-bind]');
    const key = _E('getAttribute', target, 'data-bind');
    if (key) window.__gofastr.setState(key, target.value);
  });

  // Hydration on first interaction
  const hydrated = new Set();

  const hydrate = (name) => {
    if (hydrated.has(name)) return;

    const el = document.querySelector(`[data-widget="${CSS.escape(name)}"]`)
      ?? document.querySelector(`[data-component="${CSS.escape(name)}"]`);
    if (!el) return;
    // Mark hydrated only once the element was actually found, marking
    // before the lookup made a too-early call (root not yet in the DOM)
    // permanently block that id's behavior script. Never cleared across
    // navs: the behavior script URL is keyed by id, so process-lifetime
    // dedup is correct for re-inserted same-id DOM.
    hydrated.add(name);

    // data-behavior is the most privileged attribute the runtime reads:
    // it becomes a <script src>. Only the one shape the framework emits
    // is honoured, /__gofastr/widget/<id>.js, written by
    // core-ui/component/component.go, because any other value turns
    // attribute injection into script execution. CSP is not the answer
    // here: a SAME-origin JS route (an upload store, a generated SDK
    // .js, a plugin asset) executes under `default-src 'self'`.
    const scriptSrc = el.getAttribute('data-behavior');
    if (scriptSrc && /^\/__gofastr\/widget\/[A-Za-z0-9_-]+\.js(\?[^"'<>]*)?$/.test(scriptSrc)) {
      const script = document.createElement('script');
      script.src = _scriptURL(scriptSrc);
      document.head.appendChild(script);
    } else if (scriptSrc) {
      console.warn('[gofastr] refused data-behavior src:', scriptSrc);
    }
  };

  function _runScanners(root) {
    const G = window.__gofastr;
    for (const name in G?._moduleScanners) {
      if (_isModuleLoaded(name)) try { G._moduleScanners[name](root); } catch (_) {}
    }
  }

  // SSE Island Support ships in core-ui/runtime/src/sse.js, loaded on
  // demand for an explicit [data-cui-push] subscriber or the offline
  // banner. The module opens an EventSource and delivers "island"
  // events only to matching [data-cui-push][data-island] regions.
  // It rechecks targets after every apply so leaving the last one
  // closes the stream. Reconnect lives in the module too.

  // === MODULE LOADER ===================================================
  // loadModule(name) returns a cached Promise covering the module AND
  // its requirements. Multiple callers for the same name share one
  // fetch. A module that declared requirements (the behaviours block
  // carries them as r) has every requirement loadModule'd first, in
  // parallel, and only then is its own script appended, so the
  // dependent evaluates with its primitive already registered; a
  // requirement's own requirements load the same way.
  //
  // Readiness is registration, not transport. A module announces
  // itself by setting window.__gofastr.loadedModules[name] to a truthy
  // value, so the promise resolves only when that flag is an own,
  // truthy property after the script's load event. A script that ran
  // and never registered rejects with 'module failed to register' and
  // drops the cached promise, so a retry fetches again rather than
  // handing out a fulfilled promise for a module that is not there.
  // A fetch error rejects the same way, and so does a failed
  // requirement: the dependent's cached promise is dropped too.
  //
  // Cache-busting: the host SSRs the per-module hash into a JSON
  // manifest under <script id="gofastr-runtime-modules">. The loader
  // reads it once; if a name is missing from the manifest, we fall
  // back to an un-versioned URL (works in dev, may pollute caches in
  // prod, the manifest is the source of truth).
  // Live pages assign the global via /__gofastr/manifest.js (loaded
  // before runtime.js); export mode keeps the inline JSON block.
  const _moduleManifest = window.__gofastr_runtime_modules || _readInlineJSON('gofastr-runtime-modules') || {};
  // Map-keyed, not {}: module names arrive through DOM attributes
  // (data-cui-prefetch, data-behavior) and a plain-object cache keyed by
  // "__proto__" re-parents through the setter while "constructor" reads
  // as a truthy inherited entry. Map keys are plain strings.
  const _modulePromises = new Map();
  function _isModuleLoaded(name) {
    const lm = window.__gofastr.loadedModules;
    return lm && own(lm, name) && lm[name];
  }
  function loadModule(name) {
    if (_isModuleLoaded(name)) return Promise.resolve();
    const cached = _modulePromises.get(name);
    if (cached) return cached;
    const modPromise = new Promise((resolve, reject) => {
      // Module names come from DOM attributes (data-cui-prefetch,
      // data-behavior), so they are caller input. Without a shape check
      // a "../../../evil" token normalizes out of the runtime serve
      // route and onto an arbitrary same-origin script, which then runs
      // with the page's full privileges. Every emitted name is a plain
      // identifier. Rejecting from inside the promise, with the loader's
      // own failure message, keeps the guard within the core bundle's
      // gzip budget -- both are bytes this file already carried.
      if (!/^[\w-]+$/.test(name)) return reject(new Error('module failed'));
      const v = _moduleManifest[name] || '';
      const url = '/__gofastr/runtime/' + name + '.js' + (v ? '?v=' + v : '');
      // Requirements live in the registered descriptors only:
      // embedded modules have no channel to declare one. Looked up
      // here rather than at scan time so every load path (marker scan,
      // idle queue, hover prefetch, the interaction bridge) honors
      // them without each knowing about the block.
      const reqs = _registered.find((m) => m.name === name)?.requires || [];
      let pl;
      if (reqs.length) {
        pl = document.createElement('link');
        pl.rel = 'preload';
        pl.as = 'script';
        pl.href = url;
        document.head.appendChild(pl);
      }
      const failed = () => {
        pl?.remove();
        _modulePromises.delete(name);
        reject(new Error('module failed'));
      };
      Promise.all(reqs.map(loadModule)).then(() => {
        const s = document.createElement('script');
        s.src = _scriptURL(url);
        s.onload = () => {
          pl?.remove();
          if (_isModuleLoaded(name)) return resolve();
          // The script ran and never registered: not loaded. Drop
          // the cached promise so a retry fetches again.
          _modulePromises.delete(name);
          reject(new Error('module failed to register'));
        };
        s.onerror = failed;
        document.head.appendChild(s);
      }, failed);
    });
    // One promise per name covers the requirements and the module, so
    // every caller of this load shares the single fetch above.
    _modulePromises.set(name, modPromise);
    return modPromise;
  }

  // Live compositions keep one document-level bridge so a click or submit
  // that lands while rpc.js is downloading is retained. rpc-stub installs its
  // own static-only guard before boot runs, so static exports never install
  // this bridge or request the server-backed module.
  // The bridge calls preventDefault() BEFORE awaiting src/rpc.js, so a
  // module that never arrives (404 because the host does not serve
  // /__gofastr/runtime/<name>.js, or a network blip) would otherwise eat
  // the user's click or submit in silence. When RPC was compiled into
  // core that could not happen; carving it out reintroduced the risk, so
  // failure has to be loud, and a form has to still go somewhere.
  const _E = (m, el, a, b) => (typeof Element === 'function' ? (el instanceof Element ? Element.prototype[m] : null) : el?.[m])?.call(el, a, b);
  const _isF = (n) => typeof HTMLFormElement === 'function' ? n instanceof HTMLFormElement : n?.tagName === 'FORM';
  const _conn = (n) => Object.getOwnPropertyDescriptor(Node.prototype, 'isConnected').get.call(n);
  const _els = (f) => Object.getOwnPropertyDescriptor(HTMLFormElement.prototype, 'elements').get.call(f);
  const _eq = (a, b) => a.length === b.length && a.every((v, i) => v === b[i]);
  const _res = (f, ok) => {
    try { f && _E('dispatchEvent', f, new CustomEvent('gofastr:formresult', { bubbles: true, detail: { ok } })); } catch (_) {}
  };
  const _edit = (f) => [..._els(f)]
    .filter((c) => c.matches('input,select,textarea') && !/^(button|submit|reset|image)$/.test(c.type))
    .flatMap((c) => [c, c.checked, c.value, ...(c.files || []), ...(c.selectedOptions || [])]);
  // A submit button can override the form's action, encoding and browsing
  // context. Resolve those before deciding whether the browser should own it.
  const _formAttr = (form, submitter, name) => submitter?.hasAttribute('form' + name)
    ? submitter.getAttribute('form' + name) : _E('getAttribute', form, name);
  const _formAttrs = (f, s) => [
    _formAttr(f, s, 'action') || location.href,
    _formAttr(f, s, 'method'),
    _formAttr(f, s, 'enctype') || '',
    _E('getAttribute', f, 'data-cui-rpc'),
    _E('getAttribute', f, 'data-cui-rpc-method'),
    _E('getAttribute', f, 'data-cui-rpc-body'),
    _formAttr(f, s, 'target') ?? document.querySelector('base[target]')?.getAttribute('target') ?? '',
  ];
  const _fdSig = (fd) => [...fd].flatMap(([k, v]) => [k, typeof v === 'string' ? v : (!v.name && !v.size ? 0 : v)]);
  const _ok = new WeakSet();
  Object.assign(window.__gofastr, { _E, _isF, _conn, _els, _eq, _res, _edit, _formAttr, _ok });
  // Exported: a widget root's submit listener lives in the widgets MODULE
  // and prevents the default before awaiting rpc too, so it needs this.
  const _rpcFormFallback = window.__gofastr._rpcFormFallback = (form, submitter, o) => {
    _warnModuleUnavailable('RPC');
    if (!_conn(form)) return;
    const sub = submitter?.form === form ? submitter : null;
    const a = _formAttrs(form, sub);
    const method = (a[1] || '').toLowerCase();
    let curFd;
    try { curFd = o?.fd && _fdSig(new FormData(form, sub)); } catch (_) {}
    // Native submit is correct ONLY for a form the browser could have
    // submitted itself: a plain GET/POST data-cui-spa form whose controls,
    // payload, submitter, and target attributes have not changed since submission.
    // Otherwise keep the form dirty and surface a visible failure toast.
    if (a[3] !== null || _E('matches', form, '[data-kiln-tool]') ||
        (method !== 'get' && (method !== 'post' || a[2].toLowerCase() === 'application/json')) ||
        (o && ((o.submitter && (!sub || sub.disabled)) || !_eq(o.ed, _edit(form)) || !_eq(o.a, a) ||
               (o.fd && (!curFd || !_eq(_fdSig(o.fd), curFd)))))) {
      _res(form, false);
      window.__gofastr._toastOrFallback?.({ variant: 'error', title: say('runtime.submit_failed', 'Could not complete that submission.'), ttl: 6000 });
      return;
    }
    // Call the prototype method, not form.submit: HTML named-property
    // lookup shadows it with any control named "submit".
    form._cuiNativeSubmit = true;
    try { HTMLFormElement.prototype.requestSubmit.call(form, submitter || undefined); }
    catch (_) {}
    finally { delete form._cuiNativeSubmit; }
  };
  // _rpc hands an interaction to the RPC module once it is in. One that
  // a navigation committed past meanwhile (_navShown moved) is dropped.
  // A confirmed form submission snapshots its FormData, edit baseline, and
  // target attributes before awaiting module load.
  const _rpc = window.__gofastr._rpc = (n, s, o, G = window.__gofastr, e = G._navShown) => {
    if (o?.confirmed) {
      const sub = o.submitter?.form === n ? o.submitter : null;
      o.fd ||= new FormData(n, sub);
      o.ed ||= _edit(n);
      o.a ||= _formAttrs(n, sub);
    }
    return loadModule('rpc').then(() => e === G._navShown && G.dispatchRPC(n, s, o), (x) => { if (e === G._navShown) throw x; });
  };

  // _rpcClick is both click listeners' dispatch, the document's and a
  // widget root's. Cancelling a radio's or checkbox's click would put
  // the old choice back, so those keep their default.
  const _rpcClick = window.__gofastr._rpcClick = (e, n) => {
    if (!/^(checkbox|radio)$/.test(n.type)) { e.preventDefault(); }
    _rpc(n, 0, { on: n.checked }).catch(async () => {
      // A form's own fallback runs first: it submits only what the reader
      // left unchanged.
      await _warnModuleUnavailable('RPC');
      if (n.type === 'checkbox') n.checked = !n.checked;
      else if (!n.checked || !_conn(n)) return;
      else for (const c of document.querySelectorAll('input[type=radio]')) if (c === n || n.name && c.name === n.name && c.form === n.form) c.checked = c.defaultChecked;
      n.dispatchEvent(new Event('change', { bubbles: true }));
    });
  };

  if (!document.__fuiStaticDispatch && !document.__fuiGlobalDispatch) {
    document.__fuiGlobalDispatch = true;
    document.addEventListener('click', (e) => {
      // A MOUNTED widget root (its own listener wired: __fuiW, set and
      // cleared by the widgets module) owns its RPC clicks. SSR-inlined
      // chrome the catalog has not mounted yet has no listener, so the
      // bridge serves it rather than swallow the click.
      if (_E('closest', e.target, '[data-cui-widget]')?.__fuiW) return;
      // Signal mutations win, as they did when one delegator owned both:
      // the old handler set the signal and RETURNED without consulting
      // data-cui-rpc. Two listeners would otherwise both fire on an
      // element carrying each attribute.
      if (_E('closest', e.target, '[data-cui-signal-set],[data-cui-signal-inc],[data-cui-signal-toggle]')) return;
      const node = _E('closest', e.target, '[data-cui-rpc],[data-kiln-tool]');
      if (!node || _isF(node) || _E('matches', node, '[data-cui-rpc][data-cui-rpc-trigger="input"]')) return;
      _rpcClick(e, node);
    });

    document.addEventListener('submit', (e) => {
      const form = _isF(e.target) ? e.target : _E('closest', e.target, 'form');
      if (!form || e.defaultPrevented || form._cuiNativeSubmit === true) return;
      // Confirm gate runs BEFORE every branch below, so a plain native
      // POST form (which leaves at the enctype check) is gated too. The
      // submitter wins over the form: one form can carry several submit
      // buttons of different destructive weight. Callers that already
      // gated pass {confirmed:true} so rpc.js does not prompt twice.
      // The gate cancels the submit and lets the confirm module ask and
      // submit again (marked in the _ok WeakSet so <input name="_ok"> cannot
      // bypass confirmation); a module that cannot load fails closed.
      const sub = e.submitter;
      const msg = sub?.getAttribute('data-cui-confirm') || _E('getAttribute', form, 'data-cui-confirm');
      if (msg && !_ok.has(form)) {
        e.preventDefault();
        // The page generation rides to the confirm module, taken before
        // it loads: a navigation that commits during the load or while
        // the dialog is open drops the question and the replay.
        const G = window.__gofastr, g = G._navShown;
        loadModule('confirm').then(() => G.confirm(form, sub, g));
        return;
      }
      // A control named matches shadows the form's method (see above).
      if (!_E('matches', form, '[data-cui-rpc],[data-kiln-tool]')) {
        const target = _formAttr(form, sub, 'target') ?? document.querySelector('base[target]')?.getAttribute('target');
        const method = (_formAttr(form, sub, 'method') || '').toLowerCase();
        const enctype = (_formAttr(form, sub, 'enctype') || '').toLowerCase();
        // Preserve native browsing contexts, dialog submits, image coordinates
        // and plain-text POSTs before any asynchronous module loading.
        if ((target && target.toLowerCase() !== '_self') || method === 'dialog' ||
            sub?.type === 'image' || (method !== 'get' && enctype === 'text/plain')) return;
        if (!window.__gofastr._sameOrigin(new URL(_formAttr(form, sub, 'action') || location.href, document.baseURI))) return;
        if (enctype !== 'application/json' && !_E('hasAttribute', form, 'data-cui-spa')) return;
      }
      e.preventDefault();
      const o = { confirmed: true, submitter: sub };
      _rpc(form, null, o).catch(() => _rpcFormFallback(form, sub, o));
    });

    document.addEventListener('input', (e) => {
      // Open a focused combobox immediately. The network request remains
      // debounced in the RPC module, but the listbox should react to typing
      // before the response arrives.
      const combo = e.target?.closest?.('[role="combobox"]');
      if (combo) {
        // An empty id matches nothing.
        const lb = document.getElementById(combo.getAttribute('aria-controls') || '');
        if (lb) {
          combo.setAttribute('aria-expanded', 'true');
          lb.removeAttribute('hidden');
        }
      }
      const form = _E('closest', e.target, '[data-cui-rpc][data-cui-rpc-trigger="input"]');
      if (!form) return;
      _rpc(form, 'input').catch(() => {});
    });
  }

  // Hover/focus prefetch: any element with data-cui-prefetch="<name>"
  // kicks off the module fetch as soon as the user hovers or
  // keyboard-focuses it. By the time they click, the module is
  // resolved. Capture phase; an element is marked attempted only once
  // its fetch SUCCEEDS, so there is no churn on every mouse move but a
  // failed fetch is retried on the next hover/focus.
  const _prefetchAttempted = new WeakSet();
  function _prefetch(e) {
    const node = e.target?.closest?.('[data-cui-prefetch]');
    if (!node || _prefetchAttempted.has(node)) return;
    // Mark attempted only on success: a failed fetch (network blip,
    // a host not serving the module) must not pin the element, or the
    // bridge never retries — and `tabs` deliberately has no
    // _moduleMarkers entry, so no scanner picks it up either; vacate
    // panels would then stay empty for the page lifetime. Re-hovers
    // while a fetch is in flight cost nothing: loadModule dedups.
    for (const n of node.getAttribute('data-cui-prefetch').split(/\s+/).filter(Boolean)) {
      loadModule(n).then(() => _prefetchAttempted.add(node), () => {});
    }
  }
  document.addEventListener('pointerover', _prefetch, { capture: true, passive: true });
  document.addEventListener('focusin', _prefetch, { capture: true });

  // === DRAG-TO-DISMISS (bottom-sheet style) ============================
  // Pointer-driven drag-to-close for widgets (DragDismiss /
  // preset.BottomSheet) lives in the split-runtime module at
  // core-ui/runtime/src/dragdismiss.js, demand-loaded via the
  // [data-cui-drag-dismiss="true"] scanner below (SSR-inlined sheets
  // load at boot; dynamically-opened chrome is caught by the
  // MutationObserver scan when it's appended to <body>).

  // === DEMAND-LOAD SCANNERS ===========================================
  // Marker-driven modules are rescanned after boot, SPA navigation,
  // and DOM insertion.
  const _moduleMarkers = [
    { name: 'rpc', selector: '[data-cui-rpc],[data-kiln-tool]' },
    { name: 'widgethelpers', selector: '[data-cui-fill-input],[data-cui-tick-elapsed],[data-cui-persist-storage],[data-cui-charcount-source],[data-cui-clear-on-esc],form[data-cui-submit-on-enter],[data-cui-disable-when-invalid]' },
    // Computed: client-side derived signals (core-ui/store). The module
    // subscribes each [data-cui-computed] node to its dependency signals
    // and recomputes via the host-registered reducer on any change.
    { name: 'computed',   selector: '[data-cui-computed]' },
    // Compute: registered same-origin Web Worker and WebAssembly assets.
    // The marker only loads the imperative __gofastr.compute API.
    { name: 'compute',    selector: '[data-cui-compute]' },
    { name: 'popover',    selector: '[data-cui-popover-anchor]' },
    // SSE: background event stream, opened only for a page that takes
    // pushes. The markers are explicit push subscribers and the offline
    // banner that reads the stream's mirrored state, not the availability
    // meta: <meta name="gofastr-sse"> stays on every session-bearing
    // page and now means "SSE exists", while the module (and with it
    // the EventSource, one of the tab's ~6 HTTP/1.1 connections) loads
    // only when a target is on the page. Idle-loaded, never blocks
    // first interaction; the channel only carries push updates, not
    // user actions. See ROADMAP §8 Phase 5.
    { name: 'sse',        selector: '[data-cui-push],[data-hui-system-offline]', idle: true },
    // Widgets: any SSR-inlined widget element or any data-cui-open
    // trigger button anywhere on the page. The catalog auto-mount
    // path explicitly awaits loadModule('widgets') too, so this
    // scanner just covers the marker-on-page path. Idle-loaded,
    // SSR-inlined widget chrome is already on the page; mounting is
    // hydration not first paint. See ROADMAP §8 Phase 5.
    { name: 'widgets',    selector: '[data-cui-widget],[data-cui-open]', idle: true },
    // TextArea autogrow: applies the same auto-resize handler the
    // widget runtime uses for textareas anywhere on the page.
    { name: 'textarea',       selector: 'textarea[data-cui-autogrow]' },
    // DragDismiss: pointer drag-to-close for BottomSheet-style widgets.
    { name: 'dragdismiss', selector: '[data-cui-drag-dismiss="true"]' },
    // Dropdown: click-toggle + click-outside dismiss + Esc close.
    { name: 'dropdown',         selector: '[data-cui-dropdown-wrap]' },
    // Reveal: IntersectionObserver-driven entrance animations.
    { name: 'reveal',           selector: '[data-cui-reveal]' },
    // Animate: signal-driven CSS class toggling.
    { name: 'animate',          selector: '[data-cui-animate-signal]' },
    // Poll: page-level region polling. data-cui-poll="<duration>" +
    // data-cui-poll-src="<url>" re-fetches the URL on the cadence and
    // swaps the response HTML into the element. The module owns
    // parse/clamp/jitter/pause/back-off/teardown; core only loads it.
    { name: 'poll',         selector: '[data-cui-poll]' },
    // Envelope (fills, snapshots, scroll anchors): NOT a boot trigger.
    // The outlet/area marker alone costs nothing until the first
    // navigation that needs the module: frag/nav.js starts its load
    // beside that navigation's page fetch (the opt-in decision of
    // 2026-09-28 — a marketing page whose only layout feature is one
    // outlet must not pay a module request on first paint). The one
    // boot exception is the deferred trigger below.
    // Loading content: the inert server-rendered template beside an
    // outlet. Before it loads the busy dim alone shows.
    // View transitions: the document declares a [data-cui-vt] cell or
    // a data-cui-vt-kinds vocabulary. Before it loads swaps run bare
    // and the X-Gofastr-Transition pick is not read.
    { name: 'transition', selector: '[data-cui-vt-kinds],[data-cui-vt]' },
];

  // Registered behaviours (registry.RegisterBehavior): a component's own
  // package ships its module and declares its markers and interactions;
  // the host lists them beside the manifest, live pages as
  // window.__gofastr_behaviors from /__gofastr/manifest.js, exports and
  // the embed frame as the inline #gofastr-behaviors block. Same scan,
  // same bridge, same loader, same module contract as the table above:
  // the bridge's install loop and _scanForModules both iterate this
  // list after the kernel's own table, so a registered behaviour's
  // interactions are retained and replayed exactly as a table module's
  // are. Parsed here, before the bridge, because the bridge installs
  // its listeners at boot and reads this list in the same pass.
  const _registered = (() => {
    try {
      const o = window.__gofastr_behaviors || _readInlineJSON('gofastr-behaviors') || {};
      // Own entries only: the block is JSON from the host, but the
      // kernel never reads a registry through the prototype chain.
      // requires is the r array: the modules loadModule'd before this
      // one (see the loader above). interactions is the x array, in
      // the bridge's own spec shape (event/selector/keys/scope): the
      // registry validates the shape at registration, and the filter
      // keeps a malformed block from reaching the install loop below —
      // a non-array x throws here inside the try, so the kernel drops
      // the registry and boots on its own table rather than dying in
      // that loop, and an entry without an event never installs.
      return Object.entries(o).map(([n, v]) => ({
        name: n,
        selector: v.s.join(','),
        idle: !!v.i,
        requires: v.r || [],
        interactions: (v.x || []).filter((y) => y?.event),
      }));
    } catch (_) {
      // Silent on purpose: the kernel boots on its own module table
      // either way, and the bytes for a warning here do not clear the
      // core budget (measured: +34 gz at level 6 for the long wording,
      // +17 for the shortest). Re-measure the clearance against
      // budget_test.go's comment history before spending it rather
      // than trusting a number written here; it moves under the
      // kernel.
      return [];
    }
  })();

  // Demand-loaded modules — the kernel's table and registered
  // descriptors alike — may declare interactions that must survive
  // their own cold-cache fetch. This bridge is deliberately
  // metadata-driven: core owns event retention/replay, while feature
  // modules and registered behaviours own selectors and behavior. No
  // optional component's selectors or policy are hard-coded in the
  // always-loaded runtime, and the loop body below is the same for
  // both tables: what it does with a descriptor is already right.
  const _interactionReplay = new WeakSet();
  const _warnModuleUnavailable = (name) => console.warn('[gofastr] ' + name + ' module unavailable');
  // The selector is guarded, not trusted. The Go registry validates
  // every descriptor it builds, but the behaviours block is JSON the
  // host hands the page, and a hand-written or corrupted one can carry
  // a well-shaped entry whose selector the browser refuses — or a
  // keydown with no scope, where querySelector('') throws. That throw
  // lands here, inside an async listener, long after the parser's try:
  // an unhandled rejection on every such event, retention silently
  // dead, nothing in the page saying why. Refusing to resolve a node
  // is the same answer as not matching one.
  const _interactionNode = (e, spec) => {
    try {
      if (spec.event === 'keydown') {
        // A modified key is a browser or OS shortcut, never the module's.
        if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey ||
            !spec.keys?.includes(e.key) ||
            !document.querySelector(spec.scope || '')) return null;
        return e.target?.dispatchEvent ? e.target : document.body;
      }
      return e.target?.closest?.(spec.selector);
    } catch (_) { return null; }
  };
  const _replayInteraction = (evt, node) => {
    const init = { bubbles: true, cancelable: true, composed: true };
    if (evt.type === 'click') {
      init.view = window;
      for (const k of 'detail button buttons clientX clientY'.split(' ')) init[k] = evt[k];
    } else if (evt.type === 'keydown') {
      for (const k of 'key code location repeat ctrlKey altKey shiftKey metaKey'.split(' ')) init[k] = evt[k];
    }
    let replay;
    try {
      replay = new evt.constructor(evt.type, init);
    } catch (_) {
      replay = new Event(evt.type, init);
    }
    node.dispatchEvent(replay);
  };
  for (const marker of _moduleMarkers.concat(_registered)) {
    for (const spec of marker.interactions || []) {
      document.addEventListener(spec.event, async (e) => {
        const node = _interactionNode(e, spec);
        if (!node || _interactionReplay.has(node) ||
            _isModuleLoaded(marker.name)) return;
        e.preventDefault();
        try {
          await loadModule(marker.name);
          _interactionReplay.add(node);
          try { _replayInteraction(e, node); }
          finally { _interactionReplay.delete(node); }
        } catch (_) {
          _warnModuleUnavailable(marker.name);
        }
      });
    }
  }
  function _scanForModules(root) {
    const scope = root?.querySelectorAll ? root : document;
    for (const { name, selector, idle } of _moduleMarkers.concat(_registered)) {
      // rpc-stub owns static-export clicks. The marker table is shared by all
      // compositions, so skip this one entry instead of fetching dead code.
      if (name === 'rpc' && document.__fuiStaticDispatch) continue;
      // Skip if the module is already loaded, its own internal scanner
      // takes care of newly inserted DOM via the MutationObserver.
      if (_isModuleLoaded(name)) continue;
      // Test the scope node ITSELF as well as its descendants: a
      // lazily-mounted widget root appended to <body> carries root
      // markers (data-cui-drag-dismiss) on the node handed to us.
      if (!(scope.matches?.(selector) || scope.querySelector(selector))) continue;
      const load = () => loadModule(name).catch(() => {});
      idle ? (window.requestIdleCallback || setTimeout)(load) : load();
    }
  }
  // Re-scan after SPA-nav swaps content. Two phases:
  //
  //  1. Marker scan: modules that AREN'T loaded yet get fetched when
  //     their marker appears in the freshly-swapped content. (Fresh
  //     page brings new feature → load on demand.)
  //
  //  2. Per-module rescan: modules that ARE loaded re-run their
  //     scanner against the new DOM. Modules opt in by registering
  //     a function on `window.__gofastr._moduleScanners[name]`; the
  //     contract is "wire any new elements inside `root`, idempotent
  //     against already-wired elements". This is how SSR-inlined
  //     toast stacks on the new page get their TTL timers armed,
  //     without it, `_initToasts` would have run only once at module
  //     load before that DOM existed.
  window.addEventListener('gofastr:navigate', (e) => {
    const G = window.__gofastr;
    // The idle-loaded activelink module reads these at load: only a
    // document that already navigated client-side has a server mark
    // for it to clear (src/activelink.js), and the latest swapped root
    // holds the marks that navigation's server just wrote, which stay.
    // The module drops the root as it takes it, at load and on each
    // later navigation, so no detached root is kept.
    if (G) G._navigated = true, G._navRoot = e.detail?.root;
    _scanForModules(document);
    // Task A: re-inject aria-live onto any new signal nodes from the swapped page.
    _injectSignalAria();
    _runScanners(document);
  });

  // Closing open modals on SPA navigation is the widgets module's own
  // gofastr:navigate listener (src/widgets.js): only that module
  // mounts them, and which ones close depends on the epoch each open
  // was issued under, which it records.

  const _bootstrapComponentCSS = () => {
    const G = window.__gofastr;
    if (!G?.scanAndLoadCSS) return;
    // Seed _pendingLinks with names already covered by the SSR
    // bundle, so the on-demand scanner doesn't redundantly load
    // per-component sheets. The names live on the bundle's
    // data-cui-bundle attribute (a stable contract), not parsed
    // from the URL: a <link> to the bundle, or the <style> a page
    // whose head fits the first round trip carries it in.
    document.head.querySelectorAll('[data-cui-bundle]').forEach((l) => {
      // A bundle link that failed (head sheets have settled by the time
      // this runs) covers nothing: leave its names to the scanner. A
      // failed sheet is an empty one (the browser still gives it a
      // CSSStyleSheet), and a bundle is never empty.
      if (l.tagName === 'LINK') try { if (!l.sheet || !l.sheet.cssRules.length) return; } catch (_) {}
      for (const n of (l.getAttribute('data-cui-bundle') || '').split(',')) if (n) G._pendingLinks.add(n);
    });
    G.scanAndLoadCSS(docEl);
    G.scheduleIdleLoads();
  };

  // Event listeners attach unconditionally, they fire only when the
  // matching event happens, so installing them before the DOM is parsed
  // is safe. An earlier arrangement gated them inside
  // `if (document.readyState === 'loading')`, which silently disabled
  // them when runtime.js loaded after DOMContentLoaded (late injection,
  // fast parse, dynamic re-init).

  // Disclosure behaviour — the aria-expanded mirror, Escape-to-close,
  // the focus containment, the close-on-navigate — lives in
  // framework/headless's headless-disclosure module (a registered
  // behaviour, loaded on the details[data-hui-disclosure] marker);
  // the kernel holds none of it.

  // Task A: auto-inject live semantics onto signal nodes so screen readers
  // announce dynamic updates. Restricted to TEXT-mode nodes (the default
  // when data-cui-signal-mode is absent or "text"): attr-mode and
  // html-mode bindings must NOT receive role=status because:
  //  - attr-mode: injects into element attributes (e.g. <a href=…>),
  //    not text, role=status on an <a> is invalid ARIA.
  //  - html-mode: swaps innerHTML of island wrappers; treating the
  //    entire region as a live region causes a storm of announcements
  //    on every island update. Those regions use their own role/aria.
  // Runs at boot and after SPA navigation.
  const _injectSignalAria = () => {
    document.querySelectorAll('[data-cui-signal]').forEach((node) => {
      if ((node.getAttribute('data-cui-signal-mode') || 'text') !== 'text') return;
      // role is a token list (padding, fallbacks): any alert or status
      // token already carries live semantics, so polite would downgrade it.
      const role = node.getAttribute('role');
      if (!role) node.setAttribute('role', 'status');
      else if (!/(^|\s)(alert|status)(\s|$)/i.test(role) && !node.getAttribute('aria-live')) node.setAttribute('aria-live', 'polite');
      if (!node.getAttribute('aria-atomic')) node.setAttribute('aria-atomic', 'true');
    });
  };
  // Initial-pass hooks: these scan the CURRENT DOM, so they have
  // to wait until the document is at least parsed.
  // _bootstrapComponentCSS scans existing markers; _scanForModules
  // dispatches demand-load modules (headless behaviours among them —
  // the disclosure module does its own aria-expanded sync for
  // server-rendered <details>).
  // _runMountActions fires component actions marked data-action-mount once,
  // right after hydration. Component clientJS handlers (data-action) only run
  // on user events (click/input/change/submit); a server-rendered island that
  // must populate itself on load, an entity list fetching its rows, a detail
  // view fetching one record, a relation <select> fetching its options, opts
  // in by carrying data-action-mount="<actionName>" on a node inside a
  // [data-component]. Re-runs on SPA nav so a swapped-in page repopulates.
  // Each element this pass fires is marked (_cuiM): markup inserted
  // outside a navigation (an overlay, an island swap, widget chrome) is
  // the actionloader module's, which fires only unmarked elements, so the
  // swap a navigation's pass already fired is not fired again when the
  // mutation observer hands the same nodes over a microtask later.
  const _runMountActions = () => {
    if (document.__fuiStaticDispatch) return;
    const G = window.__gofastr;
    if (!G?.trigger) return;
    for (const el of document.querySelectorAll('[data-action-mount]')) {
      const action = el.getAttribute('data-action-mount');
      el._cuiM = 1;
      const name = closestAttr(el, 'data-component') ?? closestAttr(el, 'data-widget');
      if (name && action) G.trigger(name, action, collectParams(el));
    }
  };
  window.addEventListener('gofastr:navigate', _runMountActions);

  const _initialPass = () => {
    _bootstrapComponentCSS();
    // Observe only after seeding the SSR bundle, even when loaded in <head>.
    if (window.MutationObserver) {
      const setupHydration = (el) => {
        const id = el.getAttribute('data-component') ?? el.getAttribute('data-widget');
        if (!id) return;
        el.addEventListener('focus', () => hydrate(id), { once: true });
        el.addEventListener('mouseenter', () => hydrate(id), { once: true });
      };

      const observeNode = (node) => {
        if (node.nodeType !== 1) return;
        setupHydration(node);
        for (const child of node.querySelectorAll('[data-component], [data-widget]')) setupHydration(child);
        // Demand-load split runtime modules whose marker attributes show
        // up in injected subtrees (RPC innerHTML replacement, signal
        // swaps, island updates). Without this, dynamically-inserted
        // popover triggers / toast stacks would never load their
        // module and behave as dead DOM.
        _scanForModules(node);
        // And re-run scanners of modules that ARE loaded so they wire
        // any newly-inserted elements (toast TTL, drop zones).
        const G = window.__gofastr;
        // Component sheets for every insertion path, not only the swaps
        // that scan for themselves: compiled actions (updateHTML,
        // fetchPage) and module-written markup left theirs unloaded.
        if (G?.scanAndLoadCSS) {
          G.scanAndLoadCSS(node);
          G.loadComponentCSS(node.dataset.cuiComp);
          G.loadComponentCSS(node.dataset.cuiScope);
        }
        _runScanners(node);
      };

      new MutationObserver((mutations) => {
        for (const m of mutations) {
          // An existing element can subscribe or unsubscribe without a DOM swap.
          if (m.attributeName) (window.__gofastr._moduleScanners?.sse || _scanForModules)(m.target);
          else if (!m.addedNodes.length && m.target.hasAttribute?.('data-cui-signal')) _runScanners(m.target);
          for (const node of m.addedNodes) observeNode(node);
        }
      }).observe(document.body, { childList: true, subtree: true, attributeFilter: ['data-cui-push', 'data-hui-system-offline'] });
    }

    _scanForModules(document);
    const routes = Array.isArray(window.__gofastr_routes) ? window.__gofastr_routes : [];
    // Intercepting routes are rare, so their module is demand-loaded off
    // the manifest: no intercepting route, no bytes, no listeners.
    if (routes.some((r) => r.intercept)) loadModule('intercept');
    // Same pattern for route preload: any route declaring a preload mode
    // loads the prefetch machinery; a manifest without one costs nothing.
    if (routes.some((r) => r.preload)) loadModule('preload');
    // Deferred outlets: any route in the manifest carrying a
    // `deferred` list loads the parallel-parts machinery. The address
    // walk that decides whether the ENVELOPE module boot-loads too
    // lives in src/parts.js (module-side: a plain page never runs it).
    if (routes.some((r) => r.deferred?.length)) loadModule('parts');
    // Compiled server actions: the manifest names each screen's action
    // hash; the loader module fetches per-screen scripts on navigation.
    // Pages without actions load nothing.
    if (window.__gofastr_actions &&
        Object.keys(window.__gofastr_actions).length) loadModule('actionloader');
    // Active-link highlighting is cosmetic post-nav work carved out of
    // core (level-1 budget): the idle-loaded module applies aria-current
    // on load and keeps it fresh across SPA navs. Skipped in the embed
    // composition, nav is absent there, and typeof on an undeclared
    // identifier is the one safe probe for a fragment symbol.
    if (typeof loadPage === 'function') {
      (window.requestIdleCallback || ((fn) => setTimeout(fn, 150)))(
        () => loadModule('activelink').catch(() => {}));
    }
    _injectSignalAria();
    _runMountActions();
  };
  // A deferred runtime.js runs at readyState 'interactive' but before
  // the deferred action scripts after it, so it waits for
  // DOMContentLoaded too, or mounts fire at handlers not registered yet.
  // Nothing injects runtime.js after parsing, the one spot where a
  // deferred tag would miss that event.
  if (document.readyState === 'loading' || document.currentScript?.defer) {
    document.addEventListener('DOMContentLoaded', _initialPass);
  } else {
    _initialPass();
  }
