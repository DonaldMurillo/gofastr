// boot.js: kernel boot tail (composed LAST). Runs _initialPass() synchronously;
// function declarations hoist into the shared IIFE scope for earlier fragments.

  // Event delegation: [data-action]
  document.addEventListener('click', (e) => {
    const target = _E('closest', e.target, '[data-action]');
    const at = _E('getAttribute', target, 'data-action-type');
    if (!target || (at && at !== 'click')) return;

    const action = _E('getAttribute', target, 'data-action');
    const name = closestAttr(e.target, 'data-component') ?? closestAttr(e.target, 'data-widget');
    if (name && action) {
      e.preventDefault();
      _G.trigger(name, action, collectParams(target));
    }
  });

  // Event delegation: [data-action-type] / [data-action-<event>]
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
      const name = closestAttr(e.target, 'data-component') ?? closestAttr(e.target, 'data-widget');
      if (name && action) {
        e.preventDefault();
        _G.trigger(name, action, { ...collectParams(target), value: e.target.value ?? '', eventType });
      }
    });
  }

  // Two-way binding: [data-bind]
  document.addEventListener('input', (e) => {
    const target = _E('closest', e.target, '[data-bind]');
    const key = _E('getAttribute', target, 'data-bind');
    if (key) _G.setState(key, target.value);
  });

  // Component/widget hydration on first interaction (only /__gofastr/widget/<id>.js allowed).
  const hydrated = new Set();
  const hydrate = (name) => {
    if (hydrated.has(name)) return;
    const el = document.querySelector(`[data-widget="${CSS.escape(name)}"]`)
      ?? document.querySelector(`[data-component="${CSS.escape(name)}"]`);
    if (!el) return;
    hydrated.add(name);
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
    for (const name in _G._moduleScanners) {
      if (_isModuleLoaded(name)) try { _G._moduleScanners[name](root); } catch (_) {}
    }
  }

  // Shared demand-module element scanner and detach-observer set.
  const _each = (root, sel, fn) => {
    const s = root?.querySelectorAll ? root : document;
    if (s.matches?.(sel)) fn(s);
    s.querySelectorAll(sel).forEach(fn);
  };
  const _detach = new Set();

  // Module loader: caches Promise per name, loads declared requirements first,
  // resolves only on registration (loadedModules[name] own truthy).
  const _moduleManifest = window.__gofastr_runtime_modules || _readInlineJSON('gofastr-runtime-modules') || {};
  const _modulePromises = new Map();
  function _isModuleLoaded(name) {
    const lm = _G.loadedModules;
    return lm && own(lm, name) && lm[name];
  }
  function loadModule(name) {
    if (_isModuleLoaded(name)) return Promise.resolve();
    const cached = _modulePromises.get(name);
    if (cached) return cached;
    const modPromise = new Promise((resolve, reject) => {
      if (!/^[\w-]+$/.test(name)) return reject(new Error('module failed'));
      const v = _moduleManifest[name] || '';
      const url = '/__gofastr/runtime/' + name + '.js' + (v ? '?v=' + v : '');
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
          _modulePromises.delete(name);
          reject(new Error('module failed to register'));
        };
        s.onerror = failed;
        document.head.appendChild(s);
      }, failed);
    });
    _modulePromises.set(name, modPromise);
    return modPromise;
  }

  // Prototype-safe DOM/form helpers (immune to named-control clobbering) + RPC delegation bridge.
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
  Object.assign(_G, { _E, _isF, _conn, _els, _eq, _res, _edit, _formAttr, _ok, _each, _detach });

  const _rpcFormFallback = window.__gofastr._rpcFormFallback = (form, submitter, o) => {
    _warnModuleUnavailable('RPC');
    if (!_conn(form)) return;
    const sub = submitter?.form === form ? submitter : null;
    const a = _formAttrs(form, sub);
    const method = (a[1] || '').toLowerCase();
    let curFd;
    try { curFd = o?.fd && _fdSig(new FormData(form, sub)); } catch (_) {}
    if (a[3] !== null || _E('matches', form, '[data-kiln-tool]') ||
        (method !== 'get' && (method !== 'post' || a[2].toLowerCase() === 'application/json')) ||
        (o && ((o.submitter && (!sub || sub.disabled)) || !_eq(o.ed, _edit(form)) || !_eq(o.a, a) ||
               (o.fd && (!curFd || !_eq(_fdSig(o.fd), curFd)))))) {
      _res(form, false);
      _G._toastOrFallback?.({ variant: 'error', title: say('runtime.submit_failed', 'Could not complete that submission.'), ttl: 6000 });
      return;
    }
    form._cuiNativeSubmit = true;
    try { HTMLFormElement.prototype.requestSubmit.call(form, submitter || undefined); }
    catch (_) {}
    finally { delete form._cuiNativeSubmit; }
  };

  const _rpc = window.__gofastr._rpc = (n, s, o, G = _G, e = G._navShown) => {
    if (o?.confirmed) {
      const sub = o.submitter?.form === n ? o.submitter : null;
      o.fd ||= new FormData(n, sub);
      o.ed ||= _edit(n);
      o.a ||= _formAttrs(n, sub);
    }
    return loadModule('rpc').then(() => e === G._navShown && G.dispatchRPC(n, s, o), (x) => { if (e === G._navShown) throw x; });
  };

  const _rpcClick = window.__gofastr._rpcClick = (e, n) => {
    if (!/^(checkbox|radio)$/.test(n.type)) { e.preventDefault(); }
    _rpc(n, 0, { on: n.checked }).catch(async () => {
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
      if (_E('closest', e.target, '[data-cui-widget]')?.__fuiW) return;
      if (_E('closest', e.target, '[data-cui-signal-set],[data-cui-signal-inc],[data-cui-signal-toggle]')) return;
      const node = _E('closest', e.target, '[data-cui-rpc],[data-kiln-tool]');
      if (!node || _isF(node) || _E('matches', node, '[data-cui-rpc][data-cui-rpc-trigger="input"]')) return;
      _rpcClick(e, node);
    });

    document.addEventListener('submit', (e) => {
      const form = _isF(e.target) ? e.target : _E('closest', e.target, 'form');
      if (!form || e.defaultPrevented || form._cuiNativeSubmit === true) return;
      const sub = e.submitter;
      const msg = sub?.getAttribute('data-cui-confirm') || _E('getAttribute', form, 'data-cui-confirm');
      if (msg && !_ok.has(form)) {
        e.preventDefault();
        const g = _G._navShown;
        loadModule('confirm').then(() => _G.confirm(form, sub, g));
        return;
      }
      if (!_E('matches', form, '[data-cui-rpc],[data-kiln-tool]')) {
        const target = _formAttr(form, sub, 'target') ?? document.querySelector('base[target]')?.getAttribute('target');
        const method = (_formAttr(form, sub, 'method') || '').toLowerCase();
        const enctype = (_formAttr(form, sub, 'enctype') || '').toLowerCase();
        if ((target && target.toLowerCase() !== '_self') || method === 'dialog' ||
            sub?.type === 'image' || (method !== 'get' && enctype === 'text/plain')) return;
        if (!_G._sameOrigin(new URL(_formAttr(form, sub, 'action') || location.href, document.baseURI))) return;
        if (enctype !== 'application/json' && !_E('hasAttribute', form, 'data-cui-spa')) return;
      }
      e.preventDefault();
      const o = { confirmed: true, submitter: sub };
      _rpc(form, null, o).catch(() => _rpcFormFallback(form, sub, o));
    });

    document.addEventListener('input', (e) => {
      const combo = e.target?.closest?.('[role="combobox"]');
      if (combo) {
        const lb = document.getElementById(combo.getAttribute('aria-controls') || '');
        if (lb) {
          combo.setAttribute('aria-expanded', 'true');
          lb.removeAttribute('hidden');
        }
      }
      const form = _E('closest', e.target, '[data-cui-rpc][data-cui-rpc-trigger="input"]');
      if (form) _rpc(form, 'input').catch(() => {});
    });
  }

  // Hover/focus prefetch for [data-cui-prefetch]; marks attempted only on success.
  const _prefetchAttempted = new WeakSet();
  function _prefetch(e) {
    const node = e.target?.closest?.('[data-cui-prefetch]');
    if (!node || _prefetchAttempted.has(node)) return;
    for (const n of node.getAttribute('data-cui-prefetch').split(/\s+/).filter(Boolean)) {
      loadModule(n).then(() => _prefetchAttempted.add(node), () => {});
    }
  }
  document.addEventListener('pointerover', _prefetch, { capture: true, passive: true });
  document.addEventListener('focusin', _prefetch, { capture: true });

  // DEMAND-LOAD SCANNERS (rescanned on boot, SPA navigation, and DOM insertion).
  const _moduleMarkers = [
    { name: 'rpc', selector: '[data-cui-rpc],[data-kiln-tool]' },
    { name: 'widgethelpers', selector: '[data-cui-fill-input],[data-cui-tick-elapsed],[data-cui-persist-storage],[data-cui-charcount-source],[data-cui-clear-on-esc],form[data-cui-submit-on-enter],[data-cui-disable-when-invalid]' },
    { name: 'computed', selector: '[data-cui-computed]' },
    { name: 'compute', selector: '[data-cui-compute]' },
    { name: 'popover', selector: '[data-cui-popover-anchor]' },
    { name: 'sse', selector: '[data-cui-push],[data-hui-system-offline]', idle: true },
    { name: 'widgets', selector: '[data-cui-widget],[data-cui-open]', idle: true },
    { name: 'textarea', selector: 'textarea[data-cui-autogrow]' },
    { name: 'dragdismiss', selector: '[data-cui-drag-dismiss="true"]' },
    { name: 'dropdown', selector: '[data-cui-dropdown-wrap]' },
    { name: 'reveal', selector: '[data-cui-reveal]' },
    { name: 'animate', selector: '[data-cui-animate-signal]' },
    { name: 'poll', selector: '[data-cui-poll]' },
    { name: 'transition', selector: '[data-cui-vt-kinds],[data-cui-vt]' },
  ];

  // Registered behaviour descriptors from /__gofastr/manifest.js or inline #gofastr-behaviors.
  const _registered = (() => {
    try {
      const o = window.__gofastr_behaviors || _readInlineJSON('gofastr-behaviors') || {};
      return Object.entries(o).map(([n, v]) => ({
        name: n,
        selector: v.s.join(','),
        idle: !!v.i,
        requires: v.r || [],
        interactions: (v.x || []).filter((y) => y?.event),
      }));
    } catch (_) {
      return [];
    }
  })();

  // Metadata-driven interaction retention/replay across cold demand-module loads.
  const _interactionReplay = new WeakSet();
  const _warnModuleUnavailable = (name) => console.warn('[gofastr] ' + name + ' module unavailable');
  const _interactionNode = (e, spec) => {
    try {
      if (spec.event === 'keydown') {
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
    try { replay = new evt.constructor(evt.type, init); }
    catch (_) { replay = new Event(evt.type, init); }
    node.dispatchEvent(replay);
  };
  for (const marker of _moduleMarkers.concat(_registered)) {
    for (const spec of marker.interactions || []) {
      document.addEventListener(spec.event, async (e) => {
        const node = _interactionNode(e, spec);
        if (!node || _interactionReplay.has(node) || _isModuleLoaded(marker.name)) return;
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
      if (name === 'rpc' && document.__fuiStaticDispatch) continue;
      if (_isModuleLoaded(name)) continue;
      if (!(scope.matches?.(selector) || scope.querySelector(selector))) continue;
      const load = () => loadModule(name).catch(() => {});
      idle ? (window.requestIdleCallback || setTimeout)(load) : load();
    }
  }
  addEventListener('gofastr:navigate', (e) => {
    _G._navigated = true;
    _G._navRoot = e.detail?.root;
    for (const fn of _detach) fn();
    _scanForModules(document);
    _injectSignalAria();
    _runScanners(document);
  });

  // Seed _pendingLinks from SSR bundles before observing mutations so sheets never load twice.
  const _bootstrapComponentCSS = () => {
    document.head.querySelectorAll('[data-cui-bundle]').forEach((l) => {
      if (l.tagName === 'LINK') try { if (!l.sheet || !l.sheet.cssRules.length) return; } catch (_) {}
      for (const n of (l.getAttribute('data-cui-bundle') || '').split(',')) if (n) _G._pendingLinks.add(n);
    });
    _G.scanAndLoadCSS(docEl);
    _G.scheduleIdleLoads();
  };

  // Auto-inject live semantics onto text-mode [data-cui-signal] nodes only.
  const _injectSignalAria = () => {
    document.querySelectorAll('[data-cui-signal]').forEach((node) => {
      if ((node.getAttribute('data-cui-signal-mode') || 'text') !== 'text') return;
      const role = node.getAttribute('role');
      if (!role) node.setAttribute('role', 'status');
      else if (!/(^|\s)(alert|status)(\s|$)/i.test(role) && !node.getAttribute('aria-live')) node.setAttribute('aria-live', 'polite');
      if (!node.getAttribute('aria-atomic')) node.setAttribute('aria-atomic', 'true');
    });
  };

  // Fire [data-action-mount] once per mount; mark _cuiM so actionloader skips already-fired nodes.
  const _runMountActions = () => {
    if (document.__fuiStaticDispatch) return;
    for (const el of document.querySelectorAll('[data-action-mount]')) {
      const action = el.getAttribute('data-action-mount');
      el._cuiM = 1;
      const name = closestAttr(el, 'data-component') ?? closestAttr(el, 'data-widget');
      if (name && action) _G.trigger(name, action, collectParams(el));
    }
  };
  addEventListener('gofastr:navigate', _runMountActions);

  const _initialPass = () => {
    _bootstrapComponentCSS();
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
        _scanForModules(node);
        _G.scanAndLoadCSS(node);
        _G.loadComponentCSS(node.dataset.cuiComp);
        _G.loadComponentCSS(node.dataset.cuiScope);
        _runScanners(node);
      };

      new MutationObserver((mutations) => {
        let rm;
        for (const m of mutations) {
          if (m.attributeName) (_G._moduleScanners?.sse || _scanForModules)(m.target);
          else if (!m.addedNodes.length && m.target.hasAttribute?.('data-cui-signal')) _runScanners(m.target);
          if (m.removedNodes.length) rm = 1;
          for (const node of m.addedNodes) observeNode(node);
        }
        if (rm) for (const fn of _detach) fn();
      }).observe(document.body, { childList: true, subtree: true, attributeFilter: ['data-cui-push', 'data-hui-system-offline'] });
    }

    _scanForModules(document);
    const routes = Array.isArray(window.__gofastr_routes) ? window.__gofastr_routes : [];
    if (routes.some((r) => r.intercept)) loadModule('intercept');
    if (routes.some((r) => r.preload)) loadModule('preload');
    if (routes.some((r) => r.deferred?.length)) loadModule('parts');
    if (window.__gofastr_actions && Object.keys(window.__gofastr_actions).length) loadModule('actionloader');
    if (typeof loadPage === 'function') {
      (window.requestIdleCallback || ((fn) => setTimeout(fn, 150)))(() => loadModule('activelink').catch(() => {}));
    }
    _injectSignalAria();
    _runMountActions();
  };
  if (document.readyState === 'loading' || document.currentScript?.defer) {
    document.addEventListener('DOMContentLoaded', _initialPass);
  } else {
    _initialPass();
  }
