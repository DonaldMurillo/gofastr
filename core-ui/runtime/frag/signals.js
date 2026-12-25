// signals.js: signal store + binding (spec fragment `signals`, marker class; deps: kernel).
// Owns: setSignal, signal binding/broadcast, SSR seed application, signal-set/inc/toggle.

  // Reject prototype-polluting keys on every dynamic write to _signals.
  const isReservedSignalKey = (k) =>
    k === '__proto__' || k === 'constructor' || k === 'prototype';

  Object.assign(_G, {
    _signals: {},
    _fed: new Set(),

    /** Read the current value of a named signal (undefined when unset). */
    getSignal(name) {
      return own(this._signals, name) ? this._signals[name].value : undefined;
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
      for (const fn of s.listeners) {
        try { fn(value); } catch (_) {}
      }
      document.querySelectorAll('[data-cui-signal="' + CSS.escape(String(name)) + '"]').forEach((node) => {
        if (!this._renderSignal(node, s, value)) return;
        if (node.hasAttribute('data-cui-flash-on-update') && !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) {
          const dur = parseInt(node.getAttribute('data-cui-flash-duration-ms') || '600', 10);
          node.classList.remove('cui-flash');
          node.offsetWidth;
          node.classList.add('cui-flash');
          setTimeout(() => node.classList.remove('cui-flash'), dur);
        }
        if (node.hasAttribute('data-cui-scroll-bottom-on-update')) {
          const sel = node.getAttribute('data-cui-scroll-bottom-on-update');
          let target = node;
          if (sel) { try { target = node.querySelector(sel) || document.querySelector(sel) || node; } catch (_) {} }
          Promise.resolve().then(() => { try { target.scrollTop = target.scrollHeight; } catch (_) {} });
        }
      });
    },

    // Render value into one bound node by mode; returns false when html mode refuses non-string values.
    _renderSignal(node, slot, value) {
      const mode = node.getAttribute('data-cui-signal-mode') || 'text';
      if (mode === 'html') {
        if (typeof value !== 'string') return false;
        // Untrusted (URL-seeded) and live-feed slots render as text, never markup.
        if (slot.untrusted || this._fed.has(node.getAttribute('data-cui-signal'))) { node.textContent = value; return true; }
        node.innerHTML = _html(value);
        this.scanAndLoadCSS(node);
        if (node.querySelector?.('[data-hui-toast]')) {
          this.loadModule('headless-feedback').then(() => this._initToasts(node)).catch(() => {});
        }
      } else if (mode !== 'attr' && value && typeof value === 'object' && value.ok === false) {
        const t = value.text ? ('' + value.text).slice(0, 200) : '';
        node.textContent = say('runtime.request_failed_status', 'Request failed ({{status}})', { status: value.status || '?' }) + (t ? ' \u2014 ' + t : '');
      } else {
        let v = value && typeof value === 'object' ? JSON.stringify(value) : String(value ?? '');
        if (mode === 'attr') {
          const attr = (node.getAttribute('data-cui-signal-attr') || 'value').toLowerCase();
          if (this._isUnsafeSignalUrl(attr, v)) v = '';
          if (/^(disabled|hidden|checked|open|selected)$/.test(attr)) {
            const on = !!value && value !== 'false';
            node.toggleAttribute(attr, on);
            if (attr === 'checked') node.checked = on;
            if (attr === 'selected') node.selected = on;
          } else {
            node.setAttribute(attr, v);
            if (attr === 'value' && 'value' in node) node.value = v;
          }
          if (attr === 'data-active') node.querySelectorAll(':scope>[role=tablist]>[role=tab]').forEach((b, k) => b.setAttribute('aria-selected', (b.getAttribute('data-cui-tab-index') || k + '') === v));
        } else {
          node.textContent = v;
        }
      }
      return true;
    },

    // Mark every slot named by [data-cui-live-feed] as untrusted (text-only on every seed path).
    _fedScan() {
      const S = this._signals, old = this._fed, f = this._fed = new Set();
      for (const el of document.querySelectorAll('[data-cui-live-feed]')) f.add(_json(el.getAttribute('data-cui-live-feed'))?.s);
      for (const k of [...old, ...f]) own(S, k) && (S[k].untrusted = 1);
    },

    /** Read the current value of a named signal. */
    signal(name) { return this.getSignal(name); },
  });

  // Delegated signal mutations (tabs, counters, toggles work before any demand module loads).
  document.addEventListener('click', (e) => {
    const node = _E('closest', e.target, '[data-cui-signal-set],[data-cui-signal-inc],[data-cui-signal-toggle]');
    if (!node) return;
    e._cuiSig = !e.defaultPrevented;
    e.preventDefault();

    const set = node.getAttribute('data-cui-signal-set');
    if (set) {
      const sep = set.indexOf(':');
      if (sep) _G.setSignal(sep > 0 ? set.slice(0, sep) : set, sep > 0 ? set.slice(sep + 1) : '');
    }

    const inc = node.getAttribute('data-cui-signal-inc');
    if (inc) {
      const sep = inc.indexOf(':');
      const name = sep > 0 ? inc.slice(0, sep) : inc;
      const delta = sep > 0 ? Number(inc.slice(sep + 1)) : 1;
      _G.setSignal(name, (Number(_G.getSignal(name)) || 0) + delta);
    }

    const toggle = node.getAttribute('data-cui-signal-toggle');
    if (toggle) {
      const current = _G.getSignal(toggle);
      _G.setSignal(toggle, !current || current === 'false' || current === '0');
    }
  });

  // Apply SSR signal seed before hydration (own-prop writes only; non-page keys marked global).
  if (window.__gofastr_signals_seed) {
    const store = _G._signals;
    const seed = window.__gofastr_signals_seed;
    const pageNames = _readInlineJSON('gofastr-signals-page');
    for (const k in seed) {
      if (!own(seed, k) || isReservedSignalKey(k)) continue;
      if (own(store, k)) store[k].value = seed[k];
      else store[k] = { value: seed[k], listeners: [] };
      if (!(Array.isArray(pageNames) && pageNames.includes(k))) store[k].global = true;
    }
  }
  _G._fedScan();
