// devtools.js adds the GoFastr panel once the inspected page turns out to
// run the GoFastr runtime. A panel cannot be removed, so it is never added
// for other sites.
(() => {
  'use strict';
  const FOUND = '!!(window.__gofastr && window.__gofastr._signals)';
  let added = false;

  function look(tries) {
    if (added) return;
    chrome.devtools.inspectedWindow.eval(FOUND, (found) => {
      if (added) return;
      if (found) {
        added = true;
        chrome.devtools.panels.create('GoFastr', '', 'panel.html', watch);
      } else if (tries > 0) {
        setTimeout(look, 500, tries - 1);
      }
    });
  }

  // Only this page is told when DevTools shows another tab.
  function watch(panel) {
    let view = null;
    panel.onShown.addListener((opened) => {
      view = opened;
      view.dispatchEvent(new Event('panelshown'));
    });
    panel.onHidden.addListener(() => view?.dispatchEvent(new Event('panelhidden')));
  }

  look(20);
  chrome.devtools.network.onNavigated.addListener(() => look(20));
})();
