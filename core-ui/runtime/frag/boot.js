// boot.js: kernel boot tail (composed LAST). Runs _initialPass() synchronously;
// function declarations hoist into the shared IIFE scope for earlier fragments.

  // Event delegation: [data-action]
  document.addEventListener('click', (e) => {
    const t = _E('closest', e.target, '[data-action]'), at = _E('getAttribute', t, 'data-action-type');
    if (!t || (at && at !== 'click')) return;
    const a = _E('getAttribute', t, 'data-action'), n = closestAttr(e.target, 'data-component') ?? closestAttr(e.target, 'data-widget');
    if (n && a) e.preventDefault(), _G.trigger(n, a, collectParams(t));
  });

  // Event delegation: [data-action-type] / [data-action-<event>]
  for (const eventType of ['input', 'change', 'submit']) {
    document.addEventListener(eventType, (e) => {
      if (e.defaultPrevented) return;
      const t = _E('closest', e.target, `[data-action-type="${eventType}"], [data-action-${eventType}]`);
      if (eventType === 'submit') {
        const f = _isF(e.target) ? e.target : _E('closest', e.target, 'form');
        if (f && !document.__fuiStaticDispatch && !_ok.has(f) && (e.submitter?.getAttribute('data-cui-confirm') || _E('getAttribute', f, 'data-cui-confirm'))) return;
      }
      const a = _E('getAttribute', t, `data-action-${eventType}`) || _E('getAttribute', t, 'data-action');
      const n = closestAttr(e.target, 'data-component') ?? closestAttr(e.target, 'data-widget');
      if (n && a) e.preventDefault(), _G.trigger(n, a, { ...collectParams(t), value: e.target.value ?? '', eventType });
    });
  }

  // Two-way binding: [data-bind]
  document.addEventListener('input', (e) => {
    const t = _E('closest', e.target, '[data-bind]'), k = _E('getAttribute', t, 'data-bind');
    if (k) _G.setState(k, t.value);
  });

  // Component/widget hydration on first interaction (only /__gofastr/widget/<id>.js allowed).
  const hydrated = new Set();
  const hydrate = (n) => {
    if (hydrated.has(n)) return;
    const el = document.querySelector(`[data-widget="${CSS.escape(n)}"]`) ?? document.querySelector(`[data-component="${CSS.escape(n)}"]`);
    if (!el) return;
    hydrated.add(n);
    const s = el.getAttribute('data-behavior');
    if (s && /^\/__gofastr\/widget\/[A-Za-z0-9_-]+\.js(\?[^"'<>]*)?$/.test(s)) {
      const sc = document.createElement('script');
      sc.src = _scriptURL(s);
      document.head.appendChild(sc);
    } else if (s) console.warn('[gofastr] refused data-behavior src:', s);
  };

  // Shared demand-module element scanner.
  const _each = (r, sel, fn) => {
    const s = r?.querySelectorAll ? r : document;
    if (s.matches?.(sel)) fn(s);
    s.querySelectorAll(sel).forEach(fn);
  };

  // Prototype-safe DOM/form helpers (immune to named-control clobbering) + RPC delegation bridge.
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
  const _formAttr = (f, s, n) => s?.hasAttribute('form' + n) ? s.getAttribute('form' + n) : _E('getAttribute', f, n);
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

  const _rpcFormFallback = window.__gofastr._rpcFormFallback = (f, s, o) => {
    _warnModuleUnavailable('RPC');
    if (!_conn(f)) return;
    const sub = s?.form === f ? s : null, a = _formAttrs(f, sub), m = (a[1] || '').toLowerCase();
    let curFd;
    try { curFd = o?.fd && _fdSig(new FormData(f, sub)); } catch (_) {}
    if (a[3] !== null || _E('matches', f, '[data-kiln-tool]') ||
        (m !== 'get' && (m !== 'post' || a[2].toLowerCase() === 'application/json')) ||
        (o && ((o.submitter && (!sub || sub.disabled)) || !_eq(o.ed, _edit(f)) || !_eq(o.a, a) ||
               (o.fd && (!curFd || !_eq(_fdSig(o.fd), curFd)))))) {
      _res(f, false);
      _G._toastOrFallback?.({ variant: 'error', title: say('runtime.submit_failed', 'Could not complete that submission.'), ttl: 6000 });
      return;
    }
    f._cuiNativeSubmit = true;
    try { HTMLFormElement.prototype.requestSubmit.call(f, s || undefined); }
    catch (_) {}
    finally { delete f._cuiNativeSubmit; }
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
    if (!/^(checkbox|radio)$/.test(n.type)) e.preventDefault();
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
      if (_E('closest', e.target, '[data-cui-widget]')?.__fuiW || _E('closest', e.target, '[data-cui-signal-set],[data-cui-signal-inc],[data-cui-signal-toggle]')) return;
      const n = _E('closest', e.target, '[data-cui-rpc],[data-kiln-tool]');
      if (!n || _isF(n) || _E('matches', n, '[data-cui-rpc][data-cui-rpc-trigger="input"]')) return;
      _rpcClick(e, n);
    });

    document.addEventListener('submit', (e) => {
      const f = _isF(e.target) ? e.target : _E('closest', e.target, 'form');
      if (!f || e.defaultPrevented || f._cuiNativeSubmit === true) return;
      const sub = e.submitter, msg = sub?.getAttribute('data-cui-confirm') || _E('getAttribute', f, 'data-cui-confirm');
      if (msg && !_ok.has(f)) {
        e.preventDefault();
        const g = _G._navShown;
        loadModule('confirm').then(() => _G.confirm(f, sub, g));
        return;
      }
      if (!_E('matches', f, '[data-cui-rpc],[data-kiln-tool]')) {
        const a = _formAttrs(f, sub), t = a[6], m = (a[1] || '').toLowerCase(), enc = a[2].toLowerCase();
        if ((t && t.toLowerCase() !== '_self') || m === 'dialog' || sub?.type === 'image' || (m === 'get' ? _G._nativeGET : enc === 'text/plain')) return;
        if (!_G._sameOrigin(new URL(a[0], document.baseURI))) return;
        if (enc !== 'application/json' && !_E('hasAttribute', f, 'data-cui-spa')) return;
      }
      e.preventDefault();
      const o = { confirmed: true, submitter: sub };
      _rpc(f, null, o).catch(() => _rpcFormFallback(f, sub, o));
    });

    document.addEventListener('input', (e) => {
      const c = e.target?.closest?.('[role="combobox"]');
      if (c) {
        const lb = document.getElementById(c.getAttribute('aria-controls') || '');
        if (lb) c.setAttribute('aria-expanded', 'true'), lb.removeAttribute('hidden');
      }
      const f = _E('closest', e.target, '[data-cui-rpc][data-cui-rpc-trigger="input"]');
      if (f) _rpc(f, 'input').catch(() => {});
    });
  }

  // Hover/focus prefetch for [data-cui-prefetch]; marks attempted only on success.
  const _prefetchAttempted = new WeakSet();
  function _prefetch(e) {
    const n = e.target?.closest?.('[data-cui-prefetch]');
    if (!n || _prefetchAttempted.has(n)) return;
    for (const k of n.getAttribute('data-cui-prefetch').split(/\s+/).filter(Boolean)) loadModule(k).then(() => _prefetchAttempted.add(n), () => {});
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
  _markers = _moduleMarkers.concat(_registered).filter((m) => m.name !== 'rpc' || !document.__fuiStaticDispatch);

  // Metadata-driven interaction retention/replay across cold demand-module loads.
  const _interactionReplay = new WeakSet();
  const _warnModuleUnavailable = (n) => console.warn('[gofastr] ' + n + ' module unavailable');
  const _interactionNode = (e, s) => {
    try {
      if (s.event === 'keydown') {
        if (e.altKey || e.ctrlKey || e.metaKey || e.shiftKey || !s.keys?.includes(e.key) || !document.querySelector(s.scope || '')) return null;
        return e.target?.dispatchEvent ? e.target : document.body;
      }
      return e.target?.closest?.(s.selector);
    } catch (_) { return null; }
  };
  const _replayInteraction = (ev, n) => {
    const i = { bubbles: true, cancelable: true, composed: true };
    if (ev.type === 'click') {
      i.view = window;
      for (const k of 'detail button buttons clientX clientY'.split(' ')) i[k] = ev[k];
    } else if (ev.type === 'keydown') {
      for (const k of 'key code location repeat ctrlKey altKey shiftKey metaKey'.split(' ')) i[k] = ev[k];
    }
    let r;
    try { r = new ev.constructor(ev.type, i); }
    catch (_) { r = new Event(ev.type, i); }
    n.dispatchEvent(r);
  };
  for (const marker of _moduleMarkers.concat(_registered)) {
    for (const spec of marker.interactions || []) {
      document.addEventListener(spec.event, async (e) => {
        const n = _interactionNode(e, spec);
        if (!n || _interactionReplay.has(n) || _isModuleLoaded(marker.name)) return;
        e.preventDefault();
        try {
          await loadModule(marker.name);
          _interactionReplay.add(n);
          try { _replayInteraction(e, n); }
          finally { _interactionReplay.delete(n); }
        } catch (_) { _warnModuleUnavailable(marker.name); }
      });
    }
  }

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
  const _injectSignalAria = (r) => {
    const s = r?.querySelectorAll ? r : document, q = '[data-cui-signal]', ns = s.querySelectorAll(q);
    (s.matches?.(q) ? [s, ...ns] : ns).forEach((n) => {
      if ((n.getAttribute('data-cui-signal-mode') || 'text') !== 'text') return;
      const rl = n.getAttribute('role');
      if (!rl) n.setAttribute('role', 'status');
      else if (!/(^|\s)(alert|status)(\s|$)/i.test(rl) && !n.getAttribute('aria-live')) n.setAttribute('aria-live', 'polite');
      if (!n.getAttribute('aria-atomic')) n.setAttribute('aria-atomic', 'true');
    });
  };

  // Fire [data-action-mount] once per mount; mark _cuiM so actionloader skips already-fired nodes.
  const _runMountActions = (r) => {
    if (document.__fuiStaticDispatch) return;
    _each(r, '[data-action-mount]', (el) => {
      if (el._cuiM) return;
      const a = el.getAttribute('data-action-mount'), n = closestAttr(el, 'data-component') ?? closestAttr(el, 'data-widget');
      el._cuiM = 1;
      if (n && a) _G.trigger(n, a, collectParams(el));
    });
  };
  addEventListener('gofastr:navigate', (e) => {
    _G._navigated = true;
    const s = (_G._navRoot = e.detail?.root) || document;
    for (const fn of _detach) fn();
    _scanForModules(s);
    _injectSignalAria(s);
    _runMountActions(s);
    _runScanners(s);
  });

  const _initialPass = () => {
    _bootstrapComponentCSS();
    const h = (el) => {
      const id = el.getAttribute('data-component') ?? el.getAttribute('data-widget');
      if (!id) return;
      el.addEventListener('focus', () => hydrate(id), { once: true });
      el.addEventListener('mouseenter', () => hydrate(id), { once: true });
    };
    _startHydration((n) => {
      h(n);
      for (const c of n.querySelectorAll('[data-component], [data-widget]')) h(c);
      _G.scanAndLoadCSS(n);
      _G.loadComponentCSS(n.dataset.cuiComp);
      _G.loadComponentCSS(n.dataset.cuiScope);
    }, (t) => (_G._moduleScanners?.sse || _scanForModules)(t), ['data-cui-push', 'data-hui-system-offline']);

    _G._routeModules?.();
    if (window.__gofastr_actions && Object.keys(window.__gofastr_actions).length) loadModule('actionloader');
    _injectSignalAria();
    _runMountActions();
  };
  if (document.readyState === 'loading' || document.currentScript?.defer) document.addEventListener('DOMContentLoaded', _initialPass);
  else _initialPass();
