// SectionMenu's browser half: the filter box, the mobile pill's label
// (the page the reader is on, kept current across client-side
// navigations), and bringing the current page into view in a rail or
// sheet whose list overflows. core-ui/interactive registers this file as
// the `sectionmenu` behaviour; the kernel loads it when a menu is on the
// page.
//
// It binds the menu's own classes, which is why it lives beside the
// component and not in the kernel.
(function () {
  'use strict';
  const NAME = 'sectionmenu';
  const NS = window.__gofastr = window.__gofastr || {};
  // The kernel fetches a module once per page; anything that evaluates
  // this file a second time binds nothing twice.
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const ROOT = '[data-cui-comp="cui-section-menu"]';
  const LINKS = '.cui-section-menu__lead, .cui-section-menu__link';
  // A link's label as rendered, read once: the filter rewrites the
  // link's children to mark a match.
  const labels = new WeakMap();
  // A sheet group's open state before a filter opened it, restored when
  // the filter clears.
  const opened = new WeakMap();

  const labelOf = (a) => {
    if (!labels.has(a)) labels.set(a, a.textContent);
    return labels.get(a);
  };

  // Writes the label back with the matched run in a <mark>, or plain.
  // Text nodes only: a label is never parsed as markup.
  function paint(a, label, q) {
    const at = q ? label.toLowerCase().indexOf(q) : -1;
    if (at < 0) {
      if (a.firstElementChild || a.textContent !== label) a.textContent = label;
      return;
    }
    const mark = document.createElement('mark');
    mark.className = 'cui-section-menu__mark';
    mark.textContent = label.slice(at, at + q.length);
    a.replaceChildren(label.slice(0, at), mark, label.slice(at + q.length));
  }

  // The filter's open state is the filter's, not the reader's: the mark
  // (_huiTransientOpen) tells headless-disclosure not to store it as the
  // reader's choice for a persistent group.
  function setOpen(disclosure, open) {
    if (disclosure.open === open) return;
    disclosure._huiTransientOpen = open;
    disclosure.open = open;
  }

  // Clearing the filter puts each group back as it was, except one that
  // now holds the current page (the reader followed a match): it stays
  // open.
  function filterDisclosure(disclosure, query, shown) {
    if (query) {
      if (!opened.has(disclosure)) opened.set(disclosure, disclosure.open);
      if (shown) setOpen(disclosure, true);
    } else if (opened.has(disclosure)) {
      setOpen(disclosure, opened.get(disclosure) || !!disclosure.querySelector('a[aria-current="page"]'));
      opened.delete(disclosure);
    }
  }

  function filter(menu, raw) {
    const q = raw.trim().toLowerCase();
    let any = false;
    for (const a of menu.querySelectorAll(LINKS)) {
      const label = labelOf(a);
      const hit = !q || label.toLowerCase().includes(q);
      (a.closest('.cui-section-menu__item') || a).hidden = !hit;
      paint(a, label, hit ? q : '');
      if (hit) any = true;
    }
    for (const subgroup of menu.querySelectorAll('.cui-section-menu__subgroup')) {
      const shown = subgroup.querySelector('.cui-section-menu__item:not([hidden])');
      subgroup.parentElement.hidden = !shown;
      filterDisclosure(subgroup, q, shown);
    }
    for (const g of menu.querySelectorAll('.cui-section-menu__group')) {
      // Totals come from the items, not the count's text: a menu the
      // client cache restores carries the last filter's "n/total".
      const total = g.querySelectorAll('.cui-section-menu__item').length;
      const shown = g.querySelectorAll('.cui-section-menu__item:not([hidden])').length;
      const link = g.querySelector('a.cui-section-menu__group-label');
      const match = link && labelOf(link).toLowerCase().includes(q);
      if (link) paint(link, labelOf(link), match ? q : '');
      if (match) any = true;
      g.hidden = !shown && !match;
      const count = g.querySelector('.cui-section-menu__count');
      if (count) {
        count.hidden = !shown;
        count.textContent = q ? NS.formatNumber(shown) + '/' + NS.formatNumber(total) : NS.formatNumber(total);
      }
      const disclosure = g.matches('details') ? g : g.querySelector(':scope > details');
      if (!disclosure) continue;
      if (link) disclosure.hidden = !shown;
      filterDisclosure(disclosure, q, shown);
    }
    const empty = menu.querySelector('.cui-section-menu__empty');
    if (empty) empty.hidden = any;
    const body = menu.querySelector('.cui-section-menu__rail > .cui-section-menu__body');
    if (body) body.scrollTop = 0;
  }

  function currentLink(scope, useServerMark) {
    if (!scope) return null;
    const links = Array.from(scope.querySelectorAll(LINKS + ', a.cui-section-menu__group-label'));
    const current = (a) => a.getAttribute('aria-current') === 'page';
    return links.find((a) => current(a) && a.classList.contains('active')) ||
      (useServerMark ? links.find(current) : null);
  }

  // The pill names the current page and its group, or falls back to the
  // trigger label it carries at the start of its accessible name.
  function sync(menu, useServerMark) {
    const btn = menu.querySelector(':scope > .cui-sheet-pill');
    const label = btn && btn.querySelector('.cui-sheet-pill__label');
    const group = btn && btn.querySelector('.cui-sheet-pill__detail');
    if (!label || !group) return;
    const a = currentLink(menu.querySelector(':scope > .cui-section-menu__rail'), useServerMark);
    if (a) {
      label.textContent = labelOf(a);
      const g = a.closest('.cui-section-menu__group');
      const gl = g && g.querySelector('.cui-section-menu__group-label');
      group.textContent = gl && gl !== a ? gl.textContent : '';
      return;
    }
    const sr = btn.querySelector('.cui-sheet-pill__sr');
    if (sr) label.textContent = sr.textContent.replace(/:\s*$/, '');
    group.textContent = '';
  }

  function scroller(el) {
    for (let n = el.parentElement; n && n !== document.body; n = n.parentElement) {
      const o = getComputedStyle(n).overflowY;
      if ((o === 'auto' || o === 'scroll') && n.scrollHeight > n.clientHeight) return n;
    }
    return null;
  }

  // Brings the current page into view when its list overflows: a third
  // of the way down what the pinned chrome (the sheet's top bar, the
  // group's header) leaves visible. A page already clear of it stays.
  // A sheet's stylesheet may land after it opens, so a list with no
  // scroller yet is retried for a few frames.
  function reveal(scope, tries, useServerMark, keepRestored) {
    if (!scope) return;
    const a = currentLink(scope, useServerMark !== false);
    if (!a) {
      if (tries) requestAnimationFrame(() => reveal(scope, tries - 1, useServerMark, keepRestored));
      return;
    }
    if (!a.getClientRects().length) {
      if (tries && getComputedStyle(scope).display !== 'none') {
        requestAnimationFrame(() => reveal(scope, tries - 1, useServerMark, keepRestored));
      }
      return;
    }
    const box = scroller(a);
    if (!box) {
      if (tries) requestAnimationFrame(() => reveal(scope, tries - 1, useServerMark, keepRestored));
      return;
    }
    // A reload or a Back/Forward into this entry restored the reader's
    // own rail offset at runtime boot (the runtime marks the box); keep
    // it instead of jumping the rail back to the active item. A fresh
    // load restores nothing, so the current page is brought into view.
    if (keepRestored && box._cuiScrollRestored) return;
    const b = box.getBoundingClientRect();
    const bar = box.querySelector('.cui-section-menu__sheet-top');
    const head = a.closest('.cui-section-menu__group');
    const pinned = head && head.querySelector('.cui-section-menu__group-summary');
    const top = (bar ? bar.getBoundingClientRect().bottom : b.top) + (pinned && !pinned.contains(a) ? pinned.getBoundingClientRect().height : 0);
    const r = a.getBoundingClientRect();
    if (r.top >= top && r.bottom <= b.bottom - 8) return;
    const target = r.top - (b.bottom - top) / 3;
    let first = a.closest('.cui-section-menu__item');
    if (first && pinned) {
      while (first.previousElementSibling && first.getBoundingClientRect().top > target) {
        first = first.previousElementSibling;
      }
      const subgroup = first.closest('.cui-section-menu__subgroup');
      if (subgroup && !first.previousElementSibling && r.bottom - subgroup.getBoundingClientRect().top <= b.bottom - top - 8) {
        first = subgroup;
      }
      box.scrollTop += first.getBoundingClientRect().top - top;
    } else {
      box.scrollTop += r.top - top;
    }
  }

  function wire(menu) {
    if (menu.__sectionMenuWired) return;
    menu.__sectionMenuWired = true;
    const input = menu.querySelector('.cui-section-menu__filter-input');
    if (input) {
      input.addEventListener('input', () => filter(menu, input.value));
      // Escape clears a non-empty filter and stops there, so the sheet
      // stays open; the next Escape closes it.
      input.addEventListener('keydown', (e) => {
        if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229 || !input.value) return;
        e.preventDefault();
        e.stopPropagation();
        input.value = '';
        filter(menu, '');
      });
    }
    // A menu the client cache restores keeps the hidden items and
    // marks of its last filter but not the box's text: settle the list
    // to what the box says now without clobbering a restored rail scroll
    // offset when the list is already unfiltered.
    if (input && (input.value || menu.querySelector('.cui-section-menu__mark, .cui-section-menu__item[hidden]'))) {
      filter(menu, input.value);
    }
    sync(menu, true);
    reveal(menu.querySelector(':scope > .cui-section-menu__rail'), 10, true, true);
  }

  // The arrival pass: at load, after an island swap and after a client
  // navigation the kernel calls the scanner with the inserted root.
  function scan(root) {
    const scope = root && root.querySelectorAll ? root : document;
    if (scope.matches && scope.matches(ROOT)) wire(scope);
    for (const menu of scope.querySelectorAll(ROOT)) wire(menu);
  }
  scan(document);
  NS._moduleScanners = NS._moduleScanners || {};
  NS._moduleScanners[NAME] = scan;

  // A menu the navigation swapped in carries the server's mark for the
  // new page; one that stayed may still carry the old page's. A same-route
  // query change (SPA GET form submit, filter, tab) stays on the same
  // page, so leave the reader's rail scroll position alone. A swapped-in
  // rail that a Back or Forward put back at the entry's offset (the
  // runtime marks it restored) keeps that offset, and so does a rail that
  // stayed on screen when the move restored an entry (detail.restored).
  window.addEventListener('gofastr:navigate', (e) => {
    const d = e.detail || {};
    const root = d.root;
    const sameRoute = !!(d.prevPath && d.path && d.prevPath.split('?')[0] === d.path.split('?')[0]);
    for (const menu of document.querySelectorAll(ROOT)) {
      const fresh = !!(root && root.contains && root.contains(menu));
      sync(menu, fresh);
      if (!sameRoute || fresh) reveal(menu.querySelector(':scope > .cui-section-menu__rail'), 10, fresh, fresh || !!d.restored);
    }
  });
  // The sheet mounts when it opens: wire its filter and bring the
  // current page into view once it has laid out.
  document.addEventListener('fui:widget-open', (e) => {
    const root = e.detail && e.detail.root;
    if (!root || !root.querySelectorAll) return;
    scan(root);
    const menu = root.matches && root.matches(ROOT) ? root : root.querySelector(ROOT);
    if (!menu) return;
    // The sheet is a <nav>, so the active-link pass opens the current
    // page's group; this only scrolls it into view.
    const body = menu.querySelector('.cui-section-menu__body');
    requestAnimationFrame(() => reveal(body, 30));
  });
})();
