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

  document.addEventListener('click', (e) => {
    if (e.defaultPrevented || e.button !== 0 || e.ctrlKey || e.metaKey || e.shiftKey || e.altKey) return;
    if (window.getSelection?.().toString()) return;
    const t = e.target;
    if (!t?.closest) return;
    const row = t.closest('[data-hui-table-row-click] tbody tr');
    if (!row || t.closest(INTERACTIVE)) return;
    const target = row.querySelector('th[scope="row"] a[href]') || row.querySelector('td a[href]');
    if (target) target.click();
  });
})();
