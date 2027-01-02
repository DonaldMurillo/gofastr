// Headless resizable container: drives horizontal or vertical pointer + touch
// drag on the role="separator" handle, keyboard Arrow/Home/End resizing,
// single-pane and two-pane split layouts, preset buttons, and live pixel
// readout. Writes --hui-resizable-size on the primary pane so CSS owns sizing
// and container-type: inline-size triggers @container queries inside.
(function () {
  'use strict';
  const NAME = 'headless-resizable';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const armed = new WeakSet();
  const STORAGE_PREFIX = 'gofastr.resizable.';

  function within(root, sel) {
    const out = [];
    if (root && root.matches && root.matches(sel)) out.push(root);
    if (root && root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }

  function arm(root) {
    if (armed.has(root)) return;
    const pane = root.querySelector('[data-hui-resizable-pane]');
    const handle = root.querySelector('[data-hui-resizable-handle]');
    if (!pane || !handle) return;
    armed.add(root);

    const vertical = root.dataset.huiResizableAxis === 'vertical';
    const split = root.hasAttribute('data-hui-resizable-split') && !!root.querySelector('[data-hui-resizable-secondary]');
    const sizeEl = root.querySelector('[data-hui-resizable-size]');
    const presets = [...root.querySelectorAll('[data-hui-resizable-preset]')];
    const minCfg = Math.max(0, parseInt(root.dataset.huiResizableMin, 10) || (vertical ? 120 : split ? 140 : 240));
    const minSecCfg = Math.max(0, parseInt(root.dataset.huiResizableMinSecondary, 10) || minCfg);
    const maxCfg = Math.max(0, parseInt(root.dataset.huiResizableMax, 10) || 0);
    const step = Math.max(1, parseInt(root.dataset.huiResizableStep, 10) || 24);
    const initCfg = Math.max(0, parseInt(root.dataset.huiResizableInitial, 10) || 0);
    const persistKey = root.dataset.huiResizablePersist;
    const storeKey = persistKey ? STORAGE_PREFIX + encodeURIComponent(persistKey) : '';

    function measurePane() {
      const r = pane.getBoundingClientRect();
      return Math.round(vertical ? r.height : r.width);
    }

    function stageSizeOf() {
      const stage = pane.parentElement || root;
      return vertical ? stage.clientHeight : stage.clientWidth;
    }

    function stageReady() {
      return (vertical && !split) || stageSizeOf() > 0;
    }

    function bounds() {
      const hr = handle.getBoundingClientRect();
      const handleSize = vertical ? (hr.height || 0) : (hr.width || 0);
      if (vertical && !split) {
        const upper = maxCfg > 0 ? maxCfg : 960;
        const lower = Math.min(minCfg, upper);
        return { lower, upper };
      }
      const stageSize = stageSizeOf();
      if (stageSize <= 0) {
        const upper = maxCfg > 0 ? maxCfg : Math.max(minCfg, 960);
        return { lower: Math.min(minCfg, upper), upper };
      }
      const avail = Math.max(1, Math.floor(stageSize - handleSize));
      if (split) {
        const half = Math.max(1, Math.floor(avail / 2));
        const lower = Math.min(minCfg, half);
        const secFloor = Math.min(minSecCfg, half);
        const maxRoom = Math.max(lower, avail - secFloor);
        const upper = maxCfg > 0 ? Math.min(maxCfg, maxRoom) : maxRoom;
        return { lower: Math.min(lower, upper), upper };
      }
      const upper = maxCfg > 0 ? Math.min(maxCfg, avail) : avail;
      const lower = Math.min(minCfg, upper);
      return { lower, upper };
    }

    let selected = null;
    let pending = 0;

    function sync() {
      const { lower, upper } = bounds();
      const cur = measurePane();
      handle.setAttribute('aria-valuemin', String(lower));
      handle.setAttribute('aria-valuemax', String(upper));
      if (cur > 0) {
        const label = cur + 'px'; //gofastr:allow(runtimeprose) CSS pixel length unit
        handle.setAttribute('aria-valuenow', String(cur));
        handle.setAttribute('aria-valuetext', label);
        if (sizeEl) sizeEl.textContent = label;
      }
      const explicit = pane.style.getPropertyValue('--hui-resizable-size');
      const active = selected || presets.find(btn => Number(btn.dataset.huiResizablePreset) === (explicit ? cur : 0));
      for (const btn of presets) btn.setAttribute('aria-pressed', String(btn === active));
    }

    function apply(px, preset = null, save = true) {
      selected = preset;
      if (save) pending = 0;
      if (!px || px <= 0) {
        pending = 0;
        pane.style.removeProperty('--hui-resizable-size');
        if (save && storeKey) { try { localStorage.removeItem(storeKey); } catch {} }
      } else if (!stageReady()) {
        pending = Math.round(px);
        return;
      } else {
        pending = 0;
        const { lower, upper } = bounds();
        const clamped = Math.max(lower, Math.min(upper, Math.round(px)));
        pane.style.setProperty('--hui-resizable-size', clamped + 'px');
        if (save && storeKey) { try { localStorage.setItem(storeKey, String(clamped)); } catch {} }
      }
      sync();
    }

    handle.addEventListener('pointerdown', (e) => {
      if (e.pointerType === 'mouse' && e.button !== 0) return;
      e.preventDefault();
      const pid = e.pointerId;
      const startPos = vertical ? e.clientY : e.clientX;
      const startSize = measurePane();
      const dir = !vertical && getComputedStyle(root).direction === 'rtl' ? -1 : 1;
      try { handle.setPointerCapture(pid); } catch {}
      root.setAttribute('data-hui-resizable-dragging', '');

      function onMove(ev) {
        if (ev.pointerId !== pid) return;
        const pos = vertical ? ev.clientY : ev.clientX;
        apply(startSize + (pos - startPos) * dir);
      }
      function onEnd(ev) {
        if (ev.pointerId !== pid) return;
        handle.removeEventListener('pointermove', onMove);
        handle.removeEventListener('pointerup', onEnd);
        handle.removeEventListener('pointercancel', onEnd);
        try { handle.releasePointerCapture(pid); } catch {}
        root.removeAttribute('data-hui-resizable-dragging');
      }
      handle.addEventListener('pointermove', onMove);
      handle.addEventListener('pointerup', onEnd);
      handle.addEventListener('pointercancel', onEnd);
    });

    handle.addEventListener('dblclick', () => apply(0));

    handle.addEventListener('keydown', (e) => {
      if (e.isComposing || NS._modKey?.(e)) return;
      const dir = !vertical && getComputedStyle(root).direction === 'rtl' ? -1 : 1;
      const delta = e.shiftKey ? step * 4 : step;
      const cur = measurePane();
      if (vertical) {
        switch (e.key) {
          case 'ArrowDown':
            e.preventDefault();
            apply(cur + delta);
            break;
          case 'ArrowUp':
            e.preventDefault();
            apply(cur - delta);
            break;
          case 'Home':
            e.preventDefault();
            apply(minCfg);
            break;
          case 'End':
          case 'Enter':
          case ' ':
            e.preventDefault();
            apply(0);
            break;
        }
        return;
      }
      switch (e.key) {
        case 'ArrowRight':
          e.preventDefault();
          apply(cur + delta * dir);
          break;
        case 'ArrowLeft':
          e.preventDefault();
          apply(cur - delta * dir);
          break;
        case 'Home':
          e.preventDefault();
          apply(minCfg);
          break;
        case 'End':
        case 'Enter':
        case ' ':
          e.preventDefault();
          apply(0);
          break;
      }
    });

    for (const btn of presets) {
      btn.addEventListener('click', () => {
        const pv = parseInt(btn.dataset.huiResizablePreset, 10) || 0;
        apply(pv, btn);
      });
    }

    if (typeof ResizeObserver === 'function') {
      const ro = new ResizeObserver(() => {
        if (!root.isConnected) {
          ro.disconnect();
          return;
        }
        if (pending > 0 && stageReady()) {
          const px = pending;
          pending = 0;
          apply(px, presets.find(btn => Number(btn.dataset.huiResizablePreset) === px), false);
        } else if (selected) {
          apply(Number(selected.dataset.huiResizablePreset), selected, false);
        } else if (stageReady()) {
          const explicit = parseInt(pane.style.getPropertyValue('--hui-resizable-size'), 10);
          if (explicit > 0) {
            const { lower, upper } = bounds();
            if (explicit < lower || explicit > upper) apply(explicit, null, false);
            else sync();
          } else sync();
        } else sync();
      });
      ro.observe(pane);
      ro.observe(pane.parentElement);
    }

    let saved = 0;
    if (storeKey) {
      try {
        const n = parseInt(localStorage.getItem(storeKey), 10);
        if (n > 0) saved = n;
      } catch {}
    }
    const start = saved || initCfg;
    if (start > 0) apply(start, presets.find(btn => Number(btn.dataset.huiResizablePreset) === start), false);
    else sync();
  }

  function scan(scope) {
    for (const r of within(scope || document, '[data-hui-resizable]')) arm(r);
  }

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
