// headless-sortabledrag: the pointer drag of this package's sortable
// lists, for mouse, pen and touch alike. It requires
// headless-sortablelist and ends every drag through that module's
// commit (NS._sortable), so a drop handles drafts and saves
// exactly as a keyboard drop does.
//
// The grip is the handle: a pointer pressed there is captured by it,
// so a touch anywhere else on the row still scrolls the page (the kit
// sheet sets touch-action none on the grip alone). No row moves
// while the pointer does: a class marks where the row would land
// (is-drop-before or is-drop-after on a row, is-drop-target on a list
// with no other row), and the release moves the row once. A release
// off every list moves nothing and says nothing; a lost capture
// (pointercancel, the grip removed) and Escape cancel the way Escape
// cancels a keyboard grab, and a row the page re-rendered away is never
// moved. No inline style is ever written.
(function () {
  'use strict';
  const NAME = 'headless-sortabledrag';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  // pd: the drag in progress; pd.at is [list, row or null, after],
  // where the row would land, or null where it would not move.
  let pd = null;

  function mark(on) {
    const a = pd.at;
    if (a) (a[1] || a[0]).classList.toggle(a[1] ? (a[2] ? 'is-drop-after' : 'is-drop-before') : 'is-drop-target', on);
  }

  function dragIsLive() {
    return pd.item.isConnected && pd.item.contains(pd.grip);
  }

  function showPreview(ev) {
    if (!pd.preview) {
      const preview = document.createElement('div');
      if (!preview.showPopover || !preview.animate || !dragIsLive()) return;
      preview.className = 'hui-sortable-preview is-drag-preview';
      preview.inert = true;
      preview.setAttribute('aria-hidden', 'true');
      preview.popover = 'manual';
      const template = pd.item.querySelector(':scope > template[data-hui-sortable-preview]');
      if (template) {
        preview.append(template.content.cloneNode(true));
        for (const node of preview.querySelectorAll('[id]')) node.removeAttribute('id');
      } else preview.textContent = pd.item.dataset.huiSortablePreview || pd.item.textContent.trim();
      document.body.append(preview);
      try { preview.showPopover(); } catch { preview.remove(); return; }
      pd.preview = preview;
      pd.motion = preview.animate([], { duration: 1, fill: 'both' });
      pd.motion.pause();
      pd.origin = preview.getBoundingClientRect();
      if (template) {
        pd.resize = new ResizeObserver(() => {
          if (pd?.preview !== preview) return;
          pd.motion.effect.setKeyframes([]);
          pd.origin = preview.getBoundingClientRect();
          positionPreview(pd.point);
        });
        pd.resize.observe(preview);
      }
    }
    positionPreview(ev);
  }

  function positionPreview(ev) {
    const touch = ev.pointerType === 'touch';
    const gap = touch ? 32 : 12;
    const origin = pd.origin;
    const left = Math.max(8, Math.min(ev.clientX - (touch ? origin.width / 2 : 20), innerWidth - origin.width - 8));
    const above = ev.clientY - gap - origin.height;
    const top = above >= 8 ? above : Math.max(8, Math.min(ev.clientY + gap, innerHeight - origin.height - 8));
    const offset = `translate(${left - origin.left}px,${top - origin.top}px)`;
    pd.motion.effect.setKeyframes({ transform: [offset, offset] });
  }

  function positions(src, dest, rows) {
    if (matchMedia('(prefers-reduced-motion: reduce)').matches || !Element.prototype.animate) return [];
    const affected = src === dest ? rows : rows.concat(NS._sortable.rowsOf(dest));
    const before = affected.map(row => [row, row.getBoundingClientRect()]);
    for (const row of affected) {
      for (const motion of row.getAnimations()) {
        if (motion.id === NAME) motion.cancel();
      }
    }
    return before;
  }

  function settleMotion(before, drag) {
    const shifts = before.map(([row, start]) => {
      const finish = row.getBoundingClientRect();
      if (row === drag.item) return [row, 0, drag.point.clientY - finish.top - finish.height / 2];
      return [row, start.left - finish.left, start.top - finish.top];
    });
    for (const [row, dx, dy] of shifts) {
      if (dx || dy) row.animate([{ translate: `${dx}px ${dy}px` }, { translate: 'none' }],
        { id: NAME, duration: 150, easing: 'ease-out' });
    }
  }

  function end(keep) {
    const p = pd, S = NS._sortable;
    // A row the page re-rendered mid-drag is gone: moving the detached
    // node would put a second copy in the fresh list.
    const live = dragIsLive(), a = keep && live && p.at;
    if (p.frame !== null) cancelAnimationFrame(p.frame);
    p.resize?.disconnect();
    p.motion?.cancel();
    p.preview?.remove();
    mark(false);
    pd = null;
    S.dragging = false;
    p.item.classList.remove('is-dragging');
    try { p.grip.releasePointerCapture(p.id); } catch (_) {}
    if (!a) { if (!keep && live) S.announce(S.listOf(p.item), 'data-hui-sortable-s-cancelled'); return; }
    const src = S.listOf(p.item), prev = S.rowsOf(src);
    const before = positions(src, a[0], prev);
    if (!a[1]) a[0].append(p.item); else if (a[2]) a[1].after(p.item); else a[1].before(p.item);
    S.settle(p.item, src, prev);
    settleMotion(before, p);
  }

  document.addEventListener('pointerdown', (ev) => {
    const grip = ev.target.closest?.('[data-hui-sortable-grip]');
    const item = grip?.closest('[data-hui-sortable-item]');
    if (!item || pd || ev.button || !NS._sortable) return;
    ev.preventDefault();
    NS._sortable.cancelGrab();
    try { grip.setPointerCapture(ev.pointerId); } catch (_) {}
    pd = { item, grip, id: ev.pointerId, at: null, point: ev, frame: null, lastFrame: null };
    NS._sortable.dragging = true;
    item.classList.add('is-dragging');
    scheduleScroll();
  });

  // aim marks where the row would land under the pointer at ev.
  function aim(ev) {
    if (!dragIsLive()) { mark(false); pd.at = null; return; }
    const S = NS._sortable, el = document.elementFromPoint(ev.clientX, ev.clientY);
    const list = el?.closest('[data-hui-sortable]'), src = S.listOf(pd.item);
    mark(false);
    if (!list || (list !== src && !S.peers(src, pd.item).includes(list))) pd.at = null;
    else {
      // Only a row of this list lands the drop: over a list nested in a
      // row, closest() would find the outer row and drop beside it.
      let row = el.closest('[data-hui-sortable-item]');
      if (row && row.parentElement !== list) row = null;
      const rest = S.rowsOf(list).filter((r) => r !== pd.item);
      if (row === pd.item) pd.at = null;
      else if (row) {
        const r = row.getBoundingClientRect();
        pd.at = [list, row, ev.clientY > r.top + r.height / 2];
      } else if (!rest.length) pd.at = [list, null];
      else {
        // A gap between rows (or the list's padding): land before the
        // first row whose middle is below the pointer, else after the last.
        const below = rest.find((x) => { const r = x.getBoundingClientRect(); return ev.clientY < r.top + r.height / 2; });
        pd.at = below ? [list, below, false] : [list, rest[rest.length - 1], true];
      }
      // A spot beside the row's own place is no move at all.
      const a = pd.at;
      if (a && a[1] && (a[2] ? a[1].nextElementSibling : a[1].previousElementSibling) === pd.item) pd.at = null;
    }
    mark(true);
  }

  function scrollContainer(el) {
    if (!el) return null;
    const root = document.scrollingElement;
    for (let box = el; box && box !== root; box = box.parentElement) {
      if (box.scrollHeight > box.clientHeight && /^(auto|scroll)$/.test(getComputedStyle(box).overflowY)) return box;
    }
    return root && !/^(hidden|clip)$/.test(getComputedStyle(root).overflowY) ? root : null;
  }

  function edgeScrollDelta(box, y, elapsed) {
    let top = 0, bottom = window.innerHeight;
    if (box !== document.scrollingElement) {
      const offset = box.getBoundingClientRect().top + box.clientTop;
      top = Math.max(top, offset);
      bottom = Math.min(bottom, offset + box.clientHeight);
    }
    const band = Math.min(48, (bottom - top) / 2);
    if (band <= 0 || y < top || y >= bottom) return 0;
    const strength = 1 - Math.min(y - top, bottom - y) / band;
    if (strength <= 0) return 0;
    const speed = Math.max(1, Math.round(strength * elapsed));
    return y - top < bottom - y ? -speed : speed;
  }

  function scheduleScroll() {
    if (pd.frame === null) pd.frame = requestAnimationFrame(scrollAtEdge);
  }

  function scrollAtEdge(now) {
    pd.frame = null;
    if (!dragIsLive()) { end(false); return; }
    const { clientX, clientY } = pd.point;
    const box = scrollContainer(document.elementFromPoint(clientX, clientY));
    const elapsed = pd.lastFrame === null ? 16 : Math.min(32, now - pd.lastFrame);
    const delta = box ? edgeScrollDelta(box, clientY, elapsed) : 0;
    const before = box?.scrollTop;
    if (delta) box.scrollBy({ top: delta, behavior: 'instant' });
    aim(pd.point);
    const moved = box?.scrollTop !== before;
    pd.lastFrame = moved ? now : null;
    if (moved) scheduleScroll();
  }

  document.addEventListener('pointermove', (ev) => {
    if (pd?.id !== ev.pointerId) return;
    pd.point = ev;
    showPreview(ev);
    aim(ev);
    scheduleScroll();
  });
  document.addEventListener('scroll', () => { if (pd) scheduleScroll(); }, true);
  document.addEventListener('pointerup', (ev) => { if (pd?.id === ev.pointerId) { aim(ev); end(true); } });
  document.addEventListener('pointercancel', (ev) => { if (pd?.id === ev.pointerId) end(false); });
  document.addEventListener('reset', event => queueMicrotask(() => {
    if (pd && !event.defaultPrevented && event.target.contains(pd.item)) end(false);
  }));
  // A removed grip loses its capture at the document, not at the grip.
  document.addEventListener('lostpointercapture', (ev) => {
    if (pd && (pd.grip === ev.target || !pd.grip.isConnected)) end(false);
  });
  document.addEventListener('keydown', (ev) => {
    if (pd && ev.key === 'Escape' && !ev.isComposing && ev.keyCode !== 229) { ev.preventDefault(); end(false); }
  });

  // Every listener is document-level and delegated; the scanner exists
  // because the kernel's contract hands every inserted subtree to the
  // module.
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = function () {};
})();
