// headless-row-click: delegates primary clicks on non-interactive parts of a
// table body row to the row's primary link (th[scope="row"] a[href], else
// td a[href]). Loaded on demand only on tables carrying data-hui-table-row-click.
(() => {
  'use strict';
  const NAME = 'headless-row-click';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  const INTERACTIVE = 'a,button,input,select,textarea,summary,label,[role="button"],[role="link"],[contenteditable]:not([contenteditable="false"])';

  function rowLink(row, table, root, sel) {
    for (const a of row.querySelectorAll(sel)) {
      if (a.closest('tr') === row && a.closest('table') === table && a.closest('[data-hui-table]') === root) return a;
    }
    return null;
  }

  document.addEventListener('click', (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    if (window.getSelection?.().toString()) return;
    const t = e.target;
    if (!t?.closest) return;
    const row = t.closest('tr');
    const tbody = row?.parentElement;
    const table = tbody?.tagName === 'TBODY' && tbody.parentElement;
    const scroll = table?.tagName === 'TABLE' && table.parentElement;
    const root = scroll?.hasAttribute?.('data-hui-table-scroll') ? scroll.parentElement : null;
    if (!root?.hasAttribute('data-hui-table-row-click') || t.closest('table') !== table || t.closest('[data-hui-table]') !== root || t.closest(INTERACTIVE)) return;
    const target = rowLink(row, table, root, ':scope > th[scope="row"] a[href]') || rowLink(row, table, root, ':scope > td a[href]');
    if (target) target.click();
  });
})();
