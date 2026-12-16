// headless-disclosure: the behaviour module for this package's
// disclosures — native <details> elements carrying the
// data-hui-disclosure hook. The open state is the browser's; what the
// module owns is what the platform leaves missing:
//
//   - the aria-expanded mirror on the controller (a native <summary>
//     reports as a button with no expanded state),
//   - Escape closing the deepest open disclosure that contains focus,
//     one level per press, with focus returned to that disclosure's
//     controller (native <details> only handles Escape while the
//     summary itself has focus); a key something inside already
//     answered is not answered again, and with focus in none of them
//     only the open popups close,
//   - a followed link closing the popup it sits in (a menu, a dismiss
//     or trap disclosure), never a reading section,
//   - the close-on-navigation for disclosures that did not ask to
//     persist, and the restore-from-store for the ones that did,
//   - light dismiss for the popups that ask for it
//     (data-hui-disclosure-dismiss, every menu among them): a press
//     outside an open one closes it,
//   - the optional trap posture: Tab containment over the kernel's
//     shared focus selector (the widget runtime's own technique — see
//     widgetfocus.js), armed while the disclosure is open and released
//     on close, on detach, and when the disclosure stops being drawn
//     (its sheet hides the phone menu past a breakpoint), which also
//     closes it.
//
// A menu disclosure's focus-on-open, lazy inflation and keyboard
// contract live in headless-menu, which declares this module as a
// requirement: the menu IS a disclosure, and this module holds the
// disclosure half.
(function () {
  'use strict';
  const NAME = 'headless-disclosure';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const HOOK = 'details[data-hui-disclosure]';

  // ─── persistence ─────────────────────────────────────────────────
  //
  // The store is the session's: an open section a navigation kept is a
  // this-tab fact. The key is namespaced AND component-encoded at the
  // sink, so a caller key carrying '.' or '[' can neither walk into
  // another component's namespace nor reshape the storage key.
  function persistKey(key) {
    return 'gofastr.disclosure.' + encodeURIComponent(key);
  }
  // A sidebar's current route must remain reachable after its markup
  // arrives or navigation restores saved groups: a group holding the
  // current page's link opens, else it takes the state the session
  // stored. The runtime's boot pass applies the same rule before this
  // module loads, so the rule is the runtime's one copy
  // (NS._restoreDisclosure, core-ui/runtime/frag/kernel.js, in every
  // composition, the embed frame's included) and the two passes never
  // disagree: a group never paints open and then shuts. Loaded with no
  // runtime at all, the module restores nothing rather than throw. A
  // restore is the store's state put back, not a new choice: the flip it
  // makes carries the transient mark, so a later open in the same batch
  // (the active-link sweep opening the current page's group) is the
  // only one the observer weighs.
  const restore = (d, was = d.open) => {
    NS._restoreDisclosure?.(d);
    if (d.open !== was) d._huiTransientOpen = d.open;
  };
  // An open state another module set for its own passing reason (a
  // section menu's filter opening the groups that match) carries the
  // state it set in _huiTransientOpen and is not the reader's choice,
  // so it is not stored.
  function record(d) {
    const key = d.getAttribute('data-hui-disclosure-persist');
    const passing = d._huiTransientOpen;
    delete d._huiTransientOpen;
    if (!key || passing === d.open) return;
    try { sessionStorage.setItem(persistKey(key), d.open ? '1' : '0'); } catch (_) {}
  }

  // ─── the aria mirror ─────────────────────────────────────────────

  // The controller of a disclosure: its <summary>, or — for a menu
  // whose trigger is a caller-owned element — that element, resolved
  // through headless-menu's exported resolver (guarded: that module
  // declares this one as a requirement, but a trigger menu that was
  // never opened cannot be open, so the fallback is unreachable).
  function controllerOf(d) {
    return d.querySelector(':scope > summary') || NS._huiMenuTriggerOf?.(d) || null;
  }

  function mirror(d) {
    controllerOf(d)?.setAttribute('aria-expanded', String(d.open));
  }

  // ─── the trap posture ────────────────────────────────────────────
  //
  // Containment is `inert` first: set inert on every body child that
  // is NOT the trapped disclosure's ancestor chain. inert removes
  // elements from both the focus order AND the accessibility tree, so
  // a screen reader's virtual cursor cannot walk out of the drawer the
  // way a Tab cycle alone would let it. inertNeighbors records exactly
  // what was toggled — "remove inert from everything" would clobber a
  // host's own inert state — and a sibling that was already inert is
  // never touched. The Tab cycle below stays as the fallback for the
  // engines where inert is unavailable.
  const inertNeighbors = new WeakMap();
  const activeTraps = new Set();
  const applyTrap = (d, engage) => {
    if (engage) {
      // Armed once: a second pass would find the siblings already
      // inert, record none of them, and never release them.
      if (activeTraps.has(d)) return;
      let bodyChild = d;
      while (bodyChild.parentElement && bodyChild.parentElement !== document.body) {
        bodyChild = bodyChild.parentElement;
      }
      if (bodyChild.parentElement !== document.body) return; // not in body
      const made = [];
      for (const sib of document.body.children) {
        if (sib === bodyChild) continue;
        if (sib.hasAttribute('inert')) continue; // don't touch existing
        sib.setAttribute('inert', '');
        made.push(sib);
      }
      inertNeighbors.set(d, made);
      activeTraps.add(d);
      if (trapSizes) trapSizes.observe(d);
    } else {
      activeTraps.delete(d);
      if (trapSizes) trapSizes.unobserve(d);
      const made = inertNeighbors.get(d);
      if (!made) return;
      for (const sib of made) sib.removeAttribute('inert');
      inertNeighbors.delete(d);
    }
    syncTrapWatcher();
  };

  // Releasing the trap hangs off the element's open attribute, and the
  // observer below never hears a DETACHED <details>: a navigation that replaces
  // the shell would leave the inert stuck to every other body child,
  // gone from the focus order and the accessibility tree for the life
  // of the tab. Watch for the detach directly, and only while a trap
  // is actually engaged.
  //
  // An open trap that is no longer DRAWN is the same hazard with the
  // element still attached: the site header's phone menu is hidden by
  // its sheet from a breakpoint up, so a reader who opened it and then
  // widened the window (or rotated the tablet) was left with a trap
  // around nothing. Every Tab was swallowed and the rest of the page
  // stayed inert, with no control on screen to close it. Such a trap is
  // closed, the way the reader would have closed it. drawn is a box on
  // screen: display:none (its own or an ancestor's) and
  // content-visibility:hidden give none. The kernel's _rendered is not
  // the test: it also reads an inert ancestor, and a layer opened over
  // the page (an intercept pane) makes the page inert without hiding
  // the menu.
  const drawn = (d) => (d.checkVisibility ? d.checkVisibility() : d.getClientRects().length > 0);
  let trapWatcher = null;
  const releaseStaleTraps = () => {
    for (const d of Array.from(activeTraps)) {
      if (!d.isConnected || !d.open) applyTrap(d, false);
      else if (!drawn(d)) {
        applyTrap(d, false);
        d.removeAttribute('open'); // the observer mirrors and records
      }
    }
  };
  // The box going away (and coming back) is a size change, whatever
  // caused it: a viewport or container breakpoint, a class on an
  // ancestor. Observed per armed trap; a browser without the observer
  // lets go at the next Tab (the handler below asks first).
  const trapSizes = window.ResizeObserver ? new ResizeObserver(releaseStaleTraps) : null;
  const syncTrapWatcher = () => {
    if (activeTraps.size > 0 && !trapWatcher) {
      // childList only: releaseStaleTraps mutates attributes, so an
      // attribute-observing watcher would re-enter itself.
      trapWatcher = new MutationObserver(releaseStaleTraps);
      trapWatcher.observe(document.body, { childList: true, subtree: true });
    } else if (activeTraps.size === 0 && trapWatcher) {
      trapWatcher.disconnect();
      trapWatcher = null;
    }
  };

  // ─── keeping a popup on screen ───────────────────────────────────
  //
  // A light-dismiss popup's panel hangs from one edge of its trigger,
  // chosen at render; only a measure after open knows whether that edge
  // has room. A panel that would cross the viewport's inline edge is
  // shifted back inside it through --hui-panel-shift, which the kit's
  // panel rules read as a translate (the open animation is a
  // transform, so the two never fight). The shift is cleared first, so
  // each open measures where the panel really hangs.
  const GUTTER = 8;
  function keepInView(d) {
    const p = d.querySelector(':scope > :not(summary)');
    if (!p) return;
    p.style.removeProperty('--hui-panel-shift');
    land(d, p);
    if (!d.open) return;
    const r = p.getBoundingClientRect();
    if (clipped(d, r)) {
      float(d, p, r);
      return;
    }
    const w = document.documentElement.clientWidth;
    let dx = 0;
    if (r.right > w - GUTTER) dx = w - GUTTER - r.right;
    if (r.left + dx < GUTTER) dx = GUTTER - r.left;
    if (dx) p.style.setProperty('--hui-panel-shift', Math.round(dx) + 'px');
  }

  // ─── floating out of a clipping box ──────────────────────────────
  //
  // A box that scrolls (a table wider than its column scrolls sideways,
  // and any overflow but visible clips both axes) cuts a panel off at
  // its edge, and opening the panel scrolls the box instead of showing
  // it: a table's last-row menu opened half hidden. A panel that the
  // measure finds past such a box floats instead: position fixed,
  // which takes it out of every ancestor's overflow, hung from the
  // same edge of its trigger, flipped above the trigger when the
  // viewport has no room below, and moved with the trigger while
  // anything scrolls. The written styles are the panel's own inline
  // ones, cleared on close and before every measure.
  const FLOAT_PROPS = ['position', 'top', 'left', 'right', 'bottom', 'visibility'];
  const floating = new Map(); // details -> {end}

  // Whether rect r pokes out of a box that clips el, or with gone, lies
  // wholly outside one (a trigger scrolled out of its box).
  function clipped(from, r, gone) {
    const root = document.documentElement;
    for (let el = from.parentElement; el && el !== document.body && el !== root; el = el.parentElement) {
      const cs = getComputedStyle(el);
      if (cs.overflowX === 'visible' && cs.overflowY === 'visible') continue;
      const b = el.getBoundingClientRect();
      const top = b.top + el.clientTop;
      const left = b.left + el.clientLeft;
      const bottom = top + el.clientHeight;
      const right = left + el.clientWidth;
      // Gone counts only the axes the box clips, and an empty box shows
      // nothing on that axis.
      const y = cs.overflowY !== 'visible', x = cs.overflowX !== 'visible';
      if (gone ? (y && (bottom <= top || r.bottom <= top || r.top >= bottom)) || (x && (right <= left || r.right <= left || r.left >= right))
        : r.top < top - 1 || r.left < left - 1 || r.bottom > bottom + 1 || r.right > right + 1) return true;
    }
    return false;
  }

  function float(d, p, r) {
    const t = (controllerOf(d) || d).getBoundingClientRect();
    // The panel hangs from the trigger edge it was laid out against.
    floating.set(d, { end: Math.abs(r.right - t.right) < Math.abs(r.left - t.left) });
    syncFloatWatch();
    place(d, p);
  }

  function place(d, p) {
    const vw = document.documentElement.clientWidth;
    const vh = document.documentElement.clientHeight;
    const gap = 4;
    // Fixed first: the panel's width depends on its containing block.
    p.style.setProperty('position', 'fixed');
    p.style.setProperty('right', 'auto');
    p.style.setProperty('bottom', 'auto');
    const w = p.offsetWidth;
    const h = p.offsetHeight;
    // And the trigger after: a panel laid out inside the box could give
    // the box a scrollbar, which moved the trigger.
    const c = controllerOf(d) || d;
    const t = c.getBoundingClientRect();
    let top = t.bottom + gap;
    if (top + h > vh - GUTTER && t.top - gap - h >= GUTTER) top = t.top - gap - h;
    let left = floating.get(d).end ? t.right - w : t.left;
    left = Math.max(GUTTER, Math.min(left, vw - GUTTER - w));
    const o = fixedOrigin(p);
    p.style.setProperty('top', (top - o.y) + 'px');
    p.style.setProperty('left', (left - o.x) + 'px');
    // Hidden while the trigger is scrolled out of view or out of a box
    // that clips it, as a tooltip is (twinned); a panel holding focus
    // stays drawn, since hiding it would drop focus to <body>.
    p.style.visibility = (t.bottom <= 0 || t.top >= vh || t.right <= 0 || t.left >= vw || clipped(c, t, 1)) && !p.contains(document.activeElement) ? 'hidden' : '';
  }

  // A transformed, filtered or contained ancestor is a fixed panel's
  // containing block in place of the viewport; the panel's coordinates
  // are then relative to that ancestor's padding box.
  function fixedOrigin(p) {
    const root = document.documentElement;
    for (let el = p.parentElement; el && el !== root; el = el.parentElement) {
      const cs = getComputedStyle(el);
      if (cs.transform !== 'none' || cs.translate !== 'none' || cs.scale !== 'none' ||
          cs.rotate !== 'none' || cs.perspective !== 'none' || cs.filter !== 'none' ||
          (cs.backdropFilter && cs.backdropFilter !== 'none') ||
          /paint|layout|strict|content/.test(cs.contain) ||
          /transform|perspective|filter/.test(cs.willChange)) {
        const b = el.getBoundingClientRect();
        return { x: b.left + el.clientLeft, y: b.top + el.clientTop };
      }
    }
    return { x: 0, y: 0 };
  }

  function land(d, p) {
    if (!floating.delete(d)) return;
    for (const prop of FLOAT_PROPS) p.style.removeProperty(prop);
    syncFloatWatch();
  }

  let floatFrame = 0;
  const follow = () => {
    if (floatFrame) return;
    floatFrame = requestAnimationFrame(() => {
      floatFrame = 0;
      for (const d of Array.from(floating.keys())) {
        const p = d.querySelector(':scope > :not(summary)');
        if (!p) { floating.delete(d); continue; }
        if (!d.isConnected || !d.open) land(d, p);
        else place(d, p);
      }
    });
  };
  // A floating panel that held focus while its trigger was out of view
  // hides once focus has left it.
  document.addEventListener('focusout', () => setTimeout(follow));
  let watching = false;
  const syncFloatWatch = () => {
    if (floating.size > 0 && !watching) {
      window.addEventListener('scroll', follow, { capture: true, passive: true });
      window.addEventListener('resize', follow, { passive: true });
      watching = true;
    } else if (floating.size === 0 && watching) {
      window.removeEventListener('scroll', follow, { capture: true });
      window.removeEventListener('resize', follow);
      watching = false;
    }
  };

  // ─── the top layer ───────────────────────────────────────────────
  //
  // A panel the kit's sheet anchors to its trigger (position-anchor:
  // --hui-disclosure on the [popover] panel, set only where the browser
  // has anchor positioning) opens as a manual popover, so no ancestor's
  // overflow clips it and the browser keeps it beside the trigger and
  // flips it. The sheet is asked with the attribute set, since it
  // anchors only the raised panel. Any other panel keeps the measured
  // shift and float above.
  function lift(d) {
    const p = d.querySelector(':scope > :not(summary)');
    if (!p || !p.showPopover) return;
    if (d.open) {
      p.setAttribute('popover', 'manual');
      if (getComputedStyle(p).positionAnchor === '--hui-disclosure') return NS._raise(p);
    }
    p.removeAttribute('popover');
  }

  // What follows a disclosure's open state: its trap, and its popup
  // panel raised or kept in view.
  function settle(d) {
    if (d.hasAttribute('data-hui-disclosure-trap')) applyTrap(d, d.open);
    if (d.hasAttribute('data-hui-disclosure-dismiss') && !lift(d)) keepInView(d);
  }

  // ─── listeners, installed once ───────────────────────────────────

  // The open attribute is heard in the microtask after it changes. The
  // toggle event comes a task later, and a panel placed only then was
  // drawn in its flow in between, so a click aimed at it there landed
  // where it no longer was. Each disclosure is weighed once per batch:
  // two flips in one task (a restore shut, then a sweep's open) are one
  // net change, and its transient mark covers it.
  new MutationObserver((records) => {
    for (const d of new Set(records.map((r) => r.target))) {
      if (!d.matches(HOOK)) continue;
      mirror(d);
      record(d);
      settle(d);
    }
  }).observe(document.documentElement, { attributeFilter: ['open'], subtree: true });

  document.addEventListener('click', (e) => {
    if (e.defaultPrevented) return;
    // An interactive descendant of the summary (an icon button trigger)
    // swallows the UA's summary activation in some engines; toggle it
    // here and preventDefault so engines that do toggle for nested
    // controls cannot double-toggle. A defaultPrevented earlier
    // listener — the caller wired the element itself — wins.
    const t = e.target;
    if (!t || !t.closest) return;
    const interactive = t.closest('button, a, input, select, textarea, [role="button"]');
    if (!interactive) return;
    const d = interactive.closest('summary')?.closest(HOOK);
    if (!d) return;
    e.preventDefault();
    d.toggleAttribute('open');
  });

  // Escape closes one level: the deepest open disclosure holding focus,
  // focus back on its controller. With focus in no disclosure it closes
  // the open popups (light-dismiss ones, every menu among them), never
  // a reading section: an accordion does not fold because the reader
  // pressed Escape in a field elsewhere. The listener sits on window, so
  // it runs after every document listener, and a key something inside
  // already answered (a combobox closing its listbox, a pane closing,
  // a modal widget) is not answered twice: one Escape, one level.
  window.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
    // An open modal widget's own CloseOnEscape handler runs; one
    // Escape must not close both.
    if (NS._modalStack?.length > 0) return;
    const open = document.querySelectorAll(HOOK + '[open]');
    let deepest = null;
    for (const d of open) {
      if (d.contains(document.activeElement) && (!deepest || deepest.contains(d))) deepest = d;
    }
    if (deepest) {
      e.preventDefault();
      deepest.removeAttribute('open');
      controllerOf(deepest)?.focus({ preventScroll: true });
      return;
    }
    for (const d of open) {
      if (d.hasAttribute('data-hui-disclosure-dismiss')) d.removeAttribute('open');
    }
  });

  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Tab') return;
    // The Tab-cycle fallback: the topmost open trap disclosure keeps
    // focus inside it while no modal widget is above it. The inert
    // containment above is the primary trap; this catches the rest.
    if (NS._modalStack?.length > 0) return;
    // A trap that stopped being drawn lets go (and closes) before this
    // Tab moves: held for it, Tab had no stop to go to and every press
    // was swallowed.
    releaseStaleTraps();
    const traps = document.querySelectorAll(HOOK + '[data-hui-disclosure-trap][open]');
    if (traps.length === 0) return;
    const d = traps[traps.length - 1];
    const sel = NS._focusSel || 'a[href],button:not([disabled]),input:not([disabled]),select:not([disabled]),textarea:not([disabled]),[tabindex]:not([tabindex="-1"])';
    const nodes = Array.from(d.querySelectorAll(sel)).filter(NS._isTabStop);
    if (nodes.length === 0) { e.preventDefault(); return; }
    const first = nodes[0], last = nodes[nodes.length - 1];
    const active = document.activeElement;
    if (!nodes.includes(active)) {
      const next = d.contains(active) && (e.shiftKey
        ? nodes.findLast(el => el.compareDocumentPosition(active) & 4)
        : nodes.find(el => el.compareDocumentPosition(active) & 2));
      e.preventDefault(); (next || (e.shiftKey ? last : first)).focus();
    } else if (e.shiftKey && active === first) {
      e.preventDefault(); last.focus();
    } else if (!e.shiftKey && active === last) {
      e.preventDefault(); first.focus();
    }
  });

  // Light dismiss: a click outside an open popup disclosure closes it.
  // Capture phase, so the popup closes before the click's own target
  // acts (another popup's summary opens after this one closed). A
  // click, not a pointerdown: closing on the press can move the layout
  // under the pointer, and the release then lands on something else.
  // A click on the popup's own controller (a caller-owned menu trigger
  // outside the details) is the controller's to handle.
  //
  // A touch or pen release on plain content dismisses too: iOS Safari
  // sends no click for a tap on content with no click handler of its
  // own (a listener on document does not count), so a tap on the
  // page's text would leave the popup open. A control gets its click,
  // which dismisses: the browser hit-tests that click after the
  // release, so closing on the release would collapse an in-flow
  // panel and move the control out from under the finger. A scroll
  // gesture ends in pointercancel, never pointerup. A negative tabindex
  // is a focus target, not a control: every page's <main> carries one
  // for the skip link. A disabled control sends no click, so its
  // release dismisses too.
  const dismissOutside = (e) => {
    const t = e.target;
    for (const d of document.querySelectorAll(HOOK + '[data-hui-disclosure-dismiss][open]')) {
      if (!d.contains(t) && !controllerOf(d)?.contains(t)) d.removeAttribute('open');
    }
  };
  document.addEventListener('click', dismissOutside, true);
  document.addEventListener('pointerup', (e) => {
    if (e.pointerType && e.pointerType !== 'mouse' && !e.target.closest?.('a,button:enabled,input:enabled,select:enabled,textarea:enabled,label,summary,[tabindex]:not([tabindex^="-"])')) dismissOutside(e);
  }, true);

  // Following a link out of a popup closes the popup: a menu, a
  // light-dismiss dropdown or a trapped drawer is in the way of where
  // the reader is going (a same-page #anchor included), so the link
  // takes it down. A reading section (an accordion, an FAQ, a sidebar
  // group) is page content and stays as the reader left it; the
  // navigation pass below closes it when the page changes. A persistent
  // disclosure keeps its state by contract.
  //
  // What is not a link being followed leaves the popup alone: a click
  // something already handled (a tab, a pager or island anchor whose
  // handler took the click), a modified or middle click, a link that
  // opens elsewhere (target, download), and a data-cui-open link, which
  // opens a widget over this page (the kernel's router skips it too),
  // so the menu stays and the widget returns focus into it. A link the
  // client router takes is cancelled by the router itself, so it closes
  // the popup on the router's gofastr:beforenavigate instead, unless a
  // listener (the leave guard) cancelled that. Both listeners sit on
  // window, after every document listener, so they read whether one of
  // them took the event.
  const CLOSES = HOOK + ':is([data-hui-disclosure-dismiss],[data-hui-disclosure-trap],[data-hui-menu])' +
    ':not([data-hui-disclosure-persist])';
  function closeFor(a) {
    if (!a || a.hasAttribute('data-cui-open') || a.hasAttribute('download')) return;
    if (a.target && String(a.target).toLowerCase() !== '_self') return;
    const d = a.closest(CLOSES);
    if (d) d.removeAttribute('open');
  }
  window.addEventListener('click', (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
    const t = e.target;
    closeFor(t?.closest?.('a[href]'));
  });
  window.addEventListener('gofastr:beforenavigate', (e) => {
    if (e.defaultPrevented) return; // a leave guard or userland kept the page
    const t = e.target;
    closeFor(t?.closest?.('a[href]'));
  });

  // Close the non-persistent disclosures on a client-side navigation —
  // the document they belonged to is going away — and restore the
  // persistent ones from the store. The kernel hands the
  // post-navigation document to scan() below as well; this listener is
  // the belt to that braces for markup that arrives re-parented. A
  // navigation group (a non-popup disclosure inside a <nav>) holding the
  // new page's current link stays open, as the active-link sweep opened
  // it. The pass waits for the microtask after every navigate listener,
  // so the sweep has marked the new page whichever listener registered
  // first. A popup closes whatever it holds.
  window.addEventListener('gofastr:navigate', () => queueMicrotask(() => {
    for (const d of document.querySelectorAll(HOOK)) {
      if (d.hasAttribute('data-hui-disclosure-persist')) restore(d);
      else if (d.open && (d.matches(CLOSES) || !d.matches('nav *') || !d.querySelector('a[data-cui-activelink][aria-current="page"]'))) d.removeAttribute('open');
    }
  }));

  // ─── the arrival pass ────────────────────────────────────────────

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    for (const d of within(scope, HOOK)) {
      restore(d);
      mirror(d);
      // One open on arrival (rendered open, or tapped before this module
      // loaded) changed no attribute this module heard.
      if (d.open) settle(d);
    }
  }

  function within(root, sel) {
    const out = [];
    if (root.matches?.(sel)) out.push(root);
    if (root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
