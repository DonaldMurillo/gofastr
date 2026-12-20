// GoFastr runtime module, DragDismiss
//
// Pointer-driven drag-to-close for widgets whose Definition opts in
// via DragDismiss (data-cui-drag-dismiss="true" on the widget root,
// data-cui-drag-handle="true" on the visible handle bar, e.g.
// preset.BottomSheet). Drag is only initiated from the handle so taps
// inside the panel content (scrolling, form input) don't accidentally
// dismiss the sheet.
//
// Thresholds: close on >80px downward distance OR >0.5px/ms downward
// velocity. Snap back otherwise. data-cui-dragging is mirrored onto
// the widget root while the gesture is active (CSS suppresses entrance
// animation and transitions so the live transform isn't fought).
//
// Loads on demand: core's module scanner watches
// [data-cui-drag-dismiss="true"], present at boot for SSR-inlined
// sheets, and caught by the MutationObserver scan when widget chrome
// is appended to <body> on open. Listeners are document-level and
// installed once (guarded), so no per-navigation rescan is needed.
(() => {
  'use strict';
  window.__gofastr = window.__gofastr || {};
  const NS = window.__gofastr;

  if (!document.__fuiDragDismissDispatch) {
    document.__fuiDragDismissDispatch = true;
    const DISTANCE_THRESHOLD = 80;
    const VELOCITY_THRESHOLD = 0.5; // px per ms
    const restH = new WeakMap();
    let active = null;
    document.addEventListener('pointerdown', (e) => {
      if (active) return;
      const handle = e.target && e.target.closest && e.target.closest('[data-cui-drag-handle="true"]');
      if (!handle) return;
      const widget = handle.closest('[data-cui-drag-dismiss="true"]');
      if (!widget) return;
      const name = widget.getAttribute('data-cui-widget') || '';
      const isIntercept = widget.hasAttribute('data-cui-intercept-as');
      const isHeadlessOverlay = widget.hasAttribute('data-hui-overlay-dialog');
      // Only primary pointer (left mouse / single touch).
      if (e.button !== undefined && e.button > 0) return;
      const startH = widget.getBoundingClientRect().height;
      let baseH = restH.get(widget);
      if (!baseH || !widget.style.height) {
        baseH = startH;
        restH.set(widget, baseH);
      }
      active = {
        widget, handle, name, isIntercept, isHeadlessOverlay, pointerId: e.pointerId,
        startY: e.clientY, startTime: Date.now(),
        startH, baseH, wasExpanded: startH > baseH + 24,
        lastY: e.clientY, lastTime: Date.now(),
      };
      widget.setAttribute('data-cui-dragging', 'true');
      try { handle.setPointerCapture(e.pointerId); } catch (_) {}
    }, true);
    document.addEventListener('pointermove', (e) => {
      if (!active || e.pointerId !== active.pointerId) return;
      const rawDy = e.clientY - active.startY;
      if (active.isIntercept) {
        const maxH = Math.round(window.innerHeight * 0.92);
        const targetH = active.startH - rawDy;
        if (targetH > active.baseH) {
          active.widget.style.height = Math.min(maxH, Math.round(targetH)) + 'px';
          active.widget.style.maxHeight = '92dvh';
          active.widget.style.transform = '';
        } else {
          active.widget.style.height = '';
          active.widget.style.maxHeight = '';
          active.widget.style.transform = 'translateY(' + Math.max(0, Math.round(active.baseH - targetH)) + 'px)';
        }
      } else {
        const dy = Math.max(0, rawDy);
        active.widget.style.transform = 'translateY(' + dy + 'px)';
      }
      active.lastY = e.clientY;
      active.lastTime = Date.now();
    }, true);
    function finishDrag(rawDy, dt, cancelled) {
      const a = active;
      const w = a.widget;
      try { a.handle.releasePointerCapture(a.pointerId); } catch (_) {}
      w.removeAttribute('data-cui-dragging');
      active = null;
      if (cancelled) {
        w.style.transform = '';
        if (a.isIntercept && !a.wasExpanded) { w.style.height = ''; w.style.maxHeight = ''; }
        return;
      }
      const velocity = rawDy / dt;
      if (a.isIntercept) {
        const maxH = Math.round(window.innerHeight * 0.92);
        const pullDown = Math.max(0, rawDy - Math.max(0, a.startH - a.baseH));
        const shouldClose = pullDown > DISTANCE_THRESHOLD ||
          (!a.wasExpanded && velocity > VELOCITY_THRESHOLD && rawDy > 24) ||
          (velocity > 0.9 && rawDy > DISTANCE_THRESHOLD);
        if (shouldClose) {
          if (typeof NS._closeInterceptTop === 'function') {
            try { NS._closeInterceptTop(); } catch (_) {}
          }
          setTimeout(() => { try { w.style.transform = ''; } catch (_) {} }, 0);
          return;
        }
        w.style.transform = '';
        if (Math.abs(rawDy) < 8) {
          if (a.wasExpanded) { w.style.height = ''; w.style.maxHeight = ''; }
          else { w.style.height = '90dvh'; w.style.maxHeight = '92dvh'; }
        } else if (rawDy <= -24) {
          w.style.maxHeight = '92dvh';
          w.style.height = velocity < -0.45 ? '90dvh' : Math.min(maxH, Math.round(a.startH - rawDy)) + 'px';
        } else if (a.wasExpanded && rawDy >= 24) {
          w.style.height = '';
          w.style.maxHeight = '';
        } else if (!a.wasExpanded) {
          w.style.height = '';
          w.style.maxHeight = '';
        }
        return;
      }
      const dy = Math.max(0, rawDy);
      const close = dy > DISTANCE_THRESHOLD || velocity > VELOCITY_THRESHOLD;
      if (close && a.isHeadlessOverlay) {
        if (typeof NS._closeOverlay === 'function') {
          try { NS._closeOverlay(w); } catch (_) {}
        }
        setTimeout(() => { try { w.style.transform = ''; } catch (_) {} }, 0);
      } else if (close && a.name) {
        if (typeof NS.closeWidget === 'function') {
          try { NS.closeWidget(a.name, true); } catch (_) {}
        }
        // Clear transform AFTER close so the panel doesn't briefly
        // snap back before unmount.
        setTimeout(() => { try { w.style.transform = ''; } catch (_) {} }, 0);
      } else {
        // Snap back to the resting position.
        w.style.transform = '';
      }
    }
    document.addEventListener('pointerup', (e) => {
      if (!active || e.pointerId !== active.pointerId) return;
      const rawDy = e.clientY - active.startY;
      const dt = Math.max(1, Date.now() - active.startTime);
      finishDrag(rawDy, dt, false);
    }, true);
    document.addEventListener('pointercancel', (e) => {
      if (!active || e.pointerId !== active.pointerId) return;
      finishDrag(0, 1, true);
    }, true);
  }

  (NS.loadedModules ||= {}).dragdismiss = true;
})();
