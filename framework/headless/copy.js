// headless-copy: the behaviour module for the copy control (the
// [data-hui-copy] wrapper ui.CopyButton, CodeBlock's copy and a menu's
// copy row render). Loaded by the kernel on the wrapper's marker, at
// boot, on insertion, or after a client navigation. Its own module, not
// a part of headless-feedback, so the toast runtime's size budget does
// not carry the clipboard; a copy that toasts asks the kernel for that
// runtime (headless-feedback also lists the wrapper among its markers,
// so on a copy page it is usually loaded already).
(() => {
  'use strict';
  const NAME = 'headless-copy';
  const NS = window.__gofastr = window.__gofastr || {};
  if (NS.loadedModules && Object.prototype.hasOwnProperty.call(NS.loadedModules, NAME)) return;
  NS.loadedModules = NS.loadedModules || {};
  NS.loadedModules[NAME] = true;

  // The target stays readable and selectable; without script the page
  // promises nothing about the clipboard. The words (button label,
  // copied label, status sentence with {name}, the failure sentence)
  // travel on the wrapper from Strings. Success is the clipboard's
  // answer, not the click: the copied label, the status sentence and
  // the toast wait for writeText to resolve, and a refused or missing
  // clipboard (a permission prompt declined, an insecure origin) says
  // the failure sentence instead.
  const boundary = NS.root || document;
  const inside = (el) => el && boundary.contains(el);

  function announce(wrap, sentence) {
    const status = wrap.querySelector('[data-hui-copy-status]');
    if (!status) return;
    status.textContent = '';
    requestAnimationFrame(() => { if (inside(status)) status.textContent = sentence; });
  }
  function finish(wrap, id, ok) {
    if (!inside(wrap)) return;
    wrap.setAttribute('data-hui-copy-state', ok ? 'done' : 'failed');
    const btn = wrap.querySelector('[data-hui-copy-label]');
    const label = wrap.getAttribute(ok ? 'data-hui-copy-copied' : 'data-hui-copy-failed-label');
    if (btn && label) btn.textContent = label;
    const name = wrap.getAttribute('data-hui-copy-name') || id || '';
    announce(wrap, (wrap.getAttribute(ok ? 'data-hui-copy-sentence' : 'data-hui-copy-failed') || '').replaceAll('{{name}}', () => name));
    const back = wrap.getAttribute('data-hui-copy-back');
    clearTimeout(wrap.__huiCopyBack);
    wrap.__huiCopyBack = setTimeout(() => {
      if (inside(wrap)) wrap.removeAttribute('data-hui-copy-state');
      if (inside(btn) && back) btn.textContent = back;
    }, ok ? 1200 : 3000);
    if (!ok || NS.root) return;
    // A toast on copy rides headless-feedback's toast runtime through
    // the kernel's _toastOrFallback: it loads that module when the
    // copy wrapper's marker has not already, and a page with no stack
    // gets the kernel's fallback region. A bare page with no kernel
    // calls NS.toast when the feedback module put one there. The
    // config JSON is read from the wrapper itself (a menu's copy row)
    // or whichever element under it carries it (ui.CopyButton puts it
    // on the button).
    const toastCfg = (wrap.querySelector('[data-hui-copy-toast]') || wrap).getAttribute('data-hui-copy-toast');
    if (toastCfg) {
      try {
        const cfg = JSON.parse(toastCfg);
        NS._toastOrFallback ? NS._toastOrFallback(cfg) : NS.toast?.(cfg);
      } catch (_) {}
    }
  }
  // copyText is what the target holds: a form field's current value
  // (never a password field's, which would land in clipboard history),
  // a <pre>'s source text verbatim (its textContent, newlines included;
  // innerText re-derives line breaks from the layout, doubling every
  // break of a block per line and dropping a blank line's), else the
  // rendered text.
  function copyText(target) {
    if (target.tagName === 'INPUT' && (target.type === 'password' || target.hasAttribute('data-hui-password'))) return '';
    if (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA') return String(target.value || '');
    if (target.tagName === 'PRE') return target.textContent || '';
    return (target.innerText || target.textContent || '').trim();
  }
  boundary.addEventListener('click', (e) => {
    const t = e.target;
    const wrap = t && t.closest && t.closest('[data-hui-copy]');
    if (!inside(wrap)) return;
    const id = wrap.getAttribute('data-hui-copy-target');
    const target = id && (NS.root ? (boundary.id === id ? boundary : boundary.querySelector('#' + CSS.escape(id))) : document.getElementById(id));
    if (!target) return;
    const text = copyText(target);
    if (!text) return;
    let write = null;
    try {
      write = navigator.clipboard && navigator.clipboard.writeText ? navigator.clipboard.writeText(text) : null;
    } catch (_) {
      write = null;
    }
    if (!write || typeof write.then !== 'function') { finish(wrap, id, false); return; }
    write.then(() => finish(wrap, id, true), () => finish(wrap, id, false));
  });
})();
