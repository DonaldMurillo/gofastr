// headless-upload: a file field's size and type checks and the button that takes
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

  // A browser reports no type for a file it does not know, so only an
  // extension can refuse that one; the server judges the rest.
  function accepts(file, types) {
    const mime = file.type.toLowerCase();
    return types.some((type) => {
      if (type.startsWith('.')) return file.name.toLowerCase().endsWith(type);
      return !mime || type === '*/*' || (type.endsWith('/*') ? mime.startsWith(type.slice(0, -1)) : mime === type);
    });
  }

  function clearError(box, input) {
    const error = doc.getElementById(input.id + '-error');
    if (!error || !box.contains(error) || !error.hasAttribute('data-hui-field-error')) return;
    const refs = (input.getAttribute('aria-describedby') || '').split(/\s+/).filter(id => id && id !== error.id);
    if (refs.length) input.setAttribute('aria-describedby', refs.join(' '));
    else input.removeAttribute('aria-describedby');
    input.removeAttribute('aria-invalid');
    error.remove();
  }

  function clearNames(root) {
    for (const said of root.querySelectorAll('[data-hui-drop-list],[data-hui-drop-status]')) said.textContent = '';
  }

  function validate(input) {
    const root = input.type === 'file' && input.closest('[data-hui-drop]');
    if (!root) return;
    const box = root.closest('[data-hui-field]') || root, max = root.dataset.huiDropMax;
    const big = max && [...input.files].find((f) => f.size > max * 1048576);
    // Markup from a release with no sentence for this never promised the check.
    const types = !root.dataset.huiDropType ? [] : input.accept.toLowerCase().split(',').map(t => t.trim()).filter(t => /^\.|\//.test(t));
    const bad = big || (types.length && [...input.files].find(f => !accepts(f, types)));
    clearError(box, input);
    if (bad) {
      const p = doc.createElement('p');
      p.setAttribute('data-hui-field-error', 'live');
      p.setAttribute('data-hui-drop-error', '');
      p.setAttribute('role', 'alert');
      const message = big
        ? root.dataset.huiDropBig.replaceAll('{{size}}', () => NS.formatNumber(Math.ceil(big.size / 1048576)))
        : root.dataset.huiDropType.replaceAll('{{accept}}', () => input.accept);
      p.textContent = message.replaceAll('{{name}}', () => bad.name);
      p.id = input.id + '-error';
      input.setAttribute('aria-invalid', 'true');
      input.setAttribute('aria-describedby', (p.id + ' ' + (input.getAttribute('aria-describedby') || '')).trim());
      input.value = '';
      box.append(p);
    }
    const clear = root.querySelector('[data-hui-drop-clear]');
    if (clear) clear.hidden = !bad && !input.files.length;
  }
  let telling;
  doc.addEventListener('change', e => { if (!telling) validate(e.target); }, true);

  // A native pick can finish while this module is on the way. The names
  // and a preview may be showing by then, so a refusal is a change to them.
  for (const input of doc.querySelectorAll('[data-hui-drop] input[type="file"]')) {
    if (!input.files.length) continue;
    validate(input);
    if (input.files.length) continue;
    telling = true;
    input.dispatchEvent(new Event('change', { bubbles: true }));
    telling = false;
  }

  // A reset empties the field once its event is over, and with it what
  // was said about its files.
  doc.addEventListener('reset', (e) => setTimeout(() => {
    for (const root of doc.querySelectorAll('[data-hui-drop]')) {
      const input = doc.getElementById(root.dataset.huiDropInput);
      if (input?.form !== e.target || input.files.length) continue;
      const box = root.closest('[data-hui-field]') || root;
      if (box.querySelector('[data-hui-drop-error]')) clearError(box, input);
      root.querySelector('[data-hui-drop-clear]')?.setAttribute('hidden', '');
      clearNames(root);
    }
  }));

  // A form does not go out without a file its reader chose: they choose
  // another, or take this one back.
  doc.addEventListener('submit', (e) => {
    let box, clear;
    for (const no of doc.querySelectorAll('[data-hui-drop-error]')) {
      // The input knows its form, which may be one it sits outside of.
      if (doc.getElementById(no.id.slice(0, -6))?.form !== e.target) continue;
      box = no.closest('[data-hui-field],[data-hui-drop]');
      clear = box?.querySelector('[data-hui-drop-clear]:not([hidden])');
      if (clear) break;
    }
    if (!clear) return;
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
