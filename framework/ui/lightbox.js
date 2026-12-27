// lightbox: the behaviour module framework/ui's Lightbox viewer ships.
// Registered beside the Go that renders the markup it binds
// (registry.RegisterBehavior in lightbox.go), served as the runtime
// module "lightbox", and bound — like every module this package owns —
// to data-cui-* hooks only, never to a class and never to a data-hui-*
// hook (those are the headless anatomy's, for a host writing its own
// viewer module).
//
// Responsibilities (all opt-in via Lightbox config):
//
//   1. On modal open, identify the gallery group (deeplink param
//      `group=<id>`) and remember the ordered sequence of trigger
//      anchors that share data-fui-lightbox-group=<id>. The current
//      index is the position of the trigger that opened the modal.
//
//   2. Prev/Next button click → step the index and re-open the widget
//      with the sibling's deeplink params, so the existing
//      data-cui-open + signal pipeline swaps src/alt/caption.
//
//   3. ArrowLeft / ArrowRight while the modal is open → same (swapped
//      in a right-to-left modal, where Prev sits on the right).
//
//   4. After every open, preload the previous + next image in the
//      sequence so Arrow-key nav feels instant.
//
// The registration loads the widgets runtime and the zoom module first.
// A [data-fui-lightbox] marker loads navigation. Its clicks and keys are
// retained through its own cold-cache fetch by the interaction bridge,
// from the interactions the registration declares.
(function () {
  'use strict';
  const NAME = 'lightbox';
  const NS = window.__gofastr = window.__gofastr || {};
  // The kernel fetches a module once per page, but anything that
  // evaluates this file a second time must bind nothing twice.
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;

  // The loaded flag is set before anything installs, the contract
  // every registered module keeps: a script that failed halfway has
  // its cached promise dropped, so a retry re-executes this file and
  // would install every listener of the first pass a second time.
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;
  const zoom = NS.lightboxZoom;

  // Per-instance open state, keyed by the lightbox's modal element
  // ([data-cui-widget]). The previous single module-scoped `state` plus
  // a first-match findViewer() made two Lightbox widgets on one page
  // cross-talk: Prev/Next on widget B resolved to whichever viewer came
  // first in DOM order (often closed widget A), leaving B's nav dead.
  // Each open lightbox now owns its own entry.
  const states = new WeakMap(); // modal element → state

  function viewerOfModal(modal) {
    return modal && modal.querySelector('[data-fui-lightbox]');
  }

  // The topmost OPEN lightbox modal, last open one in DOM order, which
  // is the topmost paint. Used by keyboard nav, which has no clicked-in
  // element to resolve the active lightbox from.
  function findOpenModal() {
    let open = null;
    document.querySelectorAll('[data-fui-lightbox]').forEach(function (v) {
      const m = modalOf(v);
      if (isOpen(m)) open = m;
    });
    return open;
  }

  function modalOf(viewer) {
    return viewer && viewer.closest('[data-cui-widget]');
  }

  function isOpen(modal) {
    return modal && !modal.hasAttribute('hidden');
  }

  function siblingsFor(group) {
    if (!group) return [];
    return Array.from(document.querySelectorAll(
      '[data-fui-lightbox-group="' + cssEscape(group) + '"]'
    ));
  }

  function cssEscape(s) {
    // Minimal escape, group ids are framework-generated and only
    // contain [a-zA-Z0-9-]; tightening this if user-controlled is a
    // follow-up.
    return s.replace(/[^a-zA-Z0-9_\-]/g, '\\$&');
  }

  function preloadAdjacent(st) {
    if (!st || st.siblings.length < 2) return;
    const n = st.siblings.length;
    const prev = st.siblings[(st.index - 1 + n) % n];
    const next = st.siblings[(st.index + 1) % n];
    [prev, next].forEach(function (a) {
      const src = srcOf(a);
      if (!src) return;
      if (Object.prototype.hasOwnProperty.call(st.preloaded, src) && st.preloaded[src]) return;
      const img = new Image();
      img.src = src;
      st.preloaded[src] = true;
    });
  }

  // data-cui-deeplink pairs are markup-borne input: a malformed percent
  // escape makes decodeURIComponent throw URIError out of step()'s
  // click/keydown handlers and recordOpen's MutationObserver, killing
  // gallery nav. Degrade to '' / skip the pair (the selector-guard
  // family's containment).
  function safeDecode(s) {
    try { return decodeURIComponent(s); } catch (_) { return ''; }
  }


  function srcOf(anchor) {
    // The trigger's data-cui-deeplink has src=…&alt=…&caption=…&group=…
    // Pull the src value directly without round-tripping signals.
    const dl = anchor.getAttribute('data-cui-deeplink') || '';
    for (const pair of dl.split('&')) {
      const eq = pair.indexOf('=');
      if (eq < 0) continue;
      const k = safeDecode(pair.slice(0, eq));
      if (k === 'src') return safeDecode(pair.slice(eq + 1));
    }
    return '';
  }

  function parseDeeplink(s) {
    const out = {};
    if (!s) return out;
    for (const pair of s.split('&')) {
      const eq = pair.indexOf('=');
      if (eq < 0) continue;
      const k = safeDecode(pair.slice(0, eq));
      // Reserved keys never key the parsed map: a deeplink pair named
      // __proto__ re-parents it via the setter and the openWidget params
      // walk then misbehaves. The kernel's isReservedSignalKey skip,
      // spelled inline (demand module).
      if (k === '__proto__' || k === 'constructor' || k === 'prototype') continue;
      out[k] = safeDecode(pair.slice(eq + 1));
    }
    return out;
  }

  function step(modal, delta) {
    const state = states.get(modal);
    if (!state) return;
    const n = state.siblings.length;
    if (n < 2) return;
    let i = state.index + delta;
    if (state.loop || (i >= 0 && i < n)) {
      i = (i + n) % n;
    } else {
      return; // at end, no-loop, silently no-op.
    }
    state.index = i;
    // The modal stays open and its <img> only takes a new src, so the
    // close-time reset never runs: put the zoom and pan back here, or
    // the next picture opens magnified where the last one was left.
    zoom.reset(state.modal);
    // Instead of synthesizing a click on the sibling anchor (which can
    // bubble into the default <a target="_blank"> navigation path on
    // some browsers and is generally indirect), call the runtime's
    // openWidget directly with the parsed deeplink params. openWidget
    // is idempotent on an already-open widget, it just re-fires
    // setSignal for each declared DeepLinkParam, which is exactly
    // what we want: src / alt / caption / group signals update in
    // place, the bound <img src> swaps via the signal pipeline.
    const dl = state.siblings[i].getAttribute('data-cui-deeplink') || '';
    const params = parseDeeplink(dl);
    const ns = window.__gofastr;
    const widgetName = state.modal.getAttribute('data-cui-widget');
    if (ns && typeof ns.openWidget === 'function' && widgetName) {
      ns.openWidget(widgetName, { params: params, pushUrl: false });
    }
    requestAnimationFrame(function () { preloadAdjacent(state); });
  }

  function recordOpen(modal) {
    if (!modal || !isOpen(modal)) { if (modal) states.delete(modal); return; }
    const viewer = viewerOfModal(modal);
    if (!viewer) { states.delete(modal); return; }

    // group signal is mirrored into a hidden element via
    // data-cui-signal="group", but we read directly from the global
    // signal store for resilience.
    const ns = window.__gofastr || {};
    const groupSig = ns._signals && ns._signals.group ? ns._signals.group.value : '';
    const group = String(groupSig || '');
    const siblings = siblingsFor(group);
    if (siblings.length === 0) { states.delete(modal); return; }
    const curSrc = ns._signals && ns._signals.src ? String(ns._signals.src.value || '') : '';
    // Match by deeplink src value to find current index. Falls back
    // to 0 when no match (group out of sync).
    let idx = 0;
    for (let i = 0; i < siblings.length; i++) {
      if (srcOf(siblings[i]) === curSrc) { idx = i; break; }
    }
    const st = {
      modal: modal,
      siblings: siblings,
      index: idx,
      loop: viewer.getAttribute('data-fui-lightbox-nav') === 'true', // arrow nav opt-in implies loop
      preloaded: {},
    };
    states.set(modal, st);
    preloadAdjacent(st);
  }

  // Returns true when target sits on the viewer's image, caption, or toolbar.
  function insideContent(modal, target) {
    if (!target || !target.closest) return false;
    if (target.closest('[data-fui-lightbox-viewport], [data-fui-lightbox-image], figcaption, button, a')) return true;
    const v = viewerOfModal(modal);
    const closeBtn = v && v.querySelector('[data-cui-action="close"]');
    const toolbar = closeBtn && closeBtn.parentElement;
    return !!(toolbar && toolbar !== v && toolbar.contains(target));
  }

  // Watch for modal open / close. The widget runtime toggles `hidden`
  // on the [data-cui-widget] element when the user opens / closes,
  // so a MutationObserver on `hidden` attr is the canonical hook.
  function watch(modal) {
    if (!modal || modal.dataset.cuiLightboxWatched === '1') return;
    modal.dataset.cuiLightboxWatched = '1';
    let downTarget = null;
    modal.addEventListener('pointerdown', function (ev) {
      downTarget = ev.target;
    });
    modal.addEventListener('click', function (ev) {
      if (!isOpen(modal) || ev.target === modal) return;
      if (insideContent(modal, downTarget) || insideContent(modal, ev.target)) return;
      const widgetName = modal.getAttribute('data-cui-widget');
      if (widgetName && typeof NS.closeWidget === 'function') {
        NS.closeWidget(widgetName, true);
      }
    });
    new MutationObserver(function (records) {
      for (const r of records) {
        if (r.attributeName === 'hidden') {
          if (isOpen(modal)) {
            // Defer one tick so deeplink-driven signal updates land
            // before we measure.
            setTimeout(function () { recordOpen(modal); }, 0);
          } else {
            states.delete(modal);
            zoom.reset(modal);
          }
          break;
        }
      }
    }).observe(modal, { attributes: true });
  }

  // within: the scope itself when it matches, then its descendants.
  // The kernel hands an arrival pass the inserted node, and a swap
  // whose root IS the viewer must be wired too.
  function within(root, sel) {
    const out = [];
    if (root.matches && root.matches(sel)) out.push(root);
    if (root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    within(scope, '[data-fui-lightbox]').forEach(function (v) {
      const m = modalOf(v);
      if (m) watch(m);
    });
    within(scope, '[data-fui-lightbox-viewport]').forEach(zoom.watch);
  }

  // Prev/Next button clicks, scoped to the lightbox the clicked button
  // lives in (its [data-cui-widget] modal), so two Lightbox widgets on
  // one page cannot cross-talk. State may be missing when the modal
  // mounted catalog-lazily after this module's initial scan; bootstrap
  // on-demand by calling recordOpen(modal) before stepping.
  document.addEventListener('click', function (ev) {
    const prev = ev.target && ev.target.closest && ev.target.closest('[data-fui-lightbox-prev]');
    if (prev) {
      const m = modalOf(prev);
      ev.preventDefault();
      if (m) { if (!states.get(m)) recordOpen(m); step(m, -1); }
      return;
    }
    const next = ev.target && ev.target.closest && ev.target.closest('[data-fui-lightbox-next]');
    if (next) {
      const m = modalOf(next);
      ev.preventDefault();
      if (m) { if (!states.get(m)) recordOpen(m); step(m, 1); }
      return;
    }
  });

  // ArrowLeft / ArrowRight while a lightbox is open. Keyboard nav has no
  // clicked-in element to resolve context from, so operate on the
  // topmost OPEN lightbox modal (findOpenModal, last open in DOM order).
  //
  // The arrows belong to the top modal layer: a modal opened above the
  // lightbox (a command palette's search field, a confirm) keeps them,
  // the way disclosure, dropdown and the intercept stack defer to
  // NS._modalStack. With a lightbox on top, that lightbox steps.
  function topLightbox() {
    const ms = NS._modalStack;
    if (!ms || ms.length === 0) return findOpenModal();
    const top = ms[ms.length - 1];
    let found = null;
    document.querySelectorAll('[data-fui-lightbox]').forEach(function (v) {
      const m = modalOf(v);
      if (isOpen(m) && m.getAttribute('data-cui-widget') === top) found = m;
    });
    return found;
  }

  // Only a bare arrow steps. With Alt, Ctrl, Meta or Shift held the
  // keystroke is the browser's (history back/forward, word and line
  // jumps, selection), so it is neither handled nor cancelled.
  document.addEventListener('keydown', function (ev) {
    const arrow = ev.key === 'ArrowLeft' || ev.key === 'ArrowRight';
    if (!arrow && ev.key !== 'Enter') return;
    if (ev.altKey || ev.ctrlKey || ev.metaKey || ev.shiftKey) return;
    const m = topLightbox();
    if (!m) return;

    const viewport = ev.target.closest?.('[data-fui-lightbox-viewport]');
    if (viewport && m.contains(viewport) && zoom.handleKey(viewport, ev)) return;
    if (!arrow) return;
    if (!states.get(m)) recordOpen(m);
    const st = states.get(m);
    if (!st || !isOpen(st.modal)) return;
    ev.preventDefault();
    // Prev sits at the inline start, so in a right-to-left lightbox it
    // is on the right: ArrowRight goes back and ArrowLeft goes on.
    const rtl = getComputedStyle(m).direction === 'rtl';
    step(m, (ev.key === 'ArrowLeft') !== rtl ? -1 : 1);
  });

  NS.lightbox = { rescan: scan };
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
  scan(document);
  window.addEventListener('gofastr:navigate', function () { scan(document); });
})();
