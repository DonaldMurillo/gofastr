// Declarative form/widget helpers (persist, charcount, clear-on-esc, submit-on-enter, validity, fill, tick-elapsed).
(() => {
  'use strict';
  const G = window.__gofastr;
  const persistWired = new WeakSet();
  const countWired = new WeakSet();
  const clearWired = new WeakSet();
  const enterWired = new WeakSet();
  const validityWired = new WeakSet();
  let ticking = false;
  // Namespaced + component-encoded localStorage keys isolate user drafts from other keys.
  const PERSIST_PREFIX = 'gofastr.persist.';

  document.addEventListener('click', (e) => {
    const btn = e.target.closest?.('[data-cui-fill-input]');
    if (!btn) return;
    const sel = btn.getAttribute('data-cui-fill-input');
    const widget = btn.closest('[data-cui-widget]');
    let target = null;
    try { target = sel && ((widget && widget.querySelector(sel)) || document.querySelector(sel)); } catch (_) {}
    if (!target) return;
    e.preventDefault();
    const explicit = btn.getAttribute('data-cui-fill-text');
    target.value = explicit !== null ? explicit : btn.textContent.trim();
    target.dispatchEvent(new Event('input', { bubbles: true }));
    try { target.focus(); target.select?.(); } catch (_) {}
  });

  function startTicker() {
    if (ticking) return;
    ticking = true;
    let timer = 0;
    const tick = () => {
      const nodes = document.querySelectorAll('[data-cui-tick-elapsed]');
      if (!nodes.length) { clearInterval(timer); ticking = false; return; }
      nodes.forEach((el) => {
        const start = parseInt(el.getAttribute('data-cui-tick-elapsed'), 10);
        if (!start) return;
        const ms = Date.now() - start;
        el.textContent = ms < 1000
          ? G.say('runtime.elapsed_ms', '{{n}}ms', { n: G.formatNumber(ms) })
          : G.say('runtime.elapsed_s', '{{n}}s', { n: G.formatNumber(ms < 10000 ? Math.round(ms / 100) / 10 : Math.round(ms / 1000)) });
      });
    };
    timer = setInterval(tick, 200);
    tick();
  }

  function wirePersist(el) {
    if (persistWired.has(el)) return;
    persistWired.add(el);
    const key = el.getAttribute('data-cui-persist-storage');
    if (!key) return;
    try {
      const saved = localStorage.getItem(PERSIST_PREFIX + encodeURIComponent(key));
      if (saved && !el.value) {
        el.value = saved;
        el.dispatchEvent(new Event('input', { bubbles: true }));
      }
    } catch (_) {}
    el.addEventListener('input', () => {
      try { localStorage.setItem(PERSIST_PREFIX + encodeURIComponent(key), el.value); } catch (_) {}
    });
    if (el.form) el.form.addEventListener('reset', () => {
      try { localStorage.removeItem(PERSIST_PREFIX + encodeURIComponent(key)); } catch (_) {}
    });
  }

  function wireCount(el) {
    if (countWired.has(el)) return;
    countWired.add(el);
    const sel = el.getAttribute('data-cui-charcount-source');
    let src = null;
    try { src = sel && document.querySelector(sel); } catch (_) {}
    if (!src) return;
    const sync = () => { el.textContent = G.say('runtime.charcount', '{{n}} chars', { n: G.formatNumber(src.value.length) }); };
    src.addEventListener('input', sync);
    if (src.form) src.form.addEventListener('reset', () => requestAnimationFrame(sync));
    sync();
  }

  function wireClear(el) {
    if (clearWired.has(el)) return;
    clearWired.add(el);
    el.addEventListener('keydown', (e) => {
      if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229 || !el.value) return;
      e.preventDefault();
      e.stopPropagation();
      el.value = '';
      el.dispatchEvent(new Event('input', { bubbles: true }));
    });
  }

  function wireEnter(form) {
    if (enterWired.has(form)) return;
    enterWired.add(form);
    const isEnter = (e) => e.key === 'Enter' || e.code === 'Enter' || e.keyCode === 13;
    form.addEventListener('keydown', (e) => {
      // Ignore IME composition-ending Enter (isComposing or Safari keyCode 229).
      if (!e.target.matches('textarea') || !isEnter(e) || e.shiftKey || e.isComposing || e.keyCode === 229) return;
      e.preventDefault();
      e.stopPropagation();
      const rs = HTMLFormElement.prototype.requestSubmit;
      if (rs) rs.call(form);
      else form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true }));
    });
    form.addEventListener('keypress', (e) => {
      if (!e.target.matches('textarea') || !isEnter(e) || e.shiftKey) return;
      e.preventDefault();
      e.stopPropagation();
    });
  }

  function wireValidity(form) {
    const sync = () => {
      const disabled = !HTMLFormElement.prototype.checkValidity.call(form);
      document.querySelectorAll('button,input').forEach((btn) => {
        if (btn.form === form && (btn.type === 'submit' || btn.type === 'image') &&
            (form.hasAttribute('data-cui-disable-when-invalid') || btn.hasAttribute('data-cui-disable-when-invalid'))) btn.disabled = disabled;
      });
    };
    if (validityWired.has(form)) { sync(); return; }
    validityWired.add(form);
    form.addEventListener('reset', () => requestAnimationFrame(sync));
    Promise.resolve().then(sync);
  }

  function syncValidity(e) {
    if (e.target.form && validityWired.has(e.target.form)) wireValidity(e.target.form);
  }
  document.addEventListener('input', syncValidity);
  document.addEventListener('change', syncValidity);

  const each = (root, sel, fn) => {
    if (G?._each) return G._each(root, sel, fn);
    const s = root?.querySelectorAll ? root : document;
    try {
      if (s.matches?.(sel)) fn(s);
      s.querySelectorAll(sel).forEach(fn);
    } catch (_) {}
  };

  function scan(root) {
    each(root, '[data-cui-tick-elapsed]', startTicker);
    each(root, '[data-cui-persist-storage]', wirePersist);
    each(root, '[data-cui-charcount-source]', wireCount);
    each(root, '[data-cui-clear-on-esc]', wireClear);
    each(root, 'form[data-cui-submit-on-enter]', wireEnter);
    each(root, 'form[data-cui-disable-when-invalid]', wireValidity);
    each(root, 'button[data-cui-disable-when-invalid],input[data-cui-disable-when-invalid]', (b) => { if (b.form) wireValidity(b.form); });
    const forms = new Set();
    each(root, 'button,input,select,textarea', (el) => { if (el.form && validityWired.has(el.form)) forms.add(el.form); });
    forms.forEach(wireValidity);
  }

  scan(document);
  (G._moduleScanners ||= {}).widgethelpers = scan;
  (G.loadedModules ||= {}).widgethelpers = true;
})();
