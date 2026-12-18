// headless-toolbar: responsive priority+ overflow for toolbars carrying
// data-hui-toolbar-overflow. Every item renders once in the server HTML;
// without script items wrap and the overflow disclosure stays hidden.
// When armed, this module measures the bar's inline width via a shared
// ResizeObserver, moves trailing unpinned direct children into the
// overflow disclosure panel in reading order, and restores the exact
// live DOM nodes (keeping ids, aria-pressed states and signal bindings
// intact) as the bar widens.
(function () {
  'use strict';
  const NAME = 'headless-toolbar';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const states = new WeakMap();
  const observed = new Set();

  function within(root, sel) {
    const out = [];
    if (root.matches && root.matches(sel)) out.push(root);
    if (root.querySelectorAll) out.push(...root.querySelectorAll(sel));
    return out;
  }

  function directChild(parent, sel) {
    for (let el = parent.firstElementChild; el; el = el.nextElementSibling) {
      if (el.matches && el.matches(sel)) return el;
    }
    return null;
  }

  function restoreLive(bar, menu, items) {
    let ref = menu;
    for (let i = items.length - 1; i >= 0; i--) {
      const item = items[i];
      if (!bar.contains(item)) continue;
      if (item.parentNode !== bar || item.nextElementSibling !== ref) bar.insertBefore(item, ref);
      ref = item;
    }
  }

  function disarm(bar, menu) {
    states.delete(bar);
    if (menu) {
      menu.hidden = true;
      menu.open = false;
    }
    bar.removeAttribute('data-hui-toolbar-ready');
    bar.removeAttribute('data-hui-toolbar-collapsed');
    if (ro) ro.unobserve(bar);
    observed.delete(bar);
  }

  function itemsMatch(bar, st) {
    if (!st.items.every((el) => el.parentElement === bar || el.parentElement === st.panel)) return false;
    let count = st.panel.children.length;
    for (let el = bar.firstElementChild; el; el = el.nextElementSibling) {
      if (el !== st.menu) count++;
    }
    return count === st.items.length;
  }

  const FOCUSABLE = 'button:enabled, a[href], input:enabled, select:enabled, textarea:enabled, [tabindex]';

  function layout(bar, force, savedActive, savedOpen, savedRestored) {
    const st = states.get(bar);
    if (!st) return;
    if (!bar.isConnected) {
      if (ro) ro.unobserve(bar);
      observed.delete(bar);
      return;
    }
    if (st.menu.parentElement !== bar || !st.menu.contains(st.panel)) {
      wire(bar);
      return;
    }
    const active = savedActive || document.activeElement;
    const wasOpen = savedOpen !== undefined ? savedOpen : st.menu.open;
    const restored = savedRestored || st.panel.querySelector(FOCUSABLE);
    if (!itemsMatch(bar, st)) {
      const next = collectItems(bar, st.menu, st.panel, st.items, st.lastCollapsedIdx);
      if (next.length === 0) {
        disarm(bar, st.menu);
        return;
      }
      st.items = next;
      st.lastCollapsedIdx = -1;
      st.lastWidth = -1;
    }
    const width = Math.round(bar.clientWidth);
    if (width <= 0) return;
    if (!force && width === st.lastWidth) return;
    st.lastWidth = width;

    const menu = st.menu;
    const panel = st.panel;
    const trigger = directChild(menu, 'summary');
    function restoreFocus() {
      let target = active;
      if (menu.hidden && trigger?.contains(active)) target = restored;
      else if (!menu.open && panel.contains(active)) target = trigger;
      if (target && bar.contains(target) && document.activeElement !== target) target.focus();
    }

    // Put every tracked item back onto the bar in its original DOM order
    // so scrollWidth reflects the uncollapsed single-row width.
    restoreLive(bar, menu, st.items);
    st.lastCollapsedIdx = -1;
    menu.hidden = true;
    bar.removeAttribute('data-hui-toolbar-collapsed');

    if (bar.scrollWidth <= bar.clientWidth + 1) {
      menu.open = false;
      restoreFocus();
      return;
    }

    // Reveal the overflow trigger so its own width counts toward the row.
    menu.hidden = false;
    menu.removeAttribute('data-cui-internal');
    panel.removeAttribute('data-cui-internal');

    // Collapse trailing unpinned items (right-to-left), prepending each into
    // the panel so collapsed controls keep their left-to-right reading order.
    const collapsible = [];
    for (const item of st.items) {
      if (item.hasAttribute('data-hui-toolbar-pin') || item.hasAttribute('data-hui-toolbar-spacer')) {
        continue;
      }
      collapsible.push(item);
    }
    for (let i = collapsible.length - 1; i >= 0; i--) {
      if (bar.scrollWidth <= bar.clientWidth + 1) break;
      const item = collapsible[i];
      panel.insertBefore(item, panel.firstChild);
    }

    if (panel.childElementCount === 0) {
      menu.hidden = true;
      menu.open = false;
      restoreFocus();
      return;
    }

    st.lastCollapsedIdx = st.items.indexOf(panel.lastElementChild);
    bar.setAttribute('data-hui-toolbar-collapsed', '');
    menu.open = wasOpen;
    restoreFocus();
  }

  let rafPending = false;
  const dirty = new Set();
  function schedule(bar, force) {
    dirty.add(bar);
    if (force) {
      const st = states.get(bar);
      if (st) st.lastWidth = -1;
    }
    if (rafPending) return;
    rafPending = true;
    requestAnimationFrame(() => {
      rafPending = false;
      const batch = Array.from(dirty);
      dirty.clear();
      for (const b of batch) layout(b, false);
    });
  }

  const ro = typeof ResizeObserver === 'function'
    ? new ResizeObserver((entries) => {
        for (const entry of entries) {
          schedule(entry.target, false);
        }
      })
    : null;

  function placeUntrackedPanelKids(bar, menu, panelKids, prevItems, lastCollapsedIdx) {
    const prevSet = new Set(prevItems);
    const anchorIdx = lastCollapsedIdx >= 0 ? lastCollapsedIdx : prevItems.findIndex((el) => !bar.contains(el));
    const missingAnchor = () => {
      if (anchorIdx < 0) return menu;
      for (let i = anchorIdx + 1; i < prevItems.length; i++) {
        if (bar.contains(prevItems[i])) return prevItems[i];
      }
      return menu;
    };
    const anchors = panelKids.map((el, i) => {
      if (prevSet.has(el)) return null;
      for (let j = i + 1; j < panelKids.length; j++) {
        if (prevSet.has(panelKids[j])) return { el, before: panelKids[j] };
      }
      for (let j = i - 1; j >= 0; j--) {
        if (prevSet.has(panelKids[j])) return { el, after: panelKids[j] };
      }
      return { el, before: missingAnchor() };
    });
    restoreLive(bar, menu, prevItems);
    const afterCursor = new Map();
    for (const a of anchors) {
      if (!a) continue;
      if (a.after && a.after.parentNode === bar) {
        const ref = afterCursor.get(a.after) || a.after;
        bar.insertBefore(a.el, ref.nextSibling);
        afterCursor.set(a.after, a.el);
      } else {
        bar.insertBefore(a.el, a.before && a.before.parentNode === bar ? a.before : menu);
      }
    }
  }

  function collectItems(bar, menu, panel, prevItems, lastCollapsedIdx) {
    if (prevItems) {
      placeUntrackedPanelKids(bar, menu, Array.from(panel.children), prevItems, lastCollapsedIdx);
    }
    while (panel.firstElementChild) {
      bar.insertBefore(panel.firstElementChild, menu);
    }
    const items = [];
    for (let el = bar.firstElementChild; el; el = el.nextElementSibling) {
      if (el !== menu) items.push(el);
    }
    const indexed = !prevItems && items.every((el) => el.hasAttribute('data-hui-toolbar-idx'));
    if (indexed) {
      items.sort((a, b) => Number(a.getAttribute('data-hui-toolbar-idx')) - Number(b.getAttribute('data-hui-toolbar-idx')));
    } else {
      for (let i = 0; i < items.length; i++) {
        items[i].setAttribute('data-hui-toolbar-idx', String(i));
      }
    }
    return items;
  }

  function wire(bar) {
    const menu = directChild(bar, '[data-hui-toolbar-overflow-menu]');
    const panel = menu && menu.querySelector('[data-hui-toolbar-overflow-panel]');
    if (!menu || !panel) {
      if (states.has(bar)) disarm(bar, menu);
      return;
    }
    const prev = states.get(bar);
    if (prev && prev.menu === menu && prev.panel === panel && itemsMatch(bar, prev)) {
      schedule(bar, true);
      return;
    }
    const active = document.activeElement;
    const wasOpen = prev ? menu.open : false;
    const restored = panel.querySelector(FOCUSABLE);
    const sameMenu = prev && prev.menu === menu && prev.panel === panel;
    const items = collectItems(bar, menu, panel, sameMenu ? prev.items : null, sameMenu ? prev.lastCollapsedIdx : -1);
    if (items.length === 0) {
      disarm(bar, menu);
      return;
    }

    menu.open = wasOpen;
    panel.removeAttribute('popover');
    states.set(bar, { menu, panel, items, lastWidth: -1, lastCollapsedIdx: -1 });
    bar.setAttribute('data-hui-toolbar-ready', '');
    if (!observed.has(bar)) {
      observed.add(bar);
      if (ro) ro.observe(bar);
    }
    layout(bar, true, active, wasOpen, restored);
  }

  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    for (const bar of within(scope, '[data-hui-toolbar-overflow]')) {
      wire(bar);
    }
  }

  if (document.fonts && document.fonts.ready && typeof document.fonts.ready.then === 'function') {
    document.fonts.ready.then(() => {
      for (const bar of Array.from(observed)) {
        if (!bar.isConnected) {
          if (ro) ro.unobserve(bar);
          observed.delete(bar);
          continue;
        }
        schedule(bar, true);
      }
    }).catch(() => {});
  }

  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;
})();
