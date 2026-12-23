// headless-upload: a file field's size limit and the button that takes
// its chosen files back. The headless module lists what is chosen; this
// one listens in capture, so a file it refuses is never listed, and
// clears what both said when the form is reset.
(function () {
  'use strict';
  const NAME = 'headless-upload';
  const NS = window.__gofastr ||= {};
  NS.loadedModules ||= {};
  if (Object.hasOwn(NS.loadedModules, NAME)) return;
  NS.loadedModules[NAME] = true;
  const doc = document;

  doc.addEventListener('change', (e) => {
    const input = e.target, root = input.type === 'file' && input.closest('[data-hui-drop]');
    if (!root) return;
    const box = root.closest('[data-hui-field]') || root, max = root.dataset.huiDropMax;
    const big = max && [...input.files].find((f) => f.size > max * 1048576);
    box.querySelector('[data-hui-drop-error]')?.remove();
    // A file over the limit is refused here, where it was chosen, and never sent.
    if (big) {
      const p = doc.createElement('p');
      p.setAttribute('data-hui-field-error', 'live');
      p.setAttribute('data-hui-drop-error', '');
      p.setAttribute('role', 'alert');
      p.textContent = (root.dataset.huiDropBig || '').replaceAll('{{name}}', () => big.name).replaceAll('{{size}}', () => NS.formatNumber(Math.ceil(big.size / 1048576)));
      input.value = '';
      box.append(p);
    }
    const clear = root.querySelector('[data-hui-drop-clear]');
    if (clear) clear.hidden = !big && !input.files.length;
  }, true);

  // A reset empties the field once its event is over, and with it what
  // was said about its files.
  doc.addEventListener('reset', (e) => setTimeout(() => {
    for (const root of doc.querySelectorAll('[data-hui-drop]')) {
      const input = doc.getElementById(root.dataset.huiDropInput);
      if (input?.form !== e.target || input.files.length) continue;
      (root.closest('[data-hui-field]') || root).querySelector('[data-hui-drop-error]')?.remove();
      root.querySelector('[data-hui-drop-clear]')?.setAttribute('hidden', '');
      for (const said of root.querySelectorAll('[data-hui-drop-list],[data-hui-drop-status]')) said.textContent = '';
    }
  }));

  // A form does not go out without a file its reader chose: they choose
  // another, or take this one back.
  doc.addEventListener('submit', (e) => {
    const no = e.target.querySelector?.('[data-hui-drop-error]'), box = no?.closest('[data-hui-field],[data-hui-drop]');
    const clear = box?.querySelector('[data-hui-drop-clear]');
    if (!clear || clear.hidden) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    clear.focus();
    box.scrollIntoView({ block: 'nearest' });
  }, true);

  doc.addEventListener('click', (e) => {
    const root = e.target.closest?.('[data-hui-drop-clear]')?.closest('[data-hui-drop]');
    const input = root && doc.getElementById(root.dataset.huiDropInput);
    if (!input) return;
    input.value = '';
    input.dispatchEvent(new Event('change', { bubbles: true }));
    input.focus();
  });
})();
