(function () {
  'use strict';
  const runtime = window.__gofastr;
  runtime.loadedModules ||= {};
  if (Object.prototype.hasOwnProperty.call(runtime.loadedModules, 'site-browser-guide')) return;
  runtime.loadedModules['site-browser-guide'] = true;

  const rail = () => document.querySelector('.cui-section-menu__rail');
  let departure, visit;
  function inspect() {
    const status = document.querySelector('[data-site-browser-guide]');
    if (!status) {
      visit = departure && document.querySelector('[data-hui-datepicker]') ? departure : null;
      departure = null;
      return;
    }
    const moduleName = status.dataset.siteBrowserGuide;
    const ready = Object.prototype.hasOwnProperty.call(runtime.loadedModules, moduleName);
    const requests = performance.getEntriesByType('resource').filter(entry =>
      new URL(entry.name).pathname.endsWith('/runtime/' + moduleName + '.js')
    ).length;
    const state = !ready ? 'Not loaded' : visit?.ready && requests === visit.requests ? 'Reused' : 'Loaded';
    const sidebar = visit?.rail ? (visit.rail.has(rail()) ? ' Sidebar preserved.' : ' Sidebar replaced.') : '';
    const core = visit && window.__gofastr === runtime ? 'reused' : 'loaded';
    status.textContent = `Shared runtime ${core}. Date picker: ${state} · ${requests} request${requests === 1 ? '' : 's'}.${sidebar}`;
    const currentRail = rail();
    departure = {ready, requests, rail: currentRail && new WeakSet([currentRail])};
    visit = null;
  }
  window.addEventListener('gofastr:navigate', inspect);
  inspect();
})();
