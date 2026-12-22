// headless: the behaviour module for this package's data-hui-* hooks.
// The package that renders the markup owns the JavaScript that binds
// it, the way it owns the stylesheet that styles it: the host serves
// this file as the runtime module "headless" at
// /__gofastr/runtime/headless.js, and the kernel loads it when one of
// its markers is on the page, at boot, on DOM insertion, or after a
// client navigation, handing every inserted subtree and every
// post-navigation document to scan() below. Nothing here observes the
// DOM on its own: a MutationObserver or a navigate listener of our
// own would arm everything a second time on top of the kernel's pass.
//
// Every sentence this module writes arrived as a data-hui-* attribute
// the component rendered from its Strings, so a translated page
// announces in its own language. The only attributes it writes back
// are its own runtime-owned hooks, data-hui-when-off and
// data-hui-drop-over, which no component renders.
(function () {
  'use strict';
  const NAME = 'headless';
  const NS = window.__gofastr ||= {};
  // The kernel fetches a module once per page, but anything that
  // evaluates this file a second time must bind nothing twice.
  NS.loadedModules = NS.loadedModules || {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;

  // The loaded flag is set before anything installs, the contract
  // every registered module keeps: a script that failed halfway has
  // its cached promise dropped, so a retry re-executes this file and
  // would install every listener of the first pass a second time.
  // Everything below the flag is once()-guarded, delegated from the
  // document, or owned by a WeakMap, so running past this point twice
  // binds nothing twice — but only the flag first keeps a half-failed
  // file from being retried into a double install.
  NS.loadedModules[NAME] = true;

  const HEX = /^#([0-9a-f]{3}|[0-9a-f]{6})$/i;
  const DKEY = 'hui.system.dismissed';
  const q = (el, s) => el.querySelector(s);
  const qa = (el, s) => el.querySelectorAll(s);
  const ga = (el, a) => el.getAttribute(a);
  const on = (el, ev, fn) => el.addEventListener(ev, fn);
  const say = (el, t) => { el.textContent = ''; requestAnimationFrame(() => { el.textContent = t; }); };
  const doc = document;

  const within = (r, s) => [...(r.matches?.(s) ? [r] : []), ...qa(r, s)];
  const armed = new WeakMap();
  const once = (el, k) => {
    let s = armed.get(el);
    if (!s) armed.set(el, s = new Set());
    return !s.has(k) && !!s.add(k);
  };

  // ─── reveal (Password) ──────────────────────────────────────────

  // reveal retypes the input and swaps both the button's visible text
  // and its accessible name, so both say what the button will do NEXT.
  // The alternate hide strings come from data-hui-reveal-hide* on the
  // button, and the initial show strings are cached on first click so
  // no English words live in script. The caret is kept where the reader
  // left it: a reveal that costs the typing position fights the person
  // using it.
  function reveal(btn) {
    const shell = btn.closest('[data-hui-affix]'), input = shell && q(shell, '[data-hui-affix-input]');
    if (!input) return;
    const show = input.type !== 'text', s = btn._rs || (btn._rs = [btn.textContent, ga(btn, 'aria-label')]);
    input.type = show ? 'text' : 'password';
    btn.textContent = (show && btn.dataset.huiRevealHide) || s[0];
    const lbl = (show && btn.dataset.huiRevealHideLabel) || s[1];
    if (lbl) btn.setAttribute('aria-label', lbl);
    const at = input.value.length;
    input.focus();
    try { input.setSelectionRange(at, at); } catch {}
  }

  function syncColour(el) {
    const shell = el.closest('[data-hui-affix]');
    if (!shell) return;
    const swatch = q(shell, '[data-hui-affix-swatch]'), text = q(shell, '[data-hui-affix-input]');
    if (!swatch || !text) return;
    if (el === swatch) {
      text.value = swatch.value.toUpperCase();
      shell.removeAttribute('data-invalid');
      return;
    }
    const v = text.value.trim();
    if (HEX.test(v)) {
      swatch.value = v.length === 4 ? '#' + v[1] + v[1] + v[2] + v[2] + v[3] + v[3] : v;
      shell.removeAttribute('data-invalid');
    } else if (v) {
      shell.setAttribute('data-invalid', '');
    }
  }

  // ─── form errors (Form with a ValidationSummary) ────────────────

  // A failed submit is announced by moving focus to the summary, once
  // per form element. A swap that brings the SAME form back (an island
  // re-render of the region around it) must not steal focus again; a
  // NEW form element with the same errors is focused, because a reader
  // who submitted again and failed again has to be told.
  function armErrors(root) {
    let done;
    for (const f of within(root, '[data-hui-form-errors]')) {
      const s = q(f, '[role="alert"][tabindex="-1"]');
      if (s && once(f, 'errors') && !done) { s.focus(); done = 1; }
    }
  }

  function armActions(root) {
    for (const btn of within(root, '[data-hui-action]')) {
      const idle = q(btn, '[data-hui-action-idle]'), done = q(btn, '[data-hui-action-done]'), endpoint = btn.dataset.huiActionEndpoint;
      if (!idle || !done || !endpoint) continue;
      const spec = { endpoint, method: btn.dataset.huiActionMethod || 'POST', idle, done, pressed: btn.hasAttribute('aria-pressed') };
      if (btn.dataset.huiActionGroup) spec.group = btn.dataset.huiActionGroup;
      if (btn.hasAttribute('data-hui-action-untoggle')) spec.untoggle = btn.dataset.huiActionUntoggle || '';
      NS.action.bind(btn, spec);
    }
  }

  function showFiles(root) {
    const input = doc.getElementById(root.dataset.huiDropInput), list = q(root, '[data-hui-drop-list]'), status = q(root, '[data-hui-drop-status]');
    if (!input || !list) return;
    list.textContent = '';
    const box = root.closest('[data-hui-field]') || root, max = root.dataset.huiDropMax, big = max && [...input.files].find((f) => f.size > max * 1048576);
    q(box, '[data-hui-drop-error]')?.remove();
    // A file over the limit is refused here, where it was chosen, and never sent.
    if (big) {
      const p = doc.createElement('p');
      p.setAttribute('data-hui-field-error', 'live');
      p.setAttribute('data-hui-drop-error', '');
      p.setAttribute('role', 'alert');
      p.textContent = (root.dataset.huiDropBig || '').replaceAll('{{name}}', () => big.name).replaceAll('{{size}}', () => NS.formatNumber(Math.ceil(big.size / 1048576)));
      input.value = '';
      box.append(p);
    }
    const files = input.files, names = [], clear = q(root, '[data-hui-drop-clear]');
    if (clear) clear.hidden = !files.length;
    for (const f of files) {
      list.appendChild(doc.createElement('li')).textContent = f.name;
      names.push(f.name);
    }
    if (!status) return;
    const n = files.length;
    status.textContent = n === 1
      ? (root.dataset.huiDropOne || '').replaceAll('{{name}}', () => files[0].name)
      : n > 1
        ? (root.dataset.huiDropMany || '').replaceAll('{{n}}', () => NS.formatNumber(n)).replaceAll('{{names}}', () => names.join(', '))
        : '';
  }

  function armDrop(root) {
    if (!once(root, 'drop')) return;
    on(root, 'click', (e) => {
      const input = e.target.closest('[data-hui-drop-clear]') && doc.getElementById(root.dataset.huiDropInput);
      if (!input) return;
      input.value = '';
      input.dispatchEvent(new Event('change', { bubbles: true }));
      input.focus();
    });
    const stop = (e) => { e.preventDefault(); e.stopPropagation(); }, clr = () => { delete root.dataset.huiDropOver; };
    for (const ev of ['dragenter', 'dragover']) on(root, ev, (e) => { stop(e); root.dataset.huiDropOver = ''; });
    on(root, 'dragleave', clr);
    on(root, 'drop', (e) => {
      stop(e);
      clr();
      const input = doc.getElementById(root.dataset.huiDropInput);
      if (!input || input.disabled || !e.dataTransfer) return;
      let dropped = e.dataTransfer.files;
      if (!input.multiple && dropped.length > 1) {
        const one = new DataTransfer();
        one.items.add(dropped[0]);
        dropped = one.files;
      }
      input.files = dropped;
      input.dispatchEvent(new Event('change', { bubbles: true }));
    });
  }

  let dismissed;
  try { dismissed = new Set(JSON.parse(sessionStorage.getItem(DKEY) || '[]')); } catch { dismissed = new Set(); }

  function dismissID(id) {
    dismissed.add(id);
    try { doc.cookie = 'gofastr.banner-dismiss.' + encodeURIComponent(id) + '=1;path=/'; } catch {}
    try { sessionStorage.setItem(DKEY, JSON.stringify([...dismissed])); } catch {}
  }

  function armSystem(root) {
    for (const el of within(root, '[data-hui-system]')) {
      if (el.hasAttribute('data-hui-system-offline')) el.hidden = !sseLost(NS.sseStatus);
      else if (!el.hidden && dismissed.has(el.dataset.huiSystemId)) el.hidden = true;
    }
  }

  // sseLost reads the connection state sse.js mirrors onto
  // window.__gofastr.sseStatus — one object mutated in place, and the
  // same shape on every gofastr:sse-status detail: lost once a retry
  // is actually scheduled, because a blip during the first connect is
  // not an outage. The field names read here are pinned to the ones
  // sse.js assigns by a source gate in behavior_test.go, so a rename
  // there fails in this package's tests, not in production.
  function sseLost(st) {
    return !!st && st.connected === false && st.retryCount > 0;
  }

  // ─── table (Table) ──────────────────────────────────────────────

  // An island sort or page turn is a swap: the runtime writes the
  // region's HTML, the anchor the reader clicked is destroyed with
  // it, and focus falls to <body> with nothing saying what changed.
  // The click listener accepts a signal-bound table and records the
  // clicked control's identity and replacement region; when a fresh
  // answer inserts a table in that region, armTables returns focus
  // to the same control in that region — the same column's anchor
  // for a sort, the same page's anchor for a page turn, the current
  // page's anchor when the answer has fewer pages, and the scroll
  // region when the answer dropped the control — and copies the
  // sentence the server rendered into data-hui-table-announcement
  // into the status. A failed answer inserts no table and leaves the
  // existing focus and status alone.
  function armTables(root) {
    const p = NS._huiTableSwap;
    if (!p) return;
    // Thirty seconds covers a cold module fetch and a slow answer; it
    // still prevents an old click from owning a later passive swap.
    if (p[3] + 3e4 < Date.now()) return NS._huiTableSwap = null;
    for (const x of within(root, '[data-hui-table]')) {
      if (x.parentNode !== p[2]) continue;
      NS._huiTableSwap = null;
      // a column key and a page number are both anything a query can
      // encode, and one with a quote or a bracket in it must find its
      // control like any other. The control the answer dropped leaves
      // el null — for a page that is gone, the current page's anchor
      // is where the reader lands — and the scroll region, the
      // table's own focusable surface, takes the focus after that.
      let el = null;
      for (const a of qa(x, '[' + CSS.escape(p[0]) + ']')) {
        if (ga(a, p[0]) === p[1]) { el = a; break; }
      }
      if (!el) el = (p[0] === 'data-hui-page' && q(x, '[aria-current="page"]')) || q(x, '[data-hui-table-scroll]');
      el.focus({ preventScroll: !0 });
      const status = q(x, '[data-hui-table-status]');
      if (status) say(status, ga(x, 'data-hui-table-announcement') || '');
      return;
    }
  }

  // A header checkbox (data-hui-table-select-all) governs the row
  // checkboxes its value names inside its own table: checking it
  // checks them, and their states show it checked, clear or mixed.
  function selectGroup(all) {
    const x = all.closest('[data-hui-table]'), name = ga(all, 'data-hui-table-select-all');
    return x ? [...qa(x, 'input[type="checkbox"]')].filter((b) => b !== all && b.name === name && !b.disabled) : [];
  }
  function syncSelectAll(all) {
    const boxes = selectGroup(all), n = boxes.length, on = boxes.filter((b) => b.checked).length;
    all.checked = !!n && on === n;
    all.indeterminate = !!on && on < n;
  }
  function armSelectAll(root, emit) {
    for (const all of within(root, '[data-hui-table-select-all]')) syncSelectAll(all);
    for (const sel of within(root, '[data-hui-selection]')) countSelection(sel, emit);
  }

  function countSelection(sel, emit) {
    const values = [];
    for (const box of qa(sel, 'input[type="checkbox"]:checked:not([data-hui-table-select-all])')) {
      const f = box.closest('form');
      if (!f || !sel.contains(f)) values.push(box.value);
    }
    const n = values.length, text = NS.formatNumber(n);
    for (const slot of qa(sel, '[data-hui-selection-count]')) slot.textContent = text;
    const sig = ga(sel, 'data-hui-selection-signal');
    if (sig && !/^(__proto__|constructor|prototype)$/.test(sig) && NS.setSignal && NS.getSignal(sig) !== n) NS.setSignal(sig, n);
    const key = values.join('\x00'), changed = sel._huiSel !== key;
    sel._huiSel = key;
    if (emit && changed) sel.dispatchEvent(new CustomEvent('selection:change', { bubbles: true, detail: { count: n, values } }));
  }

  // ─── delegated listeners ────────────────────────────────────────

  // Clicks, typing and the two custom events are delegated from the
  // document and bound once at load, which is why markup that arrives
  // later (an island swap, a client navigation) needs no re-binding
  // for them: the listener was never on the element.
  on(doc, 'click', (e) => {
    const t = e.target;
    if (!t?.closest) return;
    const c = t.closest('[data-hui-table-sort],[data-hui-page]'),
      table = c?.closest('[data-hui-table-signal]'),
      attr = c?.hasAttribute('data-hui-page') ? 'data-hui-page' : 'data-hui-table-sort';
    NS._huiTableSwap = table && [attr, ga(c, attr), table.parentNode, Date.now()];
    const btn = t.closest('[data-hui-reveal]');
    if (btn) { e.preventDefault(); reveal(btn); return; }
    const dismiss = t.closest('[data-hui-system-dismiss]'), el = dismiss?.closest('[data-hui-system]');
    if (el) {
      e.preventDefault();
      el.hidden = true;
      if (el.dataset.huiSystemId) dismissID(el.dataset.huiSystemId);
    }
  });

  on(doc, 'input', (e) => {
    const t = e.target;
    if (t?.matches?.('[data-hui-affix-swatch], [data-hui-color] [data-hui-affix-input]')) syncColour(t);
  });

  on(doc, 'change', (e) => {
    const t = e.target;
    if (!t?.closest) return;
    const root = t.closest('[data-hui-drop]');
    if (root && t.type === 'file') showFiles(root);
    if (t.matches('[data-hui-table-select-all]')) {
      const want = t.checked;
      for (const b of selectGroup(t)) {
        if (b.checked === want) continue;
        b.checked = want;
        b.dispatchEvent(new Event('change', { bubbles: true }));
      }
      syncSelectAll(t);
      return;
    }
    if (t.type !== 'checkbox') return;
    const sel = t.closest('[data-hui-selection]');
    if (sel) countSelection(sel, true);
    const x = t.name && t.closest('[data-hui-table]');
    if (!x) return;
    for (const all of qa(x, '[data-hui-table-select-all]')) {
      if (ga(all, 'data-hui-table-select-all') === t.name) syncSelectAll(all);
    }
  });

  on(doc, 'reset', () => setTimeout(() => armSelectAll(doc, true), 0));
  on(doc, 'action:rolled-back', (e) => {
    const btn = e.target?.closest?.('[data-hui-action]'), s = btn && q(btn, '[data-hui-action-status]');
    if (s) say(s, btn.dataset.huiActionFailed || '');
  });
  on(doc, 'gofastr:sse-status', (e) => { const lost = sseLost(e?.detail); for (const b of qa(doc, '[data-hui-system-offline]')) b.hidden = !lost; });

  function scan(root) {
    if (root === doc) NS._huiTableSwap = null;
    const scope = root?.querySelectorAll ? root : doc;
    armErrors(scope);
    armActions(scope);
    for (const r of within(scope, '[data-hui-drop]')) armDrop(r);
    armTables(scope);
    armSelectAll(scope);
    armSystem(scope);
  }

  scan(doc);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
