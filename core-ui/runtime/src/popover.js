// GoFastr runtime module, Popover anchoring
// Attributes: data-cui-popover-anchor, data-cui-prefetch, data-cui-open.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  /**
   * @param {string} name     Widget name
   * @param {Element} trigger Element that fired the open (data-cui-open)
   * @param {string} preferred One of "top", "bottom", "left", "right",
   *                           or "auto" (= bottom-first, then top,
   *                           right, left).
   */
  NS._anchorPopover = async function (name, trigger, preferred) {
    const widget = NS._widgets
      && Object.prototype.hasOwnProperty.call(NS._widgets, name)
      && NS._widgets[name];
    if (!widget || !widget.root) return;
    const root = widget.root;
    const pref = (preferred || 'auto').toLowerCase();

    // Measure only after the widget's own stylesheet has applied.
    // mountWidget appends <link data-cui-style> and does NOT await
    const link = document.querySelector('link[data-cui-style="' + CSS.escape(name) + '"]');
    if (link && !link.sheet) {
      await new Promise((resolve) => {
        let done = false;
        const settle = () => { if (!done) { done = true; resolve(); } };
        link.addEventListener('load', settle, { once: true });
        link.addEventListener('error', settle, { once: true });
        const t0 = performance.now();
        const poll = () => { if (done) return; if (link.sheet || performance.now() - t0 > 2000) settle(); else setTimeout(poll, 50); };
        poll();
      });
      // Closed while we waited (Escape, closeWidget, a navigation):
      // the widget is gone from the registry, so there is nothing to
      if (!Object.prototype.hasOwnProperty.call(NS._widgets, name)
        || NS._widgets[name] !== widget || !root.isConnected) return;
    }


    // A trigger in an auto popover that closed while this one loaded
    // takes it along: in the closing transition it still has a size, so
    const auto = ':is([popover=""],[popover=auto])';
    const held = root.showPopover && trigger.closest(auto);
    const hs = held && !held.matches(':popover-open') && getComputedStyle(held);
    if (hs && hs.position === 'fixed' && hs.display !== 'contents') {
      NS.closeWidget(name);
      return;
    }

    // If we were already anchored to a different trigger (popover
    // re-opened from a sibling), clear the previous trigger's
    const prevTrigger = widget.anchorTrigger;
    if (prevTrigger && prevTrigger !== trigger) {
      prevTrigger.classList.remove('is-popover-trigger-active');
      prevTrigger.removeAttribute('data-cui-popover-trigger');
    }
    if (widget.anchorResize) {
      window.removeEventListener('resize', widget.anchorResize);
      widget.anchorResize = null;
    }
    if (widget.anchorScroll) {
      window.removeEventListener('scroll', widget.anchorScroll, { capture: true });
      widget.anchorScroll = null;
    }
    widget.anchorSeen?.disconnect();
    widget.anchorSize?.disconnect();
    // Mark trigger as the currently-active source.
    trigger.classList.add('is-popover-trigger-active');
    trigger.setAttribute('data-cui-popover-trigger', name);
    widget.anchorTrigger = trigger;
    // A trigger inside an open auto popover (the phone sheet) holds the
    // popover inside it, so a click in the popover is a click in the
    if (!root.hasAttribute('tabindex')) root.tabIndex = -1;
    if (root.showPopover) {
      const near = trigger.closest('dialog:modal,' + auto + ':popover-open');
      if (near?.matches(auto)) { if (root.parentNode !== near) near.append(root); root.__cuiMoved = true; }
      else if (!near && root.parentElement?.closest(auto)) { NS.doc.appendBody(root); root.__cuiMoved = false; }
    }

    const place = () => {
      if (!Object.prototype.hasOwnProperty.call(NS._widgets, name)
        || NS._widgets[name] !== widget || widget.anchorTrigger !== trigger) return false;
      const gap = 10; // gap >= arrow size so the pointer fits cleanly
      const margin = 8;
      const tr = trigger.getBoundingClientRect();
      if (!trigger.isConnected || (!tr.width && !tr.height && !tr.x && !tr.y)) {
        NS.closeWidget(name);
        return false;
      }
      // The popover renders in the top layer, above dialogs, menus and
      // toasts already open; a root a move took out of it (a swap's
      if (root.showPopover && !root.matches(':popover-open')) NS._raise(root);
      // Set the anchored marker BEFORE measuring so the chrome's
      // border + shadow + max-inline-size are reflected in the
      if (!root.hasAttribute('data-cui-popover-side')) {
        root.setAttribute('data-cui-popover-side', 'bottom');
      }
      // Reset overrides so we measure the widget at its natural size.
      root.style.left = '';
      root.style.top = '';
      root.style.right = '';
      root.style.bottom = '';
      const wr = root.getBoundingClientRect();
      const vw = window.innerWidth;
      const vh = window.innerHeight;
      const order = (pref === 'auto')
        ? ['bottom', 'top', 'right', 'left']
        : [pref, 'bottom', 'top', 'right', 'left'].filter((s, i, a) => a.indexOf(s) === i);
      // Above or below, the popover lines up with the trigger's start
      // edge: its left, or its right on a right-to-left page.
      const startX = getComputedStyle(trigger).direction === 'rtl' ? tr.right - wr.width : tr.left;
      let x = startX;
      let y = tr.bottom + gap;
      let chosen = order[0];
      for (const side of order) {
        if (side === 'bottom') {
          x = startX;
          y = tr.bottom + gap;
          if (y + wr.height <= vh - margin) { chosen = 'bottom'; break; }
        } else if (side === 'top') {
          x = startX;
          y = tr.top - gap - wr.height;
          if (y >= margin) { chosen = 'top'; break; }
        } else if (side === 'right') {
          x = tr.right + gap;
          y = tr.top;
          if (x + wr.width <= vw - margin) { chosen = 'right'; break; }
        } else if (side === 'left') {
          x = tr.left - gap - wr.width;
          y = tr.top;
          if (x >= margin) { chosen = 'left'; break; }
        }
        chosen = side;
      }
      // Clamp into the viewport.
      x = Math.max(margin, Math.min(x, vw - wr.width - margin));
      y = Math.max(margin, Math.min(y, vh - wr.height - margin));
      root.style.position = 'fixed';
      root.style.left = x + 'px';
      root.style.top = y + 'px';
      root.style.right = 'auto';
      root.style.bottom = 'auto';
      root.setAttribute('data-cui-popover-side', chosen);
      // Arrow offset, distance from popover's anchored edge to the
      // center of the trigger, so the arrow always sits below the
      if (chosen === 'top' || chosen === 'bottom') {
        const arrowX = (tr.left + tr.width / 2) - x;
        root.style.setProperty('--ui-popover-arrow-x', Math.max(12, Math.min(arrowX, wr.width - 12)) + 'px');
      } else {
        const arrowY = (tr.top + tr.height / 2) - y;
        root.style.setProperty('--ui-popover-arrow-y', Math.max(12, Math.min(arrowY, wr.height - 12)) + 'px');
      }
    };
    if (place() === false) return;
    root.style.visibility = ''; // mountWidget hid it until here
    // Reposition on viewport resize AND on scroll, the popover is
    // position:fixed, so without these the trigger moves under the
    let rafPending = false;
    const schedulePlace = widget.anchorPlace = () => {
      if (rafPending) return;
      rafPending = true;
      requestAnimationFrame(() => {
        rafPending = false;
        place();
      });
    };
    const onResize = schedulePlace;
    const onScroll = schedulePlace;
    window.addEventListener('resize', onResize);
    window.addEventListener('scroll', onScroll, { passive: true, capture: true });
    widget.anchorResize = onResize;
    widget.anchorScroll = onScroll;
    // The popover goes with where its trigger is on screen: hidden while
    // the trigger is scrolled out of view or clipped by a box that
    let seen = true;
    const show = widget.anchorShow = (keep) => { root.style.visibility = seen || keep ? '' : 'hidden'; };
    // In view means some of the trigger shows: the browser also counts a
    // trigger touching the view, or straddling a box with no height, with
    widget.anchorSeen = new IntersectionObserver((es) => {
      seen = es[es.length - 1].intersectionRatio > 0;
      show(root.contains(document.activeElement));
      schedulePlace();
    }, { threshold: [0, 1e-6] });
    widget.anchorSeen.observe(trigger);
    // A trigger removed while already out of view changes nothing the
    // observer above reports; its size drops to nothing, and place()
    (widget.anchorSize = new ResizeObserver(schedulePlace)).observe(trigger, { box: 'border-box' });
  };

  // Dismissal (Escape or an outside click) returns focus to the
  // anchored trigger when focus sat inside the closing widget, fell
  document.addEventListener('fui:widget-close', (e) => {
    const closedName = (e.detail || {}).name;
    // Own-property read: fui:widget-close is a DOM CustomEvent, so
    // e.detail is page-script data and a name like "constructor" would
    const st = NS._widgets
      && Object.prototype.hasOwnProperty.call(NS._widgets, closedName)
        ? NS._widgets[closedName]
        : undefined;
    const at = st && st.anchorTrigger;
    if (!at) return;
    const w = st.root;
    const ae = document.activeElement;
    const back = ae === document.body || (w && w.contains && w.contains(ae)) ||
        (ae && ae !== at && ae.getAttribute('tabindex') === '-1');
    // Out of the top layer before teardown, so a hydrated root that is
    // only re-hidden opens as a fresh popover next time.
    if (w && w.removeAttribute) w.removeAttribute('popover');
    st.anchorSeen?.disconnect();
    st.anchorSize?.disconnect();
    if (w && w.style) w.style.visibility = '';
    if (w && w.__cuiMoved) { w.__cuiMoved = false; NS.doc.appendBody(w); }
    if (back) {
      try { at.focus({ preventScroll: true }); } catch (_) {}
    }
  });

  // A move takes an open popover out of the top layer, and a popover
  // left out of it is not drawn: a swap's re-attach (fui:widget-open,
  const raiseMoved = () => {
    for (const n in NS._widgets || {}) {
      const st = NS._widgets[n];
      const r = st && st.root;
      if (st?.anchorPlace && r && r.isConnected && r.hasAttribute('popover') && !r.matches(':popover-open')) st.anchorPlace();
    }
  };
  document.addEventListener('fui:widget-open', (e) => { if ((e.detail || {}).reinserted) raiseMoved(); });
  document.addEventListener('fui:widget-close', () => queueMicrotask(raiseMoved));

  // An anchored popover goes with what anchored it: it closes with the
  // auto popover that holds it, and after a navigation that took its
  const closeIf = (gone) => {
    for (const n in NS._widgets || {}) {
      const st = NS._widgets[n];
      if (st?.anchorTrigger && gone(st)) NS.closeWidget(n);
    }
  };
  document.addEventListener('toggle', (e) => {
    if (e.newState === 'closed') closeIf((st) => st.root !== e.target && e.target.contains?.(st.root));
  }, true);
  // A trigger the page brought back from the screen cache, marked while
  // its popover was open, is not that popover's anchor now: its marks go.
  window.addEventListener('gofastr:navigate', () => {
    closeIf((st) => !st.anchorTrigger.isConnected);
    const at = Object.values(NS._widgets || {}).map((st) => st?.anchorTrigger);
    for (const t of document.querySelectorAll('[data-cui-popover-trigger]')) {
      if (!at.includes(t)) { t.classList.remove('is-popover-trigger-active'); t.removeAttribute('data-cui-popover-trigger'); }
    }
  });

  // Focus leaving a popover whose trigger is out of view hides it, read
  // once focus has settled: a window switch keeps focus where it was.
  document.addEventListener('focusout', () => setTimeout(() => {
    for (const n in NS._widgets || {}) {
      const st = NS._widgets[n];
      st?.anchorShow?.(st.root.contains(document.activeElement));
    }
  }));

  // A root the sheet borrowed belongs on <body>, not the page: the
  // screen cache (envelope.js captureHTML) drops its copy, or a Back
  NS._uncache = (el, c) => {
    const w = '[data-cui-widget]', live = el.querySelectorAll(w);
    c.querySelectorAll(w).forEach((n, i) => live[i].__cuiMoved && n.remove());
  };

  (NS.loadedModules ||= {}).popover = true;
})();
