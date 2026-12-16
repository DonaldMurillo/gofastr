// headless-combobox: the behaviour module for this package's
// comboboxes — a [role=combobox] input paired with its
// [role=listbox] through aria-controls. The input owns focus through
// every interaction; the module owns the keyboard contract
// (ArrowDown/ArrowUp open and move aria-activedescendant with wrap,
// Home/End jump, Enter commits the active option, Escape closes and a
// second Escape clears the query, Tab closes and lets focus move),
// pointer picks, focus auto-open, outside-click close, and the static
// list's client-side filtering. The RPC debounce and the signal swap
// are the kernel's data-cui-rpc contract, not reimplemented here.
(function () {
  'use strict';
  const NAME = 'headless-combobox';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  function inputOf(lb) {
    return lb && lb.id ? document.querySelector('[data-hui-combobox-input][aria-controls="' + CSS.escape(lb.id) + '"]') : null;
  }

  function partOf(lb, sel) {
    const input = inputOf(lb);
    const root = input && input.closest('[data-hui-combobox]');
    return root && root.querySelector(sel);
  }

  function lbOf(input) {
    const id = input && input.getAttribute('aria-controls');
    return id ? document.getElementById(id) : null;
  }

  function closest(t, sel) {
    return t && t.closest ? t.closest(sel) : null;
  }

  function clearActive(lb) {
    for (const o of lb.querySelectorAll('[role="option"].is-active')) o.classList.remove('is-active');
  }

  function highlight(lb, opt) {
    clearActive(lb);
    if (opt) {
      opt.classList.add('is-active');
      // The list scrolls to keep the active row in sight; "nearest"
      // moves it only as far as it must, and never when it shows.
      opt.scrollIntoView({ block: 'nearest' });
      const input = inputOf(lb);
      if (input) input.setAttribute('aria-activedescendant', opt.id || '');
    }
  }

  function say(lb, what) {
    const status = partOf(lb, '[data-hui-combobox-status]');
    if (status) status.textContent = what || '';
  }

  function announce(lb) {
    // The count sentence travels on the listbox; {n} is written in
    // when the count is known. No sentence, no announcement. The
    // no-results word travels on the status region it is said in.
    const fmt = lb.getAttribute('data-hui-combobox-count');
    if (!fmt) return;
    const n = options(lb).length;
    if (n === 0) {
      const status = partOf(lb, '[data-hui-combobox-status]');
      say(lb, (status && status.getAttribute('data-hui-combobox-no-results')) || '');
      return;
    }
    say(lb, fmt.replaceAll('{{n}}', () => NS.formatNumber(n)));
  }

  // mode: 0 closed, 1 listbox open, 2 empty message open.
  function setPanel(input, lb, mode) {
    const empty = partOf(lb, '[data-hui-combobox-empty]');
    if (empty) empty.hidden = mode !== 2;
    if (lb) {
      lb.hidden = mode !== 1;
      if (mode !== 1) clearActive(lb);
    }
    input.setAttribute('aria-expanded', mode === 1 || (mode === 2 && !!empty) ? 'true' : 'false');
    if (mode !== 1) input.setAttribute('aria-activedescendant', '');
  }

  function syncPanel(input, lb) {
    if (lb.querySelector('[role="option"]:not([hidden])')) setPanel(input, lb, 1);
    else if ((input.value || '').trim()) setPanel(input, lb, 2);
    else setPanel(input, lb, 0);
  }

  // sameOriginDest for the pre-boot pick path: a javascript: or data:
  // URL resolves to the opaque "null" origin and is refused.
  function sameOriginDest(u) {
    try { return new URL(String(u ?? ''), location.href).origin === location.origin; }
    catch (_) { return false; }
  }

  // A picker's hidden value input, or null for a search combobox.
  function pickValueOf(input) {
    const root = input.closest('[data-hui-combobox-pick]');
    return root && root.querySelector('[data-hui-combobox-value]');
  }

  // The label a picker last committed: what the input showed when the
  // page drew it, then each pick. Typing that is not a pick goes back
  // to it on blur; clearing the input clears the value.
  const committed = new WeakMap();
  function committedLabel(input) {
    return committed.has(input) ? committed.get(input) : input.defaultValue;
  }

  function setPicked(input, hidden, value, label) {
    committed.set(input, label);
    input.value = label;
    if (hidden.value === value) return;
    hidden.value = value;
    // The host form hears the edit (its leave guard, its watchers).
    hidden.dispatchEvent(new Event('input', { bubbles: true }));
    hidden.dispatchEvent(new Event('change', { bubbles: true }));
  }

  function pickOption(input, lb, opt, navigationClaimed) {
    if (!opt) return;
    const hidden = pickValueOf(input);
    if (hidden) {
      setPicked(input, hidden, opt.getAttribute('data-value') || '',
        opt.getAttribute('data-label') || (opt.textContent || '').trim());
      setPanel(input, lb, 0);
      return;
    }
    const val = opt.getAttribute('data-value') || (opt.textContent || '').trim();
    input.value = val;
    input.dispatchEvent(new Event('change', { bubbles: true }));
    setPanel(input, lb, 0);
    if (navigationClaimed) return;
    // A picked option's destination rides data-cui-push-state (or the
    // anchor's own href): a same-origin pick navigates through the SPA
    // navigator, closing any enclosing widget first so the navigation
    // is not behind a backdrop.
    const dest = opt.getAttribute('data-cui-push-state') ||
      (opt.tagName === 'A' ? opt.getAttribute('href') : null);
    if (dest && (NS._originOK ? NS._originOK(dest) : sameOriginDest(dest))) {
      const widget = opt.closest('[data-cui-widget]');
      if (widget && NS.closeWidget) {
        try { NS.closeWidget(widget.getAttribute('data-cui-widget')); } catch (_) {}
      }
      if (NS.navigate) NS.navigate(dest);
      else location.href = dest;
    }
  }

  function options(lb) {
    return Array.from(lb.querySelectorAll(
      '[role="option"]:not([aria-disabled="true"]):not([hidden])'
    ));
  }

  // Escape on an open popup listbox belongs to the listbox alone. The
  // modal, intercept overlay and disclosure around a combobox each
  // close on a document-level Escape too, and listeners on one node
  // run in the order they were added, which depends on which module
  // loaded first. So this half runs in the capture phase, ahead of
  // every bubbling listener, and stops the key there: one Escape
  // closes the list and keeps the half-filled form. Once the list is
  // closed, Escape travels on as usual. An inline listbox (a command
  // palette's results) is the dialog's own content, so its Escape
  // goes on to close the dialog.
  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229) return;
    const input = closest(e.target, '[data-hui-combobox-input]');
    if (!input || input.hasAttribute('data-hui-combobox-inline') || input.getAttribute('aria-expanded') !== 'true') return;
    const lb = lbOf(input);
    if (!lb) return;
    e.preventDefault();
    e.stopPropagation();
    setPanel(input, lb, 0);
  }, true);

  document.addEventListener('keydown', (e) => {
    const input = closest(e.target, '[data-hui-combobox-input]');
    if (!input || e.isComposing || e.keyCode === 229) return;
    const lb = lbOf(input);
    if (!lb) return;
    const opts = options(lb);
    const activeId = input.getAttribute('aria-activedescendant');
    const activeIdx = opts.findIndex((o) => o.id === activeId);
    const isOpen = input.getAttribute('aria-expanded') === 'true';

    switch (e.key) {
      case 'ArrowDown': {
        if (opts.length === 0) return;
        e.preventDefault();
        if (!isOpen) { setPanel(input, lb, 1); highlight(lb, opts[0]); return; }
        highlight(lb, opts[(activeIdx + 1 + opts.length) % opts.length]);
        return;
      }
      case 'ArrowUp': {
        if (opts.length === 0) return;
        e.preventDefault();
        if (!isOpen) { setPanel(input, lb, 1); highlight(lb, opts[opts.length - 1]); return; }
        highlight(lb, opts[activeIdx < 0 ? opts.length - 1 : (activeIdx - 1 + opts.length) % opts.length]);
        return;
      }
      case 'Home': {
        if (!isOpen || opts.length === 0) return;
        e.preventDefault();
        highlight(lb, opts[0]);
        return;
      }
      case 'End': {
        if (!isOpen || opts.length === 0) return;
        e.preventDefault();
        highlight(lb, opts[opts.length - 1]);
        return;
      }
      case 'Enter': {
        if (e.defaultPrevented) return;
        e.preventDefault();
        if (!isOpen || activeIdx < 0) return;
        pickOption(input, lb, opts[activeIdx]);
        return;
      }
      case 'Escape': {
        // An open list was closed by the capture listener above.
        if (input.value) {
          e.preventDefault();
          input.value = '';
          input.dispatchEvent(new Event('input', { bubbles: true }));
          setPanel(input, lb, 0);
        }
        return;
      }
      case 'Tab': {
        if (isOpen) setPanel(input, lb, 0);
        return;
      }
    }
  });

  document.addEventListener('mousedown', (e) => {
    const opt = closest(e.target, '[role="option"]');
    if ((opt && opt.closest('[data-hui-combobox-listbox]')) || closest(e.target, '[data-hui-combobox-empty]')) {
      e.preventDefault();
    }
  });

  // Click-to-pick, delegated so island-swapped options are covered.
  document.addEventListener('click', (e) => {
    if (e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const opt = closest(e.target, '[role="option"]');
    if (!opt || opt.getAttribute('aria-disabled') === 'true') return;
    const lb = opt.closest('[data-hui-combobox-listbox]');
    const input = lb && lb.id && inputOf(lb);
    if (!input) return;
    pickOption(input, lb, opt, e._cuiNav || (e.defaultPrevented && !e._cuiSig));
    e.preventDefault();
  });

  // Focus auto-open: a refocused input whose listbox already holds
  // options reopens so the reader can continue.
  document.addEventListener('focusin', (e) => {
    const input = closest(e.target, '[data-hui-combobox-input]');
    if (!input) return;
    // A picker selects its label on focus: typing searches afresh
    // rather than appending to the picked name.
    if (pickValueOf(input) && input.select) input.select();
    const lb = lbOf(input);
    if (!lb) return;
    if (lb.hasAttribute('data-hui-combobox-static')) syncPanel(input, lb);
    else if (lb.querySelector('[role="option"]') || (input.hasAttribute('data-hui-combobox-inline') && lb.firstChild)) setPanel(input, lb, 1);
  });

  // A picker's input leaving focus keeps the value it shows: typed
  // text that was never picked goes back to the committed label, and
  // an emptied input clears the value.
  document.addEventListener('focusout', (e) => {
    const input = closest(e.target, '[data-hui-combobox-input]');
    const hidden = input && pickValueOf(input);
    if (!hidden) return;
    if (!(input.value || '').trim()) setPicked(input, hidden, '', '');
    else if (input.value !== committedLabel(input)) input.value = committedLabel(input);
  });

  // Outside-click closes any open combobox.
  document.addEventListener('click', (e) => {
    for (const input of document.querySelectorAll('[data-hui-combobox-input][aria-expanded="true"]')) {
      const lb = lbOf(input);
      const empty = partOf(lb, '[data-hui-combobox-empty]');
      if (input.contains(e.target) || (lb && lb.contains(e.target)) || (empty && empty.contains(e.target))) continue;
      setPanel(input, lb, 0);
    }
  });

  // The island dialect's loading word: the input event fired the RPC
  // (the kernel owns the debounce and the swap); the status region
  // says the word until the swap lands and the arrival pass announces
  // the count. The word rides the loader carrier's hook.
  document.addEventListener('input', (e) => {
    const loader = closest(e.target, '[data-hui-combobox-loader]');
    if (loader) {
      const root = loader.closest('[data-hui-combobox]');
      const status = root && root.querySelector('[data-hui-combobox-status]');
      const word = loader.getAttribute('data-hui-combobox-loading') || '';
      if (status && word) status.textContent = word;
    }
  }, true);

  // Static-option filtering: hide non-matches, show all when the query
  // clears, highlight the first match, and announce through the count
  // sentence.
  document.addEventListener('input', (e) => {
    const input = closest(e.target, '[data-hui-combobox-input]');
    const lb = lbOf(input);
    if (!lb || !lb.hasAttribute('data-hui-combobox-static')) return;
    const q = (input.value || '').toLowerCase().trim();
    let firstVisible = null;
    for (const opt of lb.querySelectorAll('[role="option"]')) {
      const match = !q || (opt.textContent || '').toLowerCase().includes(q);
      opt.hidden = !match;
      if (match && !firstVisible) firstVisible = opt;
    }
    if (firstVisible) { setPanel(input, lb, 1); highlight(lb, firstVisible); }
    else setPanel(input, lb, 2);
    announce(lb);
  });

  // An island listbox's rows arrive by the kernel's html signal swap,
  // which replaces the listbox's children: the arrival pass sees the
  // new rows (or nothing at all, for an empty swap), never the listbox.
  // An observer on the listbox's own children hears every swap and
  // replaces the "Loading…" the input wrote with the count, or the
  // no-results word.
  const watched = new WeakSet();
  function watchIsland(lb) {
    if (watched.has(lb) || typeof MutationObserver !== 'function') return;
    watched.add(lb);
    new MutationObserver(() => {
      const input = inputOf(lb);
      if (input) input.setAttribute('aria-activedescendant', '');
      announce(lb);
      if (lb.hasAttribute('data-search')) return;
      if (input && document.activeElement === input) syncPanel(input, lb);
    }).observe(lb, { childList: true });
  }

  // The arrival pass: announce the static list's count, and watch each
  // island listbox for its swaps. A static list whose input already has
  // focus opens: a widget that focuses its input on open (the command
  // palette) does so before this module binds, so the focusin that
  // would open the list never reaches it.
  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    const list = scope.matches && scope.matches('[data-hui-combobox-listbox]')
      ? [scope] : scope.querySelectorAll('[data-hui-combobox-listbox]');
    for (const lb of list) {
      if (lb.hasAttribute('data-hui-combobox-static')) announce(lb);
      else { watchIsland(lb); if (options(lb).length) announce(lb); }
      const input = inputOf(lb);
      if (input && document.activeElement === input && (lb.querySelector('[role="option"]') || (input.hasAttribute('data-hui-combobox-inline') && lb.firstChild))) setPanel(input, lb, 1);
    }
  }

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
