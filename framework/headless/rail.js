// headless-rail: the behaviour module for this package's rails and
// tables of contents — the one IntersectionObserver that marks the
// anchor whose target is currently in view. Loaded by the kernel on
// one of its markers, at boot, on insertion, or after a client
// navigation, which hands every inserted subtree and the
// post-navigation document to scan() below.
//
// The active state is aria-current and a class on the link, never a
// style: the stylesheet owns what active looks like, the module owns
// which link is active, and a reader without script keeps every link
// working with nothing marked. A malformed or unmatched selector is a
// safe no-op — the observer simply never arms — because the primitive
// refused the values that could not even reach the browser and the
// browser owns everything past that.
//
// headless-toc declares Requires("headless-rail") and arms its navs
// through the exported NS._huiRailWatch, so there is one observer
// implementation, not two drifting implementations of the same
// scroll-spy.
(function () {
  'use strict';
  const NAME = 'headless-rail';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  // One observer per nav element. WeakMap keys by the element, so a
  // nav removed from the document takes its observer with it when the
  // tree is collected, and a nav handed to scan() twice is armed once.
  const observers = new WeakMap();

  // What covers the top can change with the width: a phone sheet's bar
  // publishes its offset below a breakpoint only. Each armed nav leaves
  // a re-measure here, and one window listener runs them on a resize.
  // A nav that left the document is dropped, and its observer
  // disconnected, at the next resize or scan, so the module never holds
  // a page the reader has navigated away from.
  const remeasure = new Map();
  // A scroll that jumps past every target (End, a link below them)
  // crosses no band edge the observer reports, so each armed nav also
  // leaves its pick here and a settled scroll runs them.
  const repick = new Map();
  // Every nav asked to arm, with the selector pair it was asked with
  // (headless-toc passes its own), and for an armed one a check that
  // its region, targets and links are all still in the document. An
  // island swap can replace the observed region, or the nav's links,
  // while the nav itself stays: the observer then watches detached
  // nodes, which read as zero boxes, and the last link stays marked.
  // The next arrival re-resolves such a nav, and arms one whose region
  // was not there yet.
  const specs = new Map();
  const fresh = new Map();
  function drop(nav) {
    const o = observers.get(nav);
    if (o) o.disconnect();
    observers.delete(nav); // re-inserted later, it arms again
    remeasure.delete(nav);
    repick.delete(nav);
    fresh.delete(nav);
  }
  function prune() {
    for (const nav of specs.keys()) {
      if (nav.isConnected) continue;
      drop(nav);
      specs.delete(nav);
    }
  }
  function recheck() {
    for (const [nav, spec] of specs) {
      if (observers.has(nav)) {
        const ok = fresh.get(nav);
        if (!ok || ok()) continue;
        drop(nav);
      }
      watch(nav, spec[0], spec[1]);
    }
  }
  let resizePending = false;
  addEventListener('resize', () => {
    if (resizePending) return;
    resizePending = true;
    requestAnimationFrame(() => {
      resizePending = false;
      prune();
      for (const f of remeasure.values()) f();
    });
  });
  const settled = () => { for (const f of repick.values()) f(); };
  if ('onscrollend' in window) {
    addEventListener('scrollend', settled, { passive: true });
  } else {
    let scrollTimer = 0;
    addEventListener('scroll', () => {
      clearTimeout(scrollTimer);
      scrollTimer = setTimeout(settled, 120);
    }, { passive: true });
  }

  // Whether the browser draws a target. checkVisibility() where it
  // exists; Safari before 17.4 lacks it, and there a closed details'
  // content keeps its boxes, so the fallback rules that out too.
  const drawn = t => t.checkVisibility ? t.checkVisibility()
    : t.getClientRects().length > 0 && !t.closest('details:not([open])>:not(summary)');
  function within(root, sel) {
    const out = [];
    if (root.matches && root.matches(sel)) out.push(root);
    if (root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }

  // Tiny CSS.escape: an id may start with a digit or carry punctuation,
  // and '#' + id must parse as a selector. Modern browsers ship
  // CSS.escape; the fallback covers instrumented environments.
  function cssEscape(s) {
    if (window.CSS && CSS.escape) return CSS.escape(s);
    let out = '';
    if (s.length > 0 && s.charCodeAt(0) >= 48 && s.charCodeAt(0) <= 57) {
      out = '\\3' + s.charAt(0) + ' ';
      s = s.slice(1);
    }
    return out + s.replace(/([!"#$%&'()*+,./:;<=>?@[\]^`{|}~])/g, '\\$1');
  }

  // stickyTop resolves what covers the top of the view where the nav
  // sits: the sticky header (--ui-sticky-top) and a phone sheet's bar
  // pinned under it (--ui-sheet-bar-offset). The values can be any
  // length expression (a toolbar's workspace adds its row with calc),
  // so the browser resolves them on a probe rather than this file
  // parsing them.
  function stickyTop(el) {
    const cs = getComputedStyle(el);
    if (!cs.getPropertyValue('--ui-sticky-top').trim() && !cs.getPropertyValue('--ui-sheet-bar-offset').trim()) return 0;
    const probe = document.createElement('div');
    probe.style.position = 'absolute';
    probe.style.visibility = 'hidden';
    probe.style.blockSize = '0';
    probe.style.inlineSize = 'calc(var(--ui-sticky-top, 0px) + var(--ui-sheet-bar-offset, 0px))';
    el.appendChild(probe);
    const px = parseFloat(getComputedStyle(probe).inlineSize) || 0;
    probe.remove();
    return Math.max(0, Math.round(px));
  }

  // watch arms one nav: resolve the anchors it lists, map each to the
  // element its fragment names inside the observed region, and mark
  // the anchor whose target holds the top of the view. Exported for
  // headless-toc, which passes its own selector pair.
  function watch(nav, observeSel, targetSel) {
    prune();
    if (!nav || observers.has(nav)) return;
    if (!observeSel) return; // a static rail: links only
    specs.set(nav, [observeSel, targetSel]);
    let root = null;
    try { root = document.querySelector(observeSel); } catch (_) { return; }
    if (!root) return;
    targetSel = targetSel || 'h2[id], h3[id], h4[id]';

    const anchors = nav.querySelectorAll('a[href^="#"]');
    if (anchors.length === 0) return;
    const anchorByID = {};
    const targets = [];
    const linked = [];
    for (const a of anchors) {
      let id = a.getAttribute('href').slice(1);
      try { id = decodeURIComponent(id); } catch (_) { /* Keep a literal fragment. */ }
      if (!id || id === '__proto__' || id === 'constructor' || id === 'prototype') continue;
      let t = null;
      try { t = root.querySelector('#' + cssEscape(id)); } catch (_) { t = null; }
      if (!t) continue;
      anchorByID[id] = a;
      linked.push(a);
      targets.push(t);
    }
    if (targets.length === 0) return;
    if (targetSel) {
      let extra = [];
      try { extra = Array.from(root.querySelectorAll(targetSel)); } catch (_) { extra = []; }
      for (const t of extra) {
        if (!t.id || !anchorByID[t.id]) continue;
        if (targets.indexOf(t) === -1) targets.push(t);
      }
    }

    const clearActive = () => {
      for (const a of nav.querySelectorAll('a[aria-current], a.is-active')) {
        a.classList.remove('is-active');
        a.removeAttribute('aria-current');
      }
    };
    const markActive = (id) => {
      const a = Object.prototype.hasOwnProperty.call(anchorByID, id) ? anchorByID[id] : undefined;
      if (a && a.classList.contains('is-active') && a.getAttribute('aria-current') === 'true' &&
          nav.querySelectorAll('a.is-active, a[aria-current]').length === 1) return;
      clearActive();
      if (a) {
        a.classList.add('is-active');
        a.setAttribute('aria-current', 'true');
      }
    };

    // The view starts under a sticky header: a section scrolled behind
    // it is not in view. The band is that top edge down to 30% of the
    // viewport, and the active anchor is the first target in it, in
    // document order. The observer only says when to look: a target
    // that moves from overlapping the band to touching its edge reports
    // no change, so the pick reads each target's live box instead of
    // remembering what the callbacks reported. In view means a whole
    // pixel in the band: scroll positions round to pixels, so the
    // section above one scrolled to the top can keep a sliver. With
    // nothing in the band, the last target scrolled above it is the
    // one being read past (the page's tail after the last section);
    // above every target, the mark stays. It says whether it marked.
    let bandTop = stickyTop(nav);
    const pick = () => {
      const bandBottom = innerHeight * 0.3;
      let passed = null;
      for (const t of targets) {
        if (!drawn(t)) continue;
        const r = t.getBoundingClientRect();
        if (r.bottom - bandTop >= 1 && bandBottom - r.top >= 1) { markActive(t.id); return true; }
        if (r.bottom - bandTop < 1) passed = t;
      }
      if (passed) markActive(passed.id);
      return !!passed;
    };

    // Document order, so the bootstrap below picks the DOM-topmost
    // section, not whatever the nav happened to list first.
    targets.sort((a, b) => {
      const pos = a.compareDocumentPosition(b);
      if (pos & 4) return -1;
      if (pos & 2) return 1;
      return 0;
    });
    let observer = null;
    const arm = () => {
      if (observer) observer.disconnect();
      observer = new IntersectionObserver(pick, { rootMargin: '-' + bandTop + 'px 0px -70% 0px', threshold: 0 });
      for (const t of targets) observer.observe(t);
      observers.set(nav, observer);
    };
    arm();
    fresh.set(nav, () => root.isConnected &&
      targets.every((t) => t.isConnected) && linked.every((a) => a.isConnected));

    // A resize that moves the covered edge re-arms the observer on the
    // new band.
    repick.set(nav, pick);
    remeasure.set(nav, () => {
      const top = stickyTop(nav);
      if (top === bandTop) return;
      bandTop = top;
      arm();
    });

    // Bootstrap an initial active anchor synchronously using the same
    // pick() band rule the observer uses, falling back to the first drawn
    // target when every section starts below the top band. Running pick()
    // immediately avoids the visible jump where a delayed midline guess
    // marked one heading and IntersectionObserver then jumped to another.
    // A view above every section reads the first one: a mark already
    // there (a restore made for another offset) is replaced, so a deep
    // heading never stays lit at the top of the page.
    if (!pick()) {
      const first = targets.find(drawn);
      if (first) markActive(first.id);
    }
  }
  NS._huiRailWatch = watch;

  function scan(root) {
    prune();
    recheck();
    const scope = root && root.querySelectorAll ? root : document;
    for (const nav of within(scope, '[data-hui-rail]')) {
      watch(
        nav,
        nav.getAttribute('data-hui-rail-observe'),
        nav.getAttribute('data-hui-rail-target')
      );
    }
  }

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
