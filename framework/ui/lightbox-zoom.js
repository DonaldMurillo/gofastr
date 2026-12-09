// The lightbox gallery loads this module before its navigation listeners.
// Zoom owns gesture state and the image's native scroll viewport.
(function () {
  'use strict';
  const NAME = 'lightbox-zoom';
  const NS = window.__gofastr = window.__gofastr || {};
  NS.loadedModules = NS.loadedModules || {};
  if (Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;

  const zoomStates = new WeakMap();
  const maxScale = 4;
  const tapDelay = 280;
  const tapDistance = 12;

  function clearZoom(state) {
    const { viewport, image } = state;
    state.scale = 1;
    viewport.scrollLeft = 0;
    viewport.scrollTop = 0;
    viewport.style.removeProperty('inline-size');
    viewport.style.removeProperty('block-size');
    image.style.removeProperty('inline-size');
    image.style.removeProperty('block-size');
    image.removeAttribute('data-fui-zoomed');
  }

  function zoomTo(state, scale, anchorX, anchorY, x, y) {
    const { viewport, image } = state;
    if (scale === 1) {
      clearZoom(state);
      return;
    }
    if (state.scale === 1) {
      const bounds = image.getBoundingClientRect();
      if (!bounds.width || !bounds.height) return;
      state.width = bounds.width;
      state.height = bounds.height;
      viewport.style.inlineSize = viewport.clientWidth + 'px';
      viewport.style.blockSize = viewport.clientHeight + 'px';
    }
    state.scale = scale;
    image.setAttribute('data-fui-zoomed', '');
    image.style.inlineSize = state.width * scale + 'px';
    image.style.blockSize = state.height * scale + 'px';
    viewport.scrollLeft = anchorX * scale - x;
    viewport.scrollTop = anchorY * scale - y;
  }

  function toggleZoom(state, x, y) {
    if (state.scale > 1) clearZoom(state);
    else zoomTo(state, 2, x, y, x, y);
    announceZoom(state);
  }

  function announceZoom(state) {
    if (!state.status) return;
    const options = { style: 'percent' };
    let format;
    try { format = new Intl.NumberFormat(state.viewport.closest('[lang]')?.lang || undefined, options); }
    catch (_) { format = new Intl.NumberFormat(undefined, options); }
    const value = format.format(state.scale);
    if (state.status.textContent !== value) state.status.textContent = value;
  }

  function pointInViewport(viewport, clientX, clientY) {
    const bounds = viewport.getBoundingClientRect();
    return { x: clientX - bounds.left - viewport.clientLeft, y: clientY - bounds.top - viewport.clientTop };
  }

  function pinchGeometry(event, viewport) {
    if (event.touches.length !== 2) return null;
    const first = event.touches[0];
    const second = event.touches[1];
    if (!viewport.contains(first.target) || !viewport.contains(second.target)) return null;
    return {
      ...pointInViewport(viewport, (first.clientX + second.clientX) / 2, (first.clientY + second.clientY) / 2),
      distance: Math.hypot(first.clientX - second.clientX, first.clientY - second.clientY),
    };
  }

  function watchZoom(viewport) {
    if (zoomStates.has(viewport)) return;
    const image = viewport.querySelector('[data-fui-lightbox-image]');
    if (!image) return;
    const status = viewport.querySelector('[data-fui-lightbox-zoom-status]');
    const state = { viewport, image, status, scale: 1, width: 0, height: 0, pinch: null, tap: null, lastTap: null, drag: null };
    zoomStates.set(viewport, state);
    announceZoom(state);
    watchMousePan(state);

    // Only a pinch consumes a move. A one-finger drag remains native scrolling.
    viewport.addEventListener('touchstart', function (event) {
      const pinch = pinchGeometry(event, viewport);
      if (pinch && pinch.distance > 0 && event.cancelable) {
        event.preventDefault();
        state.pinch = {
          distance: pinch.distance, scale: state.scale,
          x: (viewport.scrollLeft + pinch.x) / state.scale,
          y: (viewport.scrollTop + pinch.y) / state.scale,
        };
        state.tap = state.lastTap = null;
        return;
      }
      state.pinch = null;
      state.tap = event.touches.length === 1 ? event.touches[0] : null;
    }, { passive: false });

    viewport.addEventListener('touchmove', function (event) {
      if (!state.pinch || !event.cancelable) return;
      const pinch = pinchGeometry(event, viewport);
      if (!pinch) return;
      event.preventDefault();
      const start = state.pinch;
      const scale = Math.max(1, Math.min(maxScale, start.scale * pinch.distance / start.distance));
      zoomTo(state, scale, start.x, start.y, pinch.x, pinch.y);
    }, { passive: false });

    viewport.addEventListener('touchend', function (event) {
      if (state.pinch) announceZoom(state);
      state.pinch = null;
      const start = state.tap;
      state.tap = null;
      if (!start || event.touches.length !== 0) return;
      const end = event.changedTouches[0];
      if (Math.hypot(end.clientX - start.clientX, end.clientY - start.clientY) >= tapDistance) {
        state.lastTap = null;
        return;
      }
      const now = performance.now();
      const last = state.lastTap;
      if (last && now - last.time < tapDelay && Math.hypot(end.clientX - last.x, end.clientY - last.y) < tapDistance) {
        if (event.cancelable) event.preventDefault();
        const { x, y } = pointInViewport(viewport, end.clientX, end.clientY);
        toggleZoom(state, x, y);
        state.lastTap = null;
      } else {
        state.lastTap = { x: end.clientX, y: end.clientY, time: now };
      }
    }, { passive: false });

    viewport.addEventListener('touchcancel', function () {
      if (state.pinch) announceZoom(state);
      state.pinch = state.tap = state.lastTap = null;
    });

    viewport.addEventListener('dblclick', function (event) {
      if (event.sourceCapabilities?.firesTouchEvents) return;
      const { x, y } = pointInViewport(viewport, event.clientX, event.clientY);
      toggleZoom(state, x, y);
    });
  }

  function watchMousePan(state) {
    const { viewport, image } = state;
    image.addEventListener('pointerdown', function (event) {
      if (state.scale <= 1 || event.pointerType !== 'mouse' || event.button !== 0) return;
      image.setPointerCapture(event.pointerId);
      state.drag = {
        id: event.pointerId, x: event.clientX, y: event.clientY,
        left: viewport.scrollLeft, top: viewport.scrollTop,
      };
    });
    image.addEventListener('pointermove', function (event) {
      const drag = state.drag;
      if (!drag || drag.id !== event.pointerId) return;
      viewport.scrollLeft = drag.left + drag.x - event.clientX;
      viewport.scrollTop = drag.top + drag.y - event.clientY;
    });
    image.addEventListener('lostpointercapture', function (event) {
      if (state.drag?.id === event.pointerId) state.drag = null;
    });
  }

  function resetZoomState(state) {
    clearZoom(state);
    if (state.drag && state.image.hasPointerCapture(state.drag.id)) state.image.releasePointerCapture(state.drag.id);
    state.pinch = state.tap = state.lastTap = state.drag = null;
    announceZoom(state);
  }

  function resetZoom(modal) {
    modal.querySelectorAll('[data-fui-lightbox-viewport]').forEach(function (viewport) {
      const state = zoomStates.get(viewport);
      if (state) resetZoomState(state);
    });
  }

  window.addEventListener('resize', function () {
    document.querySelectorAll('[data-fui-lightbox-viewport]').forEach(function (viewport) {
      const state = zoomStates.get(viewport);
      if (state?.scale > 1) resetZoomState(state);
    });
  });

  function handleKey(viewport, event) {
    const state = zoomStates.get(viewport);
    if (!state) return false;
    if (event.key !== 'Enter') return state.scale > 1;
    event.preventDefault();
    if (!event.repeat) toggleZoom(state, viewport.clientWidth / 2, viewport.clientHeight / 2);
    return true;
  }

  NS.lightboxZoom = { watch: watchZoom, reset: resetZoom, handleKey };
})();
