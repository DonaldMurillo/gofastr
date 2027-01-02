// signals.js: signal store + binding (spec fragment `signals`, marker class; deps: kernel).
// Owns: setSignal, signal binding/broadcast, SSR seed application, signal-set/inc/toggle.

  // Reject prototype-polluting keys on every dynamic write to _signals.
  const isReservedSignalKey = (k) =>
    k === '__proto__' || k === 'constructor' || k === 'prototype';

  Object.assign(_G, {
    _signals: {},
    _fed: new Set(),

    /** Read the current value of a named signal (undefined when unset). */
    getSignal(k) {
      return own(this._signals, k) ? this._signals[k].value : undefined;
    },
    /** Push a value into a named signal and reflect into [data-cui-signal] nodes. */
    setSignal(name, value, opts) {
      if (isReservedSignalKey(name)) {
        console.warn('[gofastr] refused reserved signal name:', name);
        return;
      }
      const s = own(this._signals, name) ? this._signals[name] : (this._signals[name] = { value: undefined, listeners: [] });
      s.untrusted = !!opts?.untrusted;
      s.value = value;
      for (const fn of s.listeners) try { fn(value); } catch (_) {}
      const n = String(name), fl = [];
      let red, ts;
      if (_G._flushMut) {
        _G._flushMut();
        let m = _G._sigMap;
        if (!m) {
          m = _G._sigMap = new Map();
          for (const e of _all('[data-cui-signal]')) {
            const a = e.getAttribute('data-cui-signal');
            (m.get(a) || m.set(a, new Set()).get(a)).add(e);
          }
        }
        ts = m.get(n) || [];
      } else {
        ts = _all('[data-cui-signal="' + CSS.escape(n) + '"]');
      }
      for (const node of ts) {
        if (!this._renderSignal(node, s, value)) continue;
        if (node.hasAttribute('data-cui-flash-on-update') && !(red ??= !!window.matchMedia?.('(prefers-reduced-motion: reduce)').matches)) clearTimeout(node._cuiFT), fl.push(node);
        if (node.hasAttribute('data-cui-scroll-bottom-on-update')) {
          const sel = node.getAttribute('data-cui-scroll-bottom-on-update');
          let t = node;
          if (sel) { try { t = node.querySelector(sel) || _one(sel) || node; } catch (_) {} }
          Promise.resolve().then(() => { try { t.scrollTop = t.scrollHeight; } catch (_) {} });
        }
      }
      if (fl.length) requestAnimationFrame(() => {
        fl.forEach((e) => e.classList.remove('cui-flash'));
        D.body?.offsetWidth;
        fl.forEach((e) => {
          if (!e.isConnected) return;
          e.classList.add('cui-flash');
          e._cuiFT = setTimeout(() => e.classList.remove('cui-flash'), parseInt(e.getAttribute('data-cui-flash-duration-ms') || 600));
        });
      });
    },

    // Render value into one bound node by mode; returns false when html mode refuses non-string values.
    _renderSignal(n, s, value) {
      const mode = n.getAttribute('data-cui-signal-mode') || 'text';
      if (mode === 'html') {
        if (typeof value !== 'string') return false;
        // Untrusted (URL-seeded) and live-feed slots render as text, never markup.
        if (s.untrusted || this._fed.has(n.getAttribute('data-cui-signal'))) { n.textContent = value; return true; }
        n.innerHTML = _html(value);
        this.scanAndLoadCSS(n);
        if (n.querySelector?.('[data-hui-toast]')) this.loadModule('headless-feedback').then(() => this._initToasts(n)).catch(() => {});
      } else if (mode !== 'attr' && value && typeof value === 'object' && value.ok === false) {
        const t = value.text ? ('' + value.text).slice(0, 200) : '';
        n.textContent = say('runtime.request_failed_status', 'Request failed ({{status}})', { status: value.status || '?' }) + (t ? ' \u2014 ' + t : '');
      } else {
        let v = value && typeof value === 'object' ? JSON.stringify(value) : String(value ?? '');
        if (mode === 'attr') {
          const a = (n.getAttribute('data-cui-signal-attr') || 'value').toLowerCase();
          if (this._isUnsafeSignalUrl(a, v)) v = '';
          if (/^(disabled|hidden|checked|open|selected)$/.test(a)) {
            const on = !!value && value !== 'false';
            n.toggleAttribute(a, on);
            if (a === 'checked') n.checked = on;
            if (a === 'selected') n.selected = on;
          } else {
            n.setAttribute(a, v);
            if (a === 'value' && 'value' in n) n.value = v;
          }
          if (a === 'data-active') n.querySelectorAll(':scope>[role=tablist]>[role=tab]').forEach((b, k) => b.setAttribute('aria-selected', (b.getAttribute('data-cui-tab-index') || k + '') === v));
        } else {
          n.textContent = v;
        }
      }
      return true;
    },

    // Mark every slot named by [data-cui-live-feed] as untrusted (text-only on every seed path).
    _fedScan() {
      const S = this._signals, old = this._fed, f = this._fed = new Set();
      for (const el of _all('[data-cui-live-feed]')) f.add(_json(el.getAttribute('data-cui-live-feed'))?.s);
      for (const k of [...old, ...f]) own(S, k) && (S[k].untrusted = 1);
    },

    /** Read the current value of a named signal. */
    signal(name) { return this.getSignal(name); },
  });

  // Delegated signal mutations (tabs, counters, toggles work before any demand module loads).
  D.addEventListener('click', (e) => {
    const n = _E('closest', e.target, '[data-cui-signal-set],[data-cui-signal-inc],[data-cui-signal-toggle]');
    if (!n || !D.contains(n)) return;
    e._cuiSig = !e.defaultPrevented;
    e.preventDefault();
    const g = (a) => n.getAttribute('data-cui-signal-' + a), set = g('set'), inc = g('inc'), tog = g('toggle');
    if (set) {
      const i = set.indexOf(':');
      if (i) _G.setSignal(i > 0 ? set.slice(0, i) : set, i > 0 ? set.slice(i + 1) : '');
    }
    if (inc) {
      const i = inc.indexOf(':'), k = i > 0 ? inc.slice(0, i) : inc;
      _G.setSignal(k, (Number(_G.getSignal(k)) || 0) + (i > 0 ? Number(inc.slice(i + 1)) : 1));
    }
    if (tog) {
      const c = _G.getSignal(tog);
      _G.setSignal(tog, !c || c === 'false' || c === '0');
    }
  });

  // Apply SSR signal seed before hydration (own-prop writes only; non-page keys marked global).
  if (window.__gofastr_signals_seed) {
    const S = _G._signals;
    const seed = window.__gofastr_signals_seed;
    const p = _readInlineJSON('gofastr-signals-page');
    for (const k in seed) {
      if (!own(seed, k) || isReservedSignalKey(k)) continue;
      if (own(S, k)) S[k].value = seed[k];
      else S[k] = { value: seed[k], listeners: [] };
      if (!(Array.isArray(p) && p.includes(k))) S[k].global = true;
    }
  }
  _G._fedScan();
