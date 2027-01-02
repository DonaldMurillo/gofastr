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
  const NAME = 'headless-combobox', NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;

  const LIST = '[data-hui-combobox-listbox]';
  const doc = document, INPUT = '[data-hui-combobox-input]', STATUS = '[data-hui-combobox-status]', EMPTY = '[data-hui-combobox-empty]', dismissed = new WeakSet(), stale = new WeakSet(), openedAt = new WeakMap(), wait = new WeakMap();
  const closest = (t, sel) => t?.closest?.(sel),
    eventInput = e => closest(e.target, INPUT),
    partOf = (lb, sel) => lb.closest('[data-hui-combobox]')?.querySelector(sel),
    inputOf = lb => partOf(lb, INPUT),
    lbOf = input => input && doc.getElementById(input.getAttribute('aria-controls'));

  function clearActive(lb) {
    for (const o of lb.querySelectorAll('[role="option"].is-active')) o.classList.remove('is-active');
  }

  function highlight(lb, opt) {
    clearActive(lb);
    opt.classList.add('is-active');
    opt.scrollIntoView({ block: 'nearest' });
    inputOf(lb)?.setAttribute('aria-activedescendant', opt.id);
  }

  function announce(lb) {
    const status = partOf(lb, STATUS), fmt = lb.dataset.huiComboboxCount;
    if (!status || !fmt) return;
    const n = options(lb).length;
    status.textContent = n ? fmt.replaceAll('{{n}}', () => NS.formatNumber(n)) : status.dataset.huiComboboxNoResults || '';
  }

  // mode: 0 closed, 1 listbox open, 2 empty message open.
  function setPanel(input, lb, mode) {
    const empty = partOf(lb, EMPTY), was = showing(lb);
    if (empty) empty.hidden = mode !== 2;
    lb.hidden = mode !== 1;
    input.setAttribute('aria-expanded', String(!lb.hidden));
    if (lb.hidden) {
      clearActive(lb);
      input.setAttribute('aria-activedescendant', '');
    }
    if (mode) {
      dismissed.delete(input);
      if (!was) openedAt.set(input, performance.now());
    } else {
      dismissed.add(input);
      const status = partOf(lb, STATUS);
      if (status) status.textContent = '';
    }
  }

  const showing = lb => lb && (!lb.hidden || partOf(lb, EMPTY)?.hidden === false);
  function autoHi(input, lb) {
    if (lb.hidden || stale.has(input) || wait.has(input) || !input.hasAttribute('data-hui-combobox-auto-highlight')) return;
    const cur = input.getAttribute('aria-activedescendant'), opts = options(lb);
    if (cur && opts.some(o => o.id === cur)) return;
    if (opts[0]) highlight(lb, opts[0]);
    else clearActive(lb);
  }
  function openFocus(input, lb, load) {
    if (load && input.hasAttribute('data-hui-combobox-fetch-on-focus') && !options(lb).length) {
      input.dispatchEvent(new Event('input', { bubbles: true }));
    }
    if (lb.querySelector('[role="option"]') || (input.hasAttribute('data-hui-combobox-inline') && lb.firstChild)) {
      setPanel(input, lb, 1);
      autoHi(input, lb);
    }
  }
  function syncPanel(input, lb, all) {
    if (all) {
      let first, shown = 0, q = input.value.toLowerCase().trim();
      for (const opt of lb.querySelectorAll('[role="option"]')) {
        const match = !q || opt.textContent.toLowerCase().includes(q);
        opt.hidden = !match;
        if (match) {
          shown = 1;
          if (!first && opt.getAttribute('aria-disabled') !== 'true') first = opt;
        }
      }
      if (shown) {
        setPanel(input, lb, 1);
        if (first) highlight(lb, first);
        else { clearActive(lb); input.setAttribute('aria-activedescendant', ''); }
      } else setPanel(input, lb, 2);
      return announce(lb);
    }
    setPanel(input, lb, lb.querySelector('[role="option"]:not([hidden])') ? 1 : input.value.trim() ? 2 : 0);
    autoHi(input, lb);
  }

  // sameOriginDest for the pre-boot pick path: a javascript: or data:
  // URL resolves to the opaque "null" origin and is refused.
  function sameOriginDest(u) {
    try { return new URL(u, location.href).origin === location.origin; }
    catch { return false; }
  }

  // A picker's hidden value input, or null for a search combobox.
  const pickValueOf = input => input.closest('[data-hui-combobox-pick]')?.querySelector('[data-hui-combobox-value]');

  // The label a picker last committed: what the input showed when the
  // page drew it, then each pick. Typing that is not a pick goes back
  // to it on blur; clearing the input clears the value.
  const committed = new WeakMap();

  function setPicked(input, hidden, value, label) {
    committed.set(input, label);
    input.value = label;
    if (hidden.value === value) return;
    hidden.value = value;
    // The host form hears the edit (its leave guard, its watchers).
    hidden.dispatchEvent(new Event('input', { bubbles: true }));
    hidden.dispatchEvent(new Event('change', { bubbles: true }));
  }

  function pickOption(input, lb, opt, nav) {
    const hidden = pickValueOf(input), text = opt.textContent.trim();
    setPanel(input, lb, 0);
    if (hidden) return setPicked(input, hidden, opt.dataset.value || '', opt.dataset.label || text);
    input.value = opt.dataset.value || text;
    input.dispatchEvent(new Event('change', { bubbles: true }));
    if (nav) return;
    // A picked option's destination rides data-cui-push-state (or the
    // anchor's own href): a same-origin pick navigates through the SPA
    // navigator, closing any enclosing widget first so the navigation
    // is not behind a backdrop. A dirty leave-guarded form is asked
    // first, as a link click asks it.
    const dest = opt.getAttribute('data-cui-push-state') || (opt.tagName === 'A' && opt.getAttribute('href'));
    if (dest && (NS._originOK?.(dest) ?? sameOriginDest(dest))) {
      const w = opt.closest('[data-cui-widget]'), go = () => {
        if (w) try { NS.closeWidget?.(w.getAttribute('data-cui-widget')); } catch {}
        NS.navigate ? NS.navigate(dest) : (location.href = dest);
      };
      if (NS._leaveGuard?.ok(document, go) ?? true) go();
    }
  }

  const options = lb => [...lb.querySelectorAll('[role="option"]:not([aria-disabled="true"]):not([hidden])')];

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
  doc.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229) return;
    const input = eventInput(e);
    if (!input || input.hasAttribute('data-hui-combobox-inline')) return;
    const lb = lbOf(input);
    if (!showing(lb)) return;
    e.preventDefault();
    e.stopPropagation();
    setPanel(input, lb, 0);
  }, true);

  doc.addEventListener('keydown', (e) => {
    const input = eventInput(e);
    if (!input || e.isComposing || e.keyCode === 229 || NS._modKey?.(e)) return;
    const lb = lbOf(input);
    if (!lb) return;
    const opts = options(lb), activeIdx = opts.findIndex((o) => o.id === input.getAttribute('aria-activedescendant')), isOpen = !lb.hidden;

    switch (e.key) {
      case 'ArrowDown':
      case 'ArrowUp': {
        if (!opts.length) return;
        e.preventDefault();
        const down = e.key === 'ArrowDown';
        const idx = !isOpen || activeIdx < 0 ? (down ? 0 : -1) : activeIdx + (down ? 1 : -1);
        setPanel(input, lb, 1);
        highlight(lb, opts[(idx + opts.length) % opts.length]);
        return;
      }
      case 'Home':
      case 'End':
        if (!isOpen || !opts.length) return;
        e.preventDefault();
        highlight(lb, e.key === 'Home' ? opts[0] : opts[opts.length - 1]);
        return;
      case 'Enter':
        if (e.defaultPrevented) return;
        e.preventDefault();
        if (isOpen && activeIdx >= 0) pickOption(input, lb, opts[activeIdx]);
        return;
      case 'Escape':
        // An open list was closed by the capture listener above.
        if (input.value) {
          e.preventDefault();
          input.value = '';
          input.dispatchEvent(new Event('input', { bubbles: true }));
          setPanel(input, lb, 0);
        }
        return;
      case 'Tab':
        setPanel(input, lb, 0);
        return;
    }
  });

  doc.addEventListener('mousedown', (e) => {
    if (closest(e.target, '[role="option"]')?.closest(LIST) || closest(e.target, EMPTY)) e.preventDefault();
  });

  // Click-to-pick, delegated so island-swapped options are covered.
  doc.addEventListener('click', (e) => {
    if (e.button !== 0 || NS._modKey?.(e) || e.shiftKey) return;
    const opt = closest(e.target, '[role="option"]');
    if (!opt || opt.getAttribute('aria-disabled') === 'true') return;
    const lb = opt.closest(LIST);
    const input = lb && inputOf(lb);
    if (!input) return;
    pickOption(input, lb, opt, e._cuiNav || (e.defaultPrevented && !e._cuiSig));
    e.preventDefault();
  });

  // Focus auto-open: a refocused input whose listbox already holds
  // options reopens so the reader can continue.
  doc.addEventListener('focusin', (e) => {
    const input = eventInput(e);
    if (!input) return;
    // A picker selects its label on focus: typing searches afresh
    // rather than appending to the picked name.
    dismissed.delete(input);
    if (pickValueOf(input)) input.select();
    const lb = lbOf(input);
    if (!lb) return;
    if (lb.hasAttribute('data-hui-combobox-static')) syncPanel(input, lb);
    else openFocus(input, lb, 1);
  });

  // A picker's input leaving focus keeps the value it shows: typed
  // text that was never picked goes back to the committed label, and
  // an emptied input clears the value.
  doc.addEventListener('focusout', (e) => {
    const input = eventInput(e);
    const hidden = input && pickValueOf(input);
    if (!hidden) return;
    if (!input.value.trim()) setPicked(input, hidden, '', '');
    else input.value = committed.get(input) ?? input.defaultValue;
  });

  // Outside-click closes any open combobox. Three clicks are not outside
  // clicks on a list: one that began before the list opened (or in the
  // same coarsened millisecond), one on a trigger of the widget holding
  // it, and, for an inline list such as a command palette's, one
  // anywhere in that widget. A reader's click runs microtasks
  // between listeners, so a palette reopened from cached chrome mounts,
  // focuses its input and opens its list before this listener hears the
  // same click; and the palette's shortcut clicks its trigger while the
  // palette is open.
  doc.addEventListener('click', (e) => {
    const opener = closest(e.target, '[data-cui-open]')?.getAttribute('data-cui-open');
    for (const input of doc.querySelectorAll(INPUT)) {
      const lb = lbOf(input);
      const w = input.closest('[data-cui-widget]');
      if (!showing(lb) || openedAt.get(input) >= e.timeStamp || w && (opener && w.getAttribute('data-cui-widget') === opener || input.hasAttribute('data-hui-combobox-inline') && w.contains(e.target))) continue;
      if (!input.contains(e.target) && !lb.contains(e.target) && !partOf(lb, EMPTY)?.contains(e.target)) setPanel(input, lb, 0);
    }
  });

  // The island dialect's loading word: the input event fired the RPC
  // (the kernel owns the debounce and the swap); the status region
  // says the word until the swap lands and the arrival pass announces
  // the count. The word rides the loader carrier's hook.
  doc.addEventListener('input', (e) => {
    const input = eventInput(e);
    if (!input) return;
    dismissed.delete(input);
    const loader = input.closest('[data-hui-combobox-loader]');
    if (loader) {
      const lb = lbOf(input), ms = parseInt(loader.dataset.cuiRpcDebounceMs, 10) || 0;
      stale.add(input);
      clearTimeout(wait.get(input));
      if (ms > 0) wait.set(input, setTimeout(() => wait.delete(input), ms));
      else wait.delete(input);
      if (lb) clearActive(lb);
      input.setAttribute('aria-activedescendant', '');
      const status = partOf(loader, STATUS);
      if (status) status.textContent = loader.dataset.huiComboboxLoading || '';
      return;
    }
    // Static options filter in place.
    const lb = lbOf(input);
    if (lb?.hasAttribute('data-hui-combobox-static')) syncPanel(input, lb, 1);
  });

  // Signal callbacks run before the HTML write. Read the finished DOM in
  // a microtask, including empty-to-empty writes with no child mutation.
  const watched = new WeakSet();
  function watchIsland(lb) {
    const name = lb.dataset.cuiSignal, store = NS._signals;
    if (!store || !name || name === '__proto__' || name === 'constructor' || name === 'prototype') return;
    const slot = Object.hasOwn(store, name) ? store[name] : (store[name] = { listeners: [] });
    if (watched.has(slot)) return;
    watched.add(slot);
    slot.listeners.push(value => {
      if (typeof value === 'string') queueMicrotask(() => {
        for (const list of doc.querySelectorAll(LIST + '[data-cui-signal="' + CSS.escape(name) + '"]')) {
          const input = inputOf(list);
          if (!input) continue;
          if (!wait.has(input)) stale.delete(input);
          if (dismissed.has(input)) continue;
          input.setAttribute('aria-activedescendant', '');
          announce(list);
          if (!list.hasAttribute('data-search') && doc.activeElement === input) {
            list.scrollTop = 0;
            syncPanel(input, list);
          }
        }
      });
    });
  }

  // The arrival pass: announce the static list's count, and watch each
  // island listbox for its swaps. A static list whose input already has
  // focus opens: a widget that focuses its input on open (the command
  // palette) does so before this module binds, so the focusin that
  // would open the list never reaches it. Replay input if the user
  // already typed while the module was loading.
  function scan(root) {
    const list = root.matches?.(LIST) ? [root] : root.querySelectorAll(LIST);
    for (const lb of list) {
      const input = inputOf(lb), first = !watched.has(lb);
      watched.add(lb);
      if (lb.hasAttribute('data-hui-combobox-static')) {
        if (input && !dismissed.has(input) && doc.activeElement === input) syncPanel(input, lb, first && input.value.trim());
        announce(lb);
        continue;
      }
      watchIsland(lb);
      if (options(lb).length) announce(lb);
      if (input && !dismissed.has(input) && doc.activeElement === input) openFocus(input, lb, first);
    }
  }

  scan(doc);
  NS._moduleScanners ||= {};
  NS._moduleScanners[NAME] = scan;
})();
