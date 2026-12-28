// Dropdown runtime module: click-toggle, outside-dismiss, Escape focus-restore, and SPA-nav close.
(() => {
  'use strict';
  const NS = window.__gofastr = window.__gofastr || {};
  const IS_OPEN = 'data-cui-dropdown-open';
  const OPEN_SEL = '[data-cui-dropdown-wrap][' + IS_OPEN + ']';

  const open = (trigger, panel) => {
    trigger.setAttribute('aria-expanded', 'true');
    panel.removeAttribute('hidden');
    trigger.closest('[data-cui-dropdown-wrap]')?.setAttribute(IS_OPEN, '');
  };

  const close = (trigger, panel) => {
    trigger.setAttribute('aria-expanded', 'false');
    panel.setAttribute('hidden', '');
    trigger.closest('[data-cui-dropdown-wrap]')?.removeAttribute(IS_OPEN);
  };

  const toggle = (trigger) => {
    const wrap = trigger.closest('[data-cui-dropdown-wrap]');
    const panel = wrap?.querySelector('[data-cui-dropdown-panel]');
    if (!panel) return;
    if (trigger.getAttribute('aria-expanded') === 'true') close(trigger, panel);
    else { closeAll(wrap); open(trigger, panel); }
  };

  const closeAll = (except) => {
    for (const w of document.querySelectorAll(OPEN_SEL)) {
      if (w === except || w.contains(except)) continue;
      const trig = w.querySelector('[data-cui-dropdown]');
      const panel = w.querySelector('[data-cui-dropdown-panel]');
      if (trig && panel) close(trig, panel);
    }
  };

  const closeTopmost = () => {
    const openWraps = [...document.querySelectorAll(OPEN_SEL)];
    if (!openWraps.length) return;
    const active = document.activeElement;
    const wrap = openWraps.findLast((w) => w.contains(active)) || openWraps[openWraps.length - 1];
    const trigger = wrap.querySelector('[data-cui-dropdown]');
    const panel = wrap.querySelector('[data-cui-dropdown-panel]');
    if (!trigger || !panel) return;
    const restoreFocus = panel.contains(active);
    close(trigger, panel);
    if (restoreFocus) trigger.focus();
  };

  document.addEventListener('click', (e) => {
    const trigger = e.target.closest('[data-cui-dropdown]');
    if (trigger) { e.preventDefault(); toggle(trigger); return; }
    if (!e.target.closest(OPEN_SEL)) closeAll(null);
  });

  document.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || e.isComposing || e.keyCode === 229) return;
    if (NS._modalStack?.length) return;
    closeTopmost();
  });

  window.addEventListener('gofastr:navigate', () => closeAll(null));

  const wire = (w) => {
    const trigger = w.querySelector('[data-cui-dropdown]');
    const panel = w.querySelector('[data-cui-dropdown-panel]');
    if (!trigger || !panel) return;
    w.hasAttribute(IS_OPEN) ? open(trigger, panel) : close(trigger, panel);
  };
  const scan = (root) => {
    if (NS._each) return NS._each(root, '[data-cui-dropdown-wrap]', wire);
    const s = root?.querySelectorAll ? root : document;
    if (s.matches?.('[data-cui-dropdown-wrap]')) wire(s);
    s.querySelectorAll('[data-cui-dropdown-wrap]').forEach(wire);
  };

  scan(document);
  (NS.loadedModules ||= {}).dropdown = true;
  (NS._moduleScanners ||= {}).dropdown = scan;
})();
